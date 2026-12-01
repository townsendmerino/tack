// Command replayhandoff reads the explore-then-edit handoff's gate 0 (docs/design/proposal-design-review-2026-11-09.md
// §2.4) off captured E1 runs, with no model. For each run it finds the request at which the handoff would fire (the
// first request whose prompt reaches the explore budget while no edit has been applied) and reports two shares:
//
//   - of passing runs, those whose first applied edit came before the handoff would fire (gate: at least 80%);
//   - of failing runs, those that had seen a line of the gold symbol in a tool result before the handoff would fire,
//     or by the run's end when it never fires (gate: at least 70%).
//
// Gold is pilot.FixGold's symbol-widened spans, scored by pilot.ScoreContext as replaycontext scores them. An applied
// edit is an `edit` or `write` call that finished ok, or, under -shell-edits (the default), a finished `bash` call whose
// command writes a file in the workspace (loop.ShellWrites). -shell-edits=false reproduces the first reading, which counted
// only `edit` and `write`.
//
//	go run ./tools/replayhandoff -mirrors DIR [-window 16384] [-budget 0.5] [-shell-edits=true] [-dump FILE] JOB/results.jsonl...
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/townsendmerino/tack/internal/eval/mine"
	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/tools/gate"
)

const (
	passShareGate = 0.80
	failShareGate = 0.70
)

// step is one conversation request: its prompt in tokens (0 when the server never reported one, as for a request
// refused as too long), whether a tool result it produced applied an edit, how many tool calls finished in its results,
// the highest unchanged-repeat count (loop.RepeatGuard) a result in them reached, and its finished bash calls and how
// many of those write a file (shellWrites).
type step struct {
	request     int
	prompt      int
	edited      bool
	calls       int
	repeats     int
	shells      int
	shellWrites int
}

// readSteps returns a run's conversation requests in order. With shellEdits, a finished bash call whose command writes a
// file marks its request edited, as an ok edit or write does. Request 0 (a compaction's summarizer) is not a step,
// matching pilot.ScoreContext, so steps[i] lines up with ContextMetrics.GoldSeenByReq[i].
func readSteps(eventsPath string, shellEdits bool) ([]step, error) {
	f, err := os.Open(eventsPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var steps []step
	prompts := map[int]int{}
	calls := map[string]proto.ToolCall{}
	var guard loop.RepeatGuard
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev proto.Event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.RequestSent:
			if p.Request != 0 {
				steps = append(steps, step{request: p.Request})
			}
		case proto.Usage:
			if p.Request != 0 {
				prompts[p.Request] = p.Prompt
			}
		case proto.ToolCall:
			calls[p.ID] = p
		case proto.UserMessage:
			guard = loop.RepeatGuard{}
		case proto.ToolFinished:
			if len(steps) == 0 {
				continue
			}
			cur := &steps[len(steps)-1]
			c := calls[p.ID]
			cur.calls++
			if c.Name == "bash" {
				cur.shells++
				if applied(c, p.Outcome, true) {
					cur.shellWrites++
				}
			}
			// The live loop's guard is reset per turn, and by a cliff compaction only for calls that reached RepeatLimit,
			// after they passed any trigger's count; so this count is the loop's up to the first fire. An edit's file
			// state (loop.RepeatResult) is not in the log; it matters only after an applied edit, where the handoff no
			// longer fires.
			n, _ := guard.Observe(loop.CallKey(c.Name, c.Input), loop.RepeatResult(loop.StripNotes(p.Result), ""))
			cur.repeats = max(cur.repeats, n)
			if applied(c, p.Outcome, shellEdits) {
				cur.edited = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for i := range steps {
		steps[i].prompt = prompts[steps[i].request]
	}
	return steps, nil
}

// handoff is where the handoff would fire in one run. Fire is the 1-based index of the request it would replace
// (0: never fires); FirstEdit is the 1-based request whose results applied the run's first edit (0: none).
type handoff struct {
	Fire      int `json:"fire"`
	FirstEdit int `json:"first_edit"`
	// Unreported is set when the request it fires at had no prompt from the server.
	Unreported bool `json:"unreported,omitempty"`
}

// place finds the handoff for a run: before request i is sent, it fires when that request's prompt is at the budget
// and no earlier request's results applied an edit. FirstEdit is the run's own first edit, whether or not the handoff
// would have come first. A request whose prompt the server never reported counts as at the budget (a request refused
// for exceeding the window has none); Unreported marks those fires so the record can count them.
func place(steps []step, budgetTokens int) handoff {
	var h handoff
	for i, s := range steps {
		if s.edited {
			h.FirstEdit = i + 1
			break
		}
	}
	for i, s := range steps {
		if h.FirstEdit != 0 && i >= h.FirstEdit {
			break
		}
		if s.prompt == 0 || s.prompt >= budgetTokens {
			h.Fire, h.Unreported = i+1, s.prompt == 0
			break
		}
	}
	return h
}

// goldBy reports whether the run had seen gold before request fire (1-based), or by its end when fire is 0.
func goldBy(goldSeenByReq []int, fire int) bool {
	n := len(goldSeenByReq)
	if fire > 0 {
		n = fire - 1
	}
	return n > 0 && n <= len(goldSeenByReq) && goldSeenByReq[n-1] > 0
}

type tally struct {
	pass, passEditedFirst      int
	fail, failGold             int
	failFired, failFiredGold   int
	passFired, passNeverEdited int
}

func (t *tally) add(pass bool, h handoff, gold bool) {
	if pass {
		t.pass++
		if h.Fire == 0 && h.FirstEdit > 0 {
			t.passEditedFirst++
		}
		if h.Fire > 0 {
			t.passFired++
		}
		if h.FirstEdit == 0 {
			t.passNeverEdited++
		}
		return
	}
	t.fail++
	if gold {
		t.failGold++
	}
	if h.Fire > 0 {
		t.failFired++
		if gold {
			t.failFiredGold++
		}
	}
}

func share(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return float64(n) / float64(d)
}

type dumpRecord struct {
	Job    string `json:"job"`
	Task   int    `json:"task"`
	Arm    string `json:"arm"`
	Rep    int    `json:"rep,omitempty"`
	Pass   bool   `json:"pass"`
	Reqs   int    `json:"requests"`
	Gold   bool   `json:"gold_by_fire"`
	Prompt int    `json:"prompt_at_fire,omitempty"`
	// PeakToEdit is the largest prompt up to and including the request whose results applied the first edit: the
	// least budget at which the handoff would not have fired before it. 0 when the run never edited.
	PeakToEdit int `json:"peak_to_edit,omitempty"`
	handoff
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}

func run(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("replayhandoff", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mirrors := fs.String("mirrors", "", "directory of bare mirrors, <repo>.git")
	window := fs.Int("window", 16384, "served window in tokens")
	budget := fs.Float64("budget", 0.5, "explore budget as a share of the window")
	dump := fs.String("dump", "", "write one JSON line per run here")
	tasksFile := fs.String("tasks", "eval/e1/calibration.jsonl", "task JSONL whose test_files are left out of gold")
	shellEdits := fs.Bool("shell-edits", true, "count a bash call that writes a file as an applied edit")
	trigFlag := fs.String("trigger", "", "comma-separated stuck triggers (R<k>, G<k>) to read gate 0b for, in place of the budget")
	tier1Flag := fs.Bool("tier1", false, "read C15 §21.2's tier-1 criterion for each run (the handoff fired with findings, re-read gold, then edited gold)")
	var t1Names []string
	var t1Runs []tier1Run
	var t1Pass []bool
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayhandoff: "+err.Error()))
		return 2
	}
	if *mirrors == "" || fs.NArg() == 0 || *budget <= 0 || *budget >= 1 || *window <= 0 {
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayhandoff: usage: -mirrors DIR [-window N] [-budget F] JOB/results.jsonl..."))
		return 2
	}
	budgetTokens := int(*budget * float64(*window))
	var trigs []trigger
	var trigTallies []*trigTally
	if *trigFlag != "" {
		var err error
		if trigs, err = parseTriggers(*trigFlag); err != nil {
			fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayhandoff: "+err.Error()))
			return 2
		}
		for range trigs {
			trigTallies = append(trigTallies, &trigTally{})
		}
	}

	dumpW := io.Discard
	if *dump != "" {
		f, err := os.Create(*dump)
		if err != nil {
			fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayhandoff: "+err.Error()))
			return 2
		}
		defer f.Close()
		dumpW = f
	}

	testFiles, err := loadTestFiles(*tasksFile)
	if err != nil {
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayhandoff: "+err.Error()))
		return 2
	}
	ctx := context.Background()
	gold := map[string][]pilot.LineSpan{}
	var all tally
	perJob := map[string]*tally{}
	var jobs []string
	missing, unknownTasks := 0, 0
	var st stats
	firePrompts := make([][]int, len(trigs)) // per trigger: the prompt of the request before each fire

	for _, res := range fs.Args() {
		f, err := os.Open(res)
		if err != nil {
			fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayhandoff: "+err.Error()))
			return 2
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var rec pilot.Record
			if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.Run.Void != "" {
				continue
			}
			base, err := pilot.BaseTree(*mirrors, rec.Repo, rec.Base)
			if err != nil {
				missing++
				fmt.Fprintf(stdout, "MISSING base tree for %s@%s: %v\n", rec.Repo, rec.Base, err)
				continue
			}
			gk := rec.Repo + "@" + rec.Base + ".." + rec.Commit
			sym, ok := gold[gk]
			if !ok {
				tfs, known := testFiles[rec.Repo+"@"+rec.Commit]
				if !known {
					unknownTasks++
					fmt.Fprintf(stdout, "WARNING: %s@%s is not in %s; its test files are not left out of gold\n", rec.Repo, rec.Commit, *tasksFile)
				}
				_, sym, err = pilot.FixGold(ctx, *mirrors, rec.Repo, rec.Base, rec.Commit, tfs)
				if err != nil {
					missing++
					fmt.Fprintf(stdout, "MISSING fix gold for %s: %v\n", gk, err)
					continue
				}
				gold[gk] = sym
			}
			name := rec.Run.Arm
			if rec.Rep > 0 {
				name = fmt.Sprintf("%s-%d", rec.Run.Arm, rec.Rep)
			}
			events := filepath.Join(filepath.Dir(res), fmt.Sprintf("task-%02d", rec.Task), name, "events.jsonl")
			if *tier1Flag {
				r, err := readTier1(events, base, sym)
				if err != nil {
					missing++
					fmt.Fprintf(stdout, "MISSING tier 1 for %s: %v\n", events, err)
					continue
				}
				t1Names, t1Runs, t1Pass = append(t1Names, fmt.Sprintf("task %d %s", rec.Task, name)), append(t1Runs, r), append(t1Pass, rec.Pass)
				continue
			}
			m, err := pilot.ScoreContext(events, base, sym, false)
			if err != nil {
				missing++
				fmt.Fprintf(stdout, "MISSING %s: %v\n", events, err)
				continue
			}
			steps, err := readSteps(events, *shellEdits)
			if err != nil || len(steps) != len(m.GoldSeenByReq) {
				missing++
				fmt.Fprintf(stdout, "MISSING steps for %s: %d steps against %d scored (%v)\n", events, len(steps), len(m.GoldSeenByReq), err)
				continue
			}
			h := place(steps, budgetTokens)
			for _, s := range steps {
				st.shells += s.shells
				st.shellWrites += s.shellWrites
			}
			for i, tr := range trigs {
				f := tr.fire(steps, m.GoldSeenByReq, true)
				if f >= 2 {
					firePrompts[i] = append(firePrompts[i], steps[f-2].prompt)
				}
				trigTallies[i].add(rec.Pass, f, tr.fire(steps, m.GoldSeenByReq, false), h.FirstEdit, goldBy(m.GoldSeenByReq, f))
				d := trigDump{Job: jobName(res), Task: rec.Task, Arm: rec.Run.Arm, Rep: rec.Rep, Pass: rec.Pass, Trigger: tr.name, Fire: f, FirstEdit: h.FirstEdit, Requests: len(steps)}
				b, _ := json.Marshal(d)
				fmt.Fprintln(dumpW, string(b))
			}
			if len(trigs) > 0 {
				continue
			}
			g := goldBy(m.GoldSeenByReq, h.Fire)
			all.add(rec.Pass, h, g)
			job := jobName(res)
			if perJob[job] == nil {
				perJob[job] = &tally{}
				jobs = append(jobs, job)
			}
			perJob[job].add(rec.Pass, h, g)
			d := dumpRecord{Job: job, Task: rec.Task, Arm: rec.Run.Arm, Rep: rec.Rep, Pass: rec.Pass, Reqs: len(steps), Gold: g, handoff: h}
			if h.Fire > 0 {
				d.Prompt = steps[h.Fire-1].prompt
			}
			for _, s := range steps[:h.FirstEdit] {
				d.PeakToEdit = max(d.PeakToEdit, s.prompt)
			}
			if h.Unreported {
				st.unreported++
			}
			if rec.Pass {
				st.peaks = append(st.peaks, d.PeakToEdit)
			}
			b, _ := json.Marshal(d)
			fmt.Fprintln(dumpW, string(b))
		}
		f.Close()
	}

	if *tier1Flag {
		met := reportTier1(stdout, t1Names, t1Runs, t1Pass)
		sum := fmt.Sprintf("replayhandoff: tier 1: %d of %d runs meet the criterion", met, len(t1Runs))
		switch {
		case missing > 0 || len(t1Runs) == 0:
			fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, fmt.Sprintf("%s; %d missing", sum, missing)))
			return 2
		case met >= 2:
			fmt.Fprintln(stdout, gate.Verdict(gate.OK, sum))
			return 0
		}
		fmt.Fprintln(stdout, gate.Verdict(gate.Fail, sum))
		return 1
	}
	fmt.Fprintf(stdout, "shell commands: %d, of which write a file (ShellWrites): %d\n", st.shells, st.shellWrites)
	if len(trigs) > 0 {
		for i, tr := range trigs {
			fmt.Fprintf(stdout, "%s: prompt of the request before the fire, over %d fires: %s\n", tr.name, len(firePrompts[i]), percentiles(firePrompts[i]))
		}
		return reportTriggers(stdout, trigs, trigTallies, missing, unknownTasks, *tasksFile)
	}
	fmt.Fprintf(stdout, "fires at a request with no reported prompt: %d\n", st.unreported)
	fmt.Fprintf(stdout, "passing runs' largest prompt before the first edit: %s\n", percentiles(st.peaks))
	fmt.Fprintf(stdout, "budget %.0f%% of %d = %d tokens; shell edits counted: %v\n\n", *budget*100, *window, budgetTokens, *shellEdits)
	fmt.Fprintln(stdout, "job | pass | pass edited before budget | pass fired | fail | fail gold by budget | fail fired | fail fired with gold")
	for _, j := range jobs {
		printRow(stdout, j, perJob[j])
	}
	printRow(stdout, "ALL", &all)
	fmt.Fprintln(stdout)

	ps, fsh := share(all.passEditedFirst, all.pass), share(all.failGold, all.fail)
	fmt.Fprintf(stdout, "passing runs edited before the budget: %d of %d = %.1f%% (gate >= %.0f%%)\n", all.passEditedFirst, all.pass, 100*ps, 100*passShareGate)
	fmt.Fprintf(stdout, "failing runs with gold seen by the budget: %d of %d = %.1f%% (gate >= %.0f%%)\n", all.failGold, all.fail, 100*fsh, 100*failShareGate)
	fmt.Fprintf(stdout, "failing runs where the handoff fires, with gold seen before it: %d of %d = %.1f%%\n", all.failFiredGold, all.failFired, 100*share(all.failFiredGold, all.failFired))
	fmt.Fprintf(stdout, "passing runs with no applied edit: %d\n", all.passNeverEdited)
	if unknownTasks > 0 {
		fmt.Fprintf(stdout, "WARNING: %d task(s) missing from %s\n", unknownTasks, *tasksFile)
	}

	sum := fmt.Sprintf("replayhandoff: budget %.2f: pass share %d/%d, fail share %d/%d", *budget, all.passEditedFirst, all.pass, all.failGold, all.fail)
	switch {
	case missing > 0 || all.pass == 0 || all.fail == 0:
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, fmt.Sprintf("%s; %d missing", sum, missing)))
		return 2
	case ps >= passShareGate && fsh >= failShareGate:
		fmt.Fprintln(stdout, gate.Verdict(gate.OK, sum))
		return 0
	default:
		fmt.Fprintln(stdout, gate.Verdict(gate.Fail, sum))
		return 1
	}
}

func printRow(w io.Writer, job string, t *tally) {
	fmt.Fprintf(w, "%s | %d | %d | %d | %d | %d | %d | %d\n", job, t.pass, t.passEditedFirst, t.passFired, t.fail, t.failGold, t.failFired, t.failFiredGold)
}

// jobName is a results file's directory relative to the e1 runs root, for the per-job rows.
func jobName(res string) string {
	dir := filepath.ToSlash(filepath.Dir(res))
	if _, after, ok := strings.Cut(dir, "/e1/"); ok {
		return after
	}
	return dir
}

// loadTestFiles maps repo@commit to the task's test files, which FixGold leaves out of gold.
func loadTestFiles(path string) (map[string][]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for line := range strings.SplitSeq(string(b), "\n") {
		var c mine.Candidate
		if json.Unmarshal([]byte(line), &c) == nil && c.Repo != "" && c.Commit != "" {
			out[c.Repo+"@"+c.Commit] = c.TestFiles
		}
	}
	return out, nil
}

// applied reports whether a finished tool call changed a file. A bash call that ended in error still counts when its
// command writes, since a command can write before it fails.
func applied(c proto.ToolCall, outcome string, shellEdits bool) bool {
	switch c.Name {
	case "edit", "write":
		return outcome == proto.OutcomeOK
	case "bash":
		if !shellEdits || (outcome != proto.OutcomeOK && outcome != proto.OutcomeError) {
			return false
		}
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(c.Input, &in)
		return loop.ShellWrites(in.Command)
	}
	return false
}

// stats is what the record cites beside the gates: shell commands and those that write, fires at a request with no
// reported prompt, and each passing run's largest prompt before its first edit.
type stats struct {
	shells, shellWrites, unreported int
	peaks                           []int
}

// percentiles is p25, p50, p75, p80, p90 and max of xs, each the value at rank floor(n*q) counting from 1, as the
// record's first reading took them.
func percentiles(xs []int) string {
	if len(xs) == 0 {
		return "none"
	}
	s := slices.Sorted(slices.Values(xs))
	at := func(q float64) int { return s[max(int(float64(len(s))*q)-1, 0)] }
	return fmt.Sprintf("n=%d p25=%d p50=%d p75=%d p80=%d p90=%d max=%d", len(s), at(.25), at(.5), at(.75), at(.8), at(.9), s[len(s)-1])
}
