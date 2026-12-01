package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
)

// ev is one events.jsonl line.
func ev(seq int, typ string, payload any) string {
	b, _ := json.Marshal(payload)
	return fmt.Sprintf(`{"seq":%d,"time":"2026-12-01T00:00:00Z","type":%q,"payload":%s}`, seq, typ, b)
}

// logOf writes a one-turn session log in which the model reads each of paths in turn, then answers, and returns its
// directory. prompts[i] is the prompt the log recorded for request i+1.
func logOf(t *testing.T, root string, paths []string, prompts []int, end string) string {
	t.Helper()
	var lines []string
	seq := 1
	add := func(typ string, p any) { lines = append(lines, ev(seq, string(typ), p)); seq++ }
	add("session.created", proto.SessionCreated{Workspace: root, Model: "main", Mode: "plan"})
	add("user.message", proto.UserMessage{Content: []proto.ContentBlock{{Type: "text", Text: "look at the files"}}})
	for i, p := range paths {
		id := fmt.Sprintf("t%d", i)
		in, _ := json.Marshal(map[string]any{"path": p})
		add("assistant.message", proto.AssistantMessage{Request: i + 1, StopReason: "tool_use",
			Content: []proto.ModelBlock{{Type: "tool_use", ID: id, Name: "read", Input: in}}})
		add("usage", proto.Usage{Request: i + 1, Prompt: prompts[i], Output: 20})
		add("tool.finished", proto.ToolFinished{ID: id, Outcome: "ok", Result: strings.Repeat("x", 100)})
	}
	n := len(paths) + 1
	add("assistant.message", proto.AssistantMessage{Request: n, StopReason: "end_turn",
		Content: []proto.ModelBlock{{Type: "text", Text: "done"}}})
	add("usage", proto.Usage{Request: n, Prompt: prompts[len(prompts)-1], Output: 5})
	add("turn.end", proto.TurnEnd{StopReason: end})
	dir := filepath.Join(t.TempDir(), "s_test")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// workspace holds n files of lines lines each, f0.txt to f<n-1>.txt, and returns its root.
func workspace(t *testing.T, n, lines int) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var names []string
	for i := 0; i < n; i++ {
		var b strings.Builder
		for l := 0; l < lines; l++ {
			fmt.Fprintf(&b, "line %d of file %d: some text that is long enough to be worth a few tokens\n", l, i)
		}
		name := fmt.Sprintf("f%d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	return root, names
}

func peak(r *result) int {
	m := 0
	for _, row := range r.rows {
		m = max(m, row.prompt)
	}
	return m
}

func TestReadSessionTurnsRequestsAndResults(t *testing.T) {
	root, names := workspace(t, 2, 10)
	dir := logOf(t, root, names, []int{900, 1800, 2000}, "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rs.root != root || len(rs.turns) != 1 || rs.turns[0].text != "look at the files" || rs.turns[0].stop != "end_turn" {
		t.Fatalf("session %+v", rs)
	}
	reqs := rs.turns[0].reqs
	if len(reqs) != 3 || reqs[0].prompt != 900 || reqs[1].prompt != 1800 || reqs[2].stop != "end_turn" {
		t.Fatalf("requests %+v", reqs)
	}
	if len(reqs[0].results) != 1 || reqs[0].results[0] != 100 {
		t.Fatalf("results of request 1: %v", reqs[0].results)
	}
}

func TestFitOLSRecoversTheLine(t *testing.T) {
	f := fitOLS([]float64{100, 200, 400}, []float64{150, 250, 450}) // tokens = 50 + 1.0*bytes
	if d := f.Slope - 1.0; d > 1e-9 || d < -1e-9 || f.Intercept < 49.999 || f.Intercept > 50.001 {
		t.Fatalf("fit %+v", f)
	}
	if g := fitOLS(nil, nil); g.Slope != 0.25 {
		t.Fatalf("empty fit %+v", g)
	}
	if g := fitOLS([]float64{5, 5}, []float64{9, 11}); g.Slope != 0.25 || g.tokens(5) != 10 {
		t.Fatalf("one-x fit %+v tokens(5)=%d", g, g.tokens(5))
	}
}

// TestLeanResultsLowerThePrompt: arm B's lean_results cuts whole-file reads, so the same recorded calls give a lower
// peak prompt than arm A's. The same arm twice gives the same peak, so the difference is the setting and not noise.
func TestLeanResultsLowerThePrompt(t *testing.T) {
	root, names := workspace(t, 4, 200)
	dir := logOf(t, root, names, []int{900, 1800, 2700, 3600, 4500}, "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitPrompt{Slope: 0.25}
	run := func(a arm) *result {
		r, err := replay(context.Background(), rs, root, a, 1<<20, fit)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a1, a2, lean := run(armA), run(armA), run(arm{lean: true})
	if peak(a1) != peak(a2) {
		t.Fatalf("arm A twice: peaks %d and %d", peak(a1), peak(a2))
	}
	if peak(lean) >= peak(a1)-1000 {
		t.Fatalf("lean_results peak %d, arm A peak %d: expected at least 1,000 tokens lower", peak(lean), peak(a1))
	}
}

// TestSummaryFiresWhenMaskingCannotHelp: reads of different files give masking nothing to stub, so past 75% of a small
// window arm B summarizes; arm A makes no compaction.
func TestSummaryFiresWhenMaskingCannotHelp(t *testing.T) {
	root, names := workspace(t, 14, 60)
	prompts := make([]int, len(names)+1)
	dir := logOf(t, root, names, prompts, "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitPrompt{Slope: 0.25}
	const window = 16384
	b, err := replay(context.Background(), rs, root, arm{summarize: true}, window, fit)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range b.comps {
		kinds = append(kinds, c.kind)
	}
	if !contains(kinds, "summary") {
		t.Fatalf("no summary compaction in %v (peak %d of %d); ends %v; rows %+v", kinds, peak(b), window, b.ends, b.rows)
	}
	a, err := replay(context.Background(), rs, root, armA, window, fit)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.comps) != 0 {
		t.Fatalf("arm A compacted: %v", a.comps)
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// TestValidityNoticesADifferentEnding: a log that ended end_turn against a replay that ended window_full is not
// reproduced, and run() then reads no arm B row and returns INCONCLUSIVE.
func TestValidityNoticesADifferentEnding(t *testing.T) {
	root, names := workspace(t, 24, 60)
	prompts := make([]int, len(names)+1)
	for i := range prompts {
		prompts[i] = 400 + 1250*i // what a log of reads this size would have recorded
	}
	dir := logOf(t, root, names, prompts, "end_turn")
	rs, _ := readSession(dir)
	small, err := replay(context.Background(), rs, root, armA, 16384, fitPrompt{Slope: 0.25})
	if err != nil {
		t.Fatal(err)
	}
	if v := checkValidity(rs, small); v.sameStops {
		t.Fatalf("replay ended %v against the log's %v and the check said they match", v.stopsRepl, v.stopsLog)
	}
	var out bytes.Buffer
	code := run([]string{"-windows", "16384", "-recorded", "16384", dir}, &out)
	if code == 0 || !strings.Contains(out.String(), "VERDICT: INCONCLUSIVE") {
		t.Fatalf("exit %d, output:\n%s", code, out.String())
	}
}

// TestRunReportsAndPassesWhenArmAMatches drives the command through its arguments, as a user does.
func TestRunReportsAndPassesWhenArmAMatches(t *testing.T) {
	root, names := workspace(t, 3, 20)
	dir := logOf(t, root, names[:3], []int{400, 1000, 1600, 1900}, "end_turn")
	var out bytes.Buffer
	if code := run([]string{"-windows", "100000", "-recorded", "100000", "-root", root, dir}, &out); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	s := out.String()
	for _, want := range []string{"Validity: arm A at 100000", "A (bundle-v1), window 100000", "B (interactive-v1), window 100000",
		"| 1 | 1 |", "VERDICT: PASS"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

func TestRunRequiresARecordedWindowPerSession(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"-recorded", "16384", "a", "b"}, &out); code == 0 || !strings.Contains(out.String(), "INCONCLUSIVE") {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
}
