package main

import (
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/internal/loop"
)

// The reserve counterfactual (docs/measurements/e1-window-estimate-2026-11-30.md, "A counterfactual for the
// reserve"): fit_window re-run on each logged response with a reply allowance A in place of max_tokens. The constants
// are loop's (fit.go) and the loop's default result cap.
const (
	fitRateScale   = 0.85
	fitMaxRate     = 6.0
	fitMinBytes    = 1 << 10
	maxResultBytes = 16 << 10
	noteBytes      = 130 // about the nearly-full note's length
	markerBytes    = 160 // about a cut's marker
)

var (
	noteSizeRe = regexp.MustCompile(`^\[window nearly full: this output \((\d+) bytes`)
	cutSizeRe  = regexp.MustCompile(`\[… cut \d+ of (\d+) bytes`)
	omittedRe  = regexp.MustCompile(`\n\[… (\d+) bytes omitted[^\]]*…\]\n`)
)

// originalSize is a logged result's size before fit_window: whole, or as its cut's or note's text says.
func originalSize(result string) int {
	r := loop.StripNotes(result)
	if m := noteSizeRe.FindStringSubmatch(r); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := cutSizeRe.FindStringSubmatch(r); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := omittedRe.FindStringSubmatchIndex(r); m != nil {
		n, _ := strconv.Atoi(r[m[2]:m[3]])
		return len(r) - (m[1] - m[0]) + n
	}
	return len(r)
}

// outcome is what fit does to one response's results.
type outcome struct {
	notes, cuts int
	shown       int // bytes shown
}

// fitResponse re-runs fit over a response's results with room bytes, in order.
func fitResponse(sizes []int, room int) outcome {
	var o outcome
	for _, s := range sizes {
		limit := min(maxResultBytes, room)
		shown := s
		switch {
		case s <= limit || s <= fitMinBytes:
		case limit < fitMinBytes:
			o.notes++
			shown = noteBytes
		default:
			o.cuts++
			shown = limit + markerBytes
		}
		o.shown += shown
		room = max(0, room-shown)
	}
	return o
}

// roomFor is fitRoom with the reply allowance a in place of max_tokens.
func roomFor(window, prompt, output, reqBytes, a int) int {
	rate := 3.0
	if prompt > 0 && reqBytes > 0 {
		rate = min(max(fitRateScale*float64(reqBytes)/float64(prompt), fitMinRate), fitMaxRate)
	}
	return max(0, int(float64(window-prompt-output-a-fitMarginTokens)*rate))
}

// reserveArm is one allowance's tallies.
type reserveArm struct {
	a                             int
	notes, runsWithNote, overruns int
	limited                       int // responses fit limited at today's rule, where an overrun is checked
	firstNote                     []int
	byRun                         []int // each run's first-note prompt, 0 for none, in run order across arms
	agree, responses              int   // A = 2,048 only: responses whose notes match the log
	// A = 2,048 only: limited responses whose cuts and notes match the log, the shown bytes' error on them, and the
	// overruns the logged numbers alone show (the next prompt plus its reply over the window).
	limitedAll, limitedAgree, loggedOver int
	// overrunsOld is the first reading's count; unmeasured, the limited responses whose next request has no measured prompt.
	overrunsOld, unmeasured int
	// overrunsUpper is the corrected check at the most tokens a byte the pairing guard admits: its upper bound.
	overrunsUpper int
	shownErr      dist
}

// replayReserve re-scores one run's responses for each arm. It needs every request's prompt.
func replayReserve(arms []*reserveArm, window int, s []sent, c conv) {
	for _, arm := range arms {
		first := 0
		for i := range s {
			if c.prompt[i] == 0 || len(c.results[i]) == 0 {
				continue
			}
			sizes := make([]int, len(c.results[i]))
			loggedNotes, loggedShown := 0, 0
			for j, r := range c.results[i] {
				sizes[j] = originalSize(r)
				loggedShown += len(loop.StripNotes(r))
				if strings.HasPrefix(r, nearlyFullOpen) {
					loggedNotes++
				}
			}
			o := fitResponse(sizes, roomFor(window, c.prompt[i], c.output[i], s[i].bytes, arm.a))
			arm.notes += o.notes
			if o.notes > 0 && first == 0 {
				first = c.prompt[i]
			}
			if arm.a == 2048 {
				arm.responses++
				if o.notes == loggedNotes {
					arm.agree++
				}
			}
			loggedCuts := 0
			for _, r := range c.results[i] {
				if cutSizeRe.MatchString(r) {
					loggedCuts++
				}
			}
			// The overrun check: a response the log shows limited, given A's room, at its own measured tokens a byte.
			limitedNow := loggedNotes > 0 || loggedCuts > 0
			if limitedNow && arm.a == 2048 {
				arm.limitedAll++
				if o.notes == loggedNotes && o.cuts == loggedCuts {
					arm.limitedAgree++
				}
				arm.shownErr = append(arm.shownErr, float64(o.shown-loggedShown))
			}
			if !limitedNow || i+1 >= len(s) {
				continue
			}
			if c.prompt[i+1] == 0 { // the next request has no measured prompt: refused, or the run ended there
				arm.unmeasured++
				continue
			}
			arm.limited++
			grown := c.prompt[i+1] - c.prompt[i] - c.output[i]
			// The first reading: extra bytes against the log's, at grown / loggedShown, unguarded. Kept to report beside the
			// corrected one.
			if loggedShown > 0 {
				next := c.prompt[i+1] + int(float64(o.shown-loggedShown)*float64(grown)/float64(loggedShown))
				if next+c.output[i+1] > window {
					arm.overrunsOld++
					if c.prompt[i+1]+c.output[i+1] > window {
						arm.loggedOver++
					}
				}
			}
			// The corrected reading: extra bytes against the replay's own A = 2,048, so today's rule adds none by construction,
			// at the response's measured tokens a byte, held to at most 1/fitMinRate (the most tack assumes) and taken as that
			// when the prompt did not grow (a compaction) or the response showed under fitMinBytes (a note-only one).
			base := fitResponse(sizes, roomFor(window, c.prompt[i], c.output[i], s[i].bytes, 2048))
			perByte := 1 / fitMinRate
			if grown > 0 && loggedShown >= fitMinBytes {
				perByte = min(float64(grown)/float64(loggedShown), perByte)
			}
			extra := float64(max(0, o.shown-base.shown))
			if next := c.prompt[i+1] + int(math.Ceil(extra*perByte)); next+c.output[i+1] > window {
				arm.overruns++
			}
			// The upper bound: the measured rate uncapped up to one token a byte (the pairing guard's floor), and one token a byte
			// where the rate is not measured.
			upper := 1.0
			if grown > 0 && loggedShown >= fitMinBytes {
				upper = min(float64(grown)/float64(loggedShown), upper)
			}
			if next := c.prompt[i+1] + int(math.Ceil(extra*upper)); next+c.output[i+1] > window {
				arm.overrunsUpper++
			}
		}
		if first > 0 {
			arm.runsWithNote++
			arm.firstNote = append(arm.firstNote, first)
		}
		arm.byRun = append(arm.byRun, first)
	}
}

func reportReserve(w io.Writer, arms []*reserveArm) {
	fmt.Fprintln(w, "reserve counterfactual (static, one step; the model is not re-run)")
	for _, a := range arms {
		d := make(dist, len(a.firstNote))
		for i, p := range a.firstNote {
			d[i] = float64(p)
		}
		fmt.Fprintf(w, "  A=%d: notes %d; runs with a note %d; overruns %d of %d limited responses (%.2f%%); upper bound %d (%.2f%%); first reading %d (%.2f%%); next request unmeasured %d\n",
			a.a, a.notes, a.runsWithNote, a.overruns, a.limited, 100*share(a.overruns, a.limited), a.overrunsUpper, 100*share(a.overrunsUpper, a.limited), a.overrunsOld, 100*share(a.overrunsOld, a.limited), a.unmeasured)
		fmt.Fprintln(w, "    "+d.line("prompt at a run's first note"))
		if a.a == 2048 {
			fmt.Fprintf(w, "    validation: %d of %d responses' note counts match the log (%.1f%%)\n", a.agree, a.responses, 100*share(a.agree, a.responses))
			fmt.Fprintf(w, "    validation on the %d limited responses: cuts and notes both match in %d (%.1f%%)\n", a.limitedAll, a.limitedAgree, 100*share(a.limitedAgree, a.limitedAll))
			fmt.Fprintln(w, "    "+a.shownErr.line("bytes shown, replay minus log, on limited responses"))
			fmt.Fprintf(w, "    of the first reading's %d overruns, %d show in the logged numbers alone (next prompt plus reply over the window)\n", a.overrunsOld, a.loggedOver)
			continue
		}
		base := arms[0]
		var diff dist
		gone := 0
		for r := range a.byRun {
			switch {
			case base.byRun[r] > 0 && a.byRun[r] > 0:
				diff = append(diff, float64(a.byRun[r]-base.byRun[r]))
			case base.byRun[r] > 0:
				gone++
			}
		}
		fmt.Fprintln(w, "    "+diff.line(fmt.Sprintf("paired, per run with a note in both: first-note prompt at A=%d minus at A=%d", a.a, base.a)))
		fmt.Fprintf(w, "    runs with a note at A=%d and none at A=%d: %d\n", base.a, a.a, gone)
	}
}

func share(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return float64(n) / float64(d)
}
