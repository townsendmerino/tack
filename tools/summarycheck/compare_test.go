package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// writeSummarized writes a session whose summaries cover up to each of cuts, results being numbered by their seq.
func writeSummarized(t *testing.T, dir, name string, cuts ...int64) {
	t.Helper()
	var b strings.Builder
	seq := int64(0)
	add := func(typ proto.EventType, payload any) {
		seq++
		ev, err := proto.NewEvent(seq, time.Unix(int64(len(cuts)), 0), typ, 0, payload)
		if err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(ev)
		b.Write(append(line, '\n'))
	}
	add(proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("fix it")}})
	for i := range 8 {
		add(proto.EvToolFinished, proto.ToolFinished{ID: "c", Outcome: proto.OutcomeOK, Result: fmt.Sprintf("result-%d", i+2)})
	}
	add(proto.EvCompaction, proto.Compaction{Trigger: "window", Masked: []proto.MaskedResult{}}) // masked only: no summary
	for _, c := range cuts {
		var covered []int64
		for s := int64(1); s <= c; s++ {
			covered = append(covered, s)
		}
		add(proto.EvCompaction, proto.Compaction{Trigger: "summary", Summary: "s", Summarized: covered})
	}
	p := filepath.Join(dir, name, "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func withDone(line string) string {
	var b strings.Builder
	for _, h := range loop.SummaryHeadings {
		b.WriteString("## " + h + "\n")
		if h == "Done" {
			b.WriteString(line + "\n")
		} else {
			b.WriteString("(none)\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// TestCompareWritesBothWaysOnTheLoggedStretches: each way reads exactly the turns each logged summary covered, updates its
// own body, and takes turns going first; the lines the next summary lacks and keeps are told apart per way; and a session
// logged twice, or with one summary, is not run twice or at all.
func TestCompareWritesBothWaysOnTheLoggedStretches(t *testing.T) {
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "out")
	writeSummarized(t, dir, "a", 4, 7)
	writeSummarized(t, dir, "a-tack", 4, 7) // the same session, as tack's state keeps it
	writeSummarized(t, dir, "b", 4)
	call := func(in string) goinfertest.Reply { return goinfertest.Calls("", "s", "update_summary", in) }
	ts, sc := fakeServer(t, false,
		goinfertest.Says(withDone("- rewrote one")), call(`{"add":[{"heading":"Done","text":"stated one"}],"change":[],"end":[]}`),
		call(`{"add":[{"heading":"Done","text":"stated two"}],"change":[],"end":[]}`), goinfertest.Says(withDone("- rewrote two")))
	var w strings.Builder
	if code := run([]string{"-compare", "-server", ts.URL, "-logs", dir, "-out", out}, &w); code != 2 || !strings.Contains(w.String(), "are to be read") {
		t.Fatalf("exit %d:\n%s", code, w.String())
	}
	var reqs []string
	for _, r := range sc.Requests {
		reqs = append(reqs, string(r))
	}
	if len(reqs) != 4 {
		t.Fatalf("%d requests, want 4:\n%s", len(reqs), w.String())
	}
	for i, c := range []struct{ has, not []string }{
		{[]string{"result-2", "result-4", "Write the updated summary"}, []string{"result-5"}},
		{[]string{"result-2", "result-4", `"update_summary"`}, []string{"result-5"}},
		{[]string{"result-5", "result-7", `"update_summary"`, "1: - stated one"}, []string{"result-4", "result-8", "rewrote one"}},
		{[]string{"result-5", "result-7", "- rewrote one"}, []string{"result-4", "result-8", "stated one"}},
	} {
		for _, h := range c.has {
			if b, _ := json.Marshal(h); !strings.Contains(reqs[i], strings.Trim(string(b), `"`)) && !strings.Contains(reqs[i], h) {
				t.Errorf("request %d lacks %q", i+1, h)
			}
		}
		for _, h := range c.not {
			if strings.Contains(reqs[i], h) {
				t.Errorf("request %d has %q", i+1, h)
			}
		}
	}
	file := func(name string) string {
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if l := file("lost-rewrite.txt"); !strings.Contains(l, "LINE: - rewrote one") || !strings.Contains(l, "result-7") || strings.Count(l, "LINE: ") != 1 {
		t.Errorf("lost-rewrite.txt:\n%s", l)
	}
	if l := file("kept-statements.txt"); !strings.Contains(l, "LINE: - stated one") || strings.Count(l, "LINE: ") != 1 {
		t.Errorf("kept-statements.txt:\n%s", l)
	}
	if l := file("said-rewrite.txt"); strings.Count(l, "LINE: ") != 2 || !strings.Contains(l, "LINE: - rewrote two") || !strings.Contains(l, "- stated two") {
		t.Errorf("said-rewrite.txt:\n%s", l)
	}
	if l := file("said-statements.txt"); strings.Count(l, "LINE: ") != 2 || strings.Count(l, "LINE: - stated one") != 1 { // kept by step 2, so new once
		t.Errorf("said-statements.txt:\n%s", l)
	}
	if !strings.Contains(file("steps.jsonl"), `"name":"update_summary"`) {
		t.Error("steps.jsonl lacks the replies")
	}
	if file("lost-statements.txt") != "" || file("kept-rewrite.txt") != "" || strings.Count(file("steps.jsonl"), "\n") != 4 {
		t.Error("a line is in the wrong sample, or steps.jsonl lacks a step")
	}
	if !strings.Contains(w.String(), "| rewrite | 1 | 1 | 2 | 40 |") || !strings.Contains(w.String(), "| statements | 1 | 0 | 2 | 40 |") {
		t.Errorf("the table:\n%s", w.String())
	}
	if code := run([]string{"-compare", "-server", ts.URL, "-logs", dir, "-out", out}, &w); code != 2 || !strings.Contains(w.String(), "file exists") {
		t.Errorf("a second run wrote over the first: exit %d", code)
	}
}

// TestPairLinesStayInTheirSession: a session's last summary is not read against the next session's first.
func TestPairLinesStayInTheirSession(t *testing.T) {
	gone, kept, n := pairLines([]step{
		{Session: "a", Step: 1, Body: withDone("- one")}, {Session: "a", Step: 2, Body: withDone("- one")},
		{Session: "b", Step: 1, Body: withDone("- two")}, {Session: "b", Step: 2, Body: withDone("- three")},
	})
	if n != 2 || len(gone) != 1 || gone[0].line != "- two" || len(kept) != 1 || kept[0].line != "- one" {
		t.Errorf("%d lines, gone %v, kept %v", n, gone, kept)
	}
}

// TestNewLinesStartAgainInEachSession: a line the last session ended with is new in the next one.
func TestNewLinesStartAgainInEachSession(t *testing.T) {
	steps := []step{{Session: "a", Step: 1, Body: withDone("- one")}, {Session: "b", Step: 1, Body: withDone("- one")}}
	if got := newLines(steps, steps); len(got) != 2 {
		t.Errorf("%d new lines, want 2: %v", len(got), got)
	}
}
