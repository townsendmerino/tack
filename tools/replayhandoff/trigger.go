package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/tools/gate"
)

// Gate 0b's thresholds (docs/measurements/e1-handoff-gate0-2026-11-30.md, "Gate 0b").
const (
	trigPassGate     = 0.80 // (a) passing runs where it never fired
	trigGoldGate     = 0.70 // (b) failing runs where it fired, gold seen before
	trigCoverageGate = 0.50 // (c) failing runs where it fired
)

// trigger is a stuck-behavior handoff trigger: R<k> fires when a call's unchanged-repeat count (loop.RepeatGuard)
// reaches k; G<k> fires when k requests' results after the first request whose results held gold apply no file change.
type trigger struct {
	name string
	kind byte // 'R' or 'G'
	k    int
}

func parseTriggers(s string) ([]trigger, error) {
	var out []trigger
	for f := range strings.SplitSeq(s, ",") {
		f = strings.TrimSpace(f)
		if len(f) < 2 || (f[0] != 'R' && f[0] != 'G') {
			return nil, fmt.Errorf("trigger %q: want R<k> or G<k>", f)
		}
		k, err := strconv.Atoi(f[1:])
		if err != nil || k < 1 {
			return nil, fmt.Errorf("trigger %q: want R<k> or G<k> with k >= 1", f)
		}
		out = append(out, trigger{name: f, kind: f[0], k: k})
	}
	return out, nil
}

// fire returns the 1-based request the trigger would fire before, or 0. With explore, it fires only while no applied
// edit is in the results so far, as the handoff does; without, it may fire after an edit too, and a G streak restarts
// at each applied edit. A trigger met in request i's results fires before request i+1: when the run sent it, or when
// request i was its last and its results held a tool call, so the loop would have gone on had a guard or the window
// not stopped it. seen is ContextMetrics.GoldSeenByReq, aligned with steps.
func (t trigger) fire(steps []step, seen []int, explore bool) int {
	firstGold := 0
	streak := 0
	for i, s := range steps {
		req := i + 1
		if explore && s.edited {
			return 0
		}
		met := false
		switch t.kind {
		case 'R':
			met = s.repeats >= t.k
		case 'G':
			switch {
			case firstGold == 0:
				if i < len(seen) && seen[i] > 0 {
					firstGold = req
				}
			case s.edited:
				streak = 0
			default:
				streak++
				met = streak >= t.k
			}
		}
		if !met {
			continue
		}
		if req < len(steps) || s.calls > 0 {
			return req + 1
		}
		return 0
	}
	return 0
}

// trigTally is one trigger's counts over the runs.
type trigTally struct {
	pass, passFired, passPostEdit int
	fail, failFired, failGold     int
	fireSum                       int // fire requests summed over failing runs where it fired
}

func (t *trigTally) add(pass bool, fire, postEditFire, firstEdit int, gold bool) {
	if pass {
		t.pass++
		if fire > 0 {
			t.passFired++
		}
		if fire == 0 && postEditFire > 0 && firstEdit > 0 && postEditFire > firstEdit {
			t.passPostEdit++
		}
		return
	}
	t.fail++
	if fire > 0 {
		t.failFired++
		t.fireSum += fire
		if gold {
			t.failGold++
		}
	}
}

func (t *trigTally) shares() (a, b, c float64) {
	return share(t.pass-t.passFired, t.pass), share(t.failGold, t.failFired), share(t.failFired, t.fail)
}

func (t *trigTally) passes() bool {
	a, b, c := t.shares()
	return t.pass > 0 && t.failFired > 0 && a >= trigPassGate && b >= trigGoldGate && c >= trigCoverageGate
}

func (t *trigTally) meanFire() float64 {
	if t.failFired == 0 {
		return 0
	}
	return float64(t.fireSum) / float64(t.failFired)
}

// pick returns the index of the trigger gate 0b picks, or -1: among those passing all three gates, the highest
// coverage (c), and on a tie the lower mean fire request over the failing runs where it fired.
func pick(tallies []*trigTally) int {
	best := -1
	for i, t := range tallies {
		if !t.passes() {
			continue
		}
		if best < 0 {
			best = i
			continue
		}
		_, _, c := t.shares()
		_, _, bc := tallies[best].shares()
		if c > bc || (c == bc && t.meanFire() < tallies[best].meanFire()) {
			best = i
		}
	}
	return best
}

func printTriggers(w io.Writer, trigs []trigger, tallies []*trigTally) int {
	fmt.Fprintln(w, "trigger | (a) pass never fired | (b) fail fired with gold | (c) fail fired | mean fire request (fail) | pass fired after first edit if not explore-only | all gates")
	for i, t := range tallies {
		a, b, c := t.shares()
		fmt.Fprintf(w, "%s | %d/%d = %.1f%% | %d/%d = %.1f%% | %d/%d = %.1f%% | %.1f | %d | %v\n", trigs[i].name,
			t.pass-t.passFired, t.pass, 100*a, t.failGold, t.failFired, 100*b, t.failFired, t.fail, 100*c, t.meanFire(), t.passPostEdit, t.passes())
	}
	return pick(tallies)
}

type trigDump struct {
	Job       string `json:"job"`
	Task      int    `json:"task"`
	Arm       string `json:"arm"`
	Rep       int    `json:"rep,omitempty"`
	Pass      bool   `json:"pass"`
	Trigger   string `json:"trigger"`
	Fire      int    `json:"fire"`
	FirstEdit int    `json:"first_edit"`
	Requests  int    `json:"requests"`
}

func reportTriggers(w io.Writer, trigs []trigger, tallies []*trigTally, missing, unknownTasks int, tasksFile string) int {
	best := printTriggers(w, trigs, tallies)
	if unknownTasks > 0 {
		fmt.Fprintf(w, "WARNING: %d task(s) missing from %s\n", unknownTasks, tasksFile)
	}
	if missing > 0 || tallies[0].pass == 0 || tallies[0].fail == 0 {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, fmt.Sprintf("replayhandoff: gate 0b; %d missing", missing)))
		return 2
	}
	if best < 0 {
		fmt.Fprintln(w, gate.Verdict(gate.Fail, "replayhandoff: gate 0b: no trigger passes all three gates"))
		return 1
	}
	fmt.Fprintln(w, gate.Verdict(gate.OK, "replayhandoff: gate 0b picks "+trigs[best].name))
	return 0
}
