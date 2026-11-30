package main

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
)

// TestReadTier1: a handoff whose re-read code overlaps gold, then an edit inside gold, meets the criterion; the same run
// with the anchors in place of the code, or re-reading another symbol, does not.
func TestReadTier1(t *testing.T) {
	base := map[string]string{"a.go": "package a\n\nfunc G() {}\n\nfunc F() {\n\treturn\n}\n"}
	gold := []pilot.LineSpan{{File: "a.go", Start: 5, End: 7}}
	edit, _ := json.Marshal(map[string]any{"path": "a.go", "old_string": "\treturn\n", "new_string": "\treturn // fixed\n"})
	run := func(summary string) tier1Run {
		path := filepath.Join(t.TempDir(), "events.jsonl")
		writeEvents(t, path, []any{
			proto.RequestSent{Request: 1},
			proto.Usage{Request: 1, Prompt: 14000},
			proto.RequestSent{Request: 0},
			proto.Usage{Request: 0, Prompt: 14100, Output: 300},
			proto.Compaction{Request: 2, Trigger: loop.HandoffTrigger, Prompt: 14000, Summary: summary, Masked: []proto.MaskedResult{}},
			proto.RequestSent{Request: 2},
			proto.Usage{Request: 2, Prompt: 3000},
			proto.ToolCall{ID: "e1", Name: "edit", Input: edit},
			proto.ToolFinished{ID: "e1", Outcome: proto.OutcomeOK, Result: "edited a.go: replaced lines 6-6"},
		})
		r, err := readTier1(path, base, gold)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	good := run("## Task\n\nx\n\n## Findings\n\nProblem: p\n\n## Current code\n\na.go:5-7 F\n     5\tfunc F() {")
	if !good.meets() || good.FirePrompt != 14000 || good.AskPrompt != 14100 || good.AskOutput != 300 || good.AfterPrompt != 3000 {
		t.Errorf("good run: %+v", good)
	}
	if r := run("## Task\n\nx\n\n## Anchors (exact)\n\nPaths: a.go"); r.meets() || !r.Fallback {
		t.Errorf("anchors run: %+v", r)
	}
	if r := run("## Task\n\nx\n\n## Findings\n\nProblem: p\n\n## Current code\n\na.go:3-3 G\n     3\tfunc G() {}"); r.meets() || r.NamedGold {
		t.Errorf("another symbol: %+v", r)
	}
}
