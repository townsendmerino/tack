package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/proto"
)

type fakeGoldSeer struct {
	byTask map[int][]int
}

func (f fakeGoldSeer) seenByReq(r pilot.Record, _ string) ([]int, error) {
	return f.byTask[r.Task], nil
}

func TestReportInterp_partitionsBySawGoldAndCountsHesitation(t *testing.T) {
	dir := t.TempDir()
	r1Dir := filepath.Join(dir, "r1")
	r2Dir := filepath.Join(dir, "r2")
	_ = os.MkdirAll(r1Dir, 0o755)
	_ = os.MkdirAll(r2Dir, 0o755)

	writeEvs := func(p string, evs ...proto.Event) {
		var buf bytes.Buffer
		for _, ev := range evs {
			b, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			buf.Write(b)
			buf.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(p, "events.jsonl"), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustEv := func(seq int64, typ proto.EventType, payload any) proto.Event {
		ev, err := proto.NewEvent(seq, time.Unix(1700000000, 0), typ, 0, payload)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}

	// Run 1 (Task 1): saw gold at request 1 via toolu_g1, then stalled at request 2 with edit runner-up 0.34.
	writeEvs(r1Dir,
		mustEv(1, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "goinfer@local", Model: "qwen"}),
		mustEv(2, proto.EvToolCall, proto.ToolCall{ID: "toolu_g1", Name: "read", Input: json.RawMessage(`{"path":"a.go"}`)}),
		mustEv(3, proto.EvUsage, proto.Usage{Request: 1, Server: "goinfer@local", Prompt: 500, Output: 20, WallMS: 100}),
		mustEv(4, proto.EvRequestSent, proto.RequestSent{Request: 2, Server: "goinfer@local", Model: "qwen"}),
		mustEv(5, proto.EvUsage, proto.Usage{
			Request: 2,
			Server:  "goinfer@local",
			Prompt:  800,
			Output:  25,
			WallMS:  120,
			Interp: &proto.InterpSummary{
				ChosenTool:        "read",
				Confidence:        0.60,
				Votes:             []proto.ToolVoteEntry{{Tool: "read", Prob: 0.60}, {Tool: "edit", Prob: 0.34}},
				AttnLayersCovered: 10,
				TotalLayers:       40,
				Blocks:            []proto.BlockSalienceEntry{{MsgIndex: 1, BlockIndex: 0, Type: "tool_result", ToolUseID: "toolu_g1", UTF16Hi: 120, Tokens: 40, Salience: 0.22}},
			},
		}),
	)

	// Run 2 (Task 2): never saw gold (byReq all 0) — its hesitation must be excluded from post-retrieval counts.
	writeEvs(r2Dir,
		mustEv(1, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "goinfer@local", Model: "qwen"}),
		mustEv(2, proto.EvUsage, proto.Usage{
			Request: 1,
			Server:  "goinfer@local",
			Prompt:  400,
			Output:  20,
			WallMS:  90,
			Interp: &proto.InterpSummary{
				ChosenTool: "grep",
				Votes:      []proto.ToolVoteEntry{{Tool: "grep", Prob: 0.55}, {Tool: "edit", Prob: 0.45}},
			},
		}),
	)

	j := &jobData{
		armOrder: []string{"A"},
		arms: map[string][]pilot.Record{
			"A": {
				rec(1, "A", false, "repeat_loop"),
				rec(2, "A", false, "repeat_loop"),
			},
		},
		dirs: map[string][]string{"A": {r1Dir, r2Dir}},
	}
	gs := fakeGoldSeer{byTask: map[int][]int{
		1: {12, 12},
		2: {0},
	}}

	var out bytes.Buffer
	reportInterp(&out, j, gs)
	got := out.String()
	// Expect FAIL_RUNS=2, SAW_GOLD=1, NO_GOLD=1, INTERP_TURNS=1, EDIT_RUNNER_UP=1, GOLD_BLOCK_SALIENCE=0.2200 (1)
	if !strings.Contains(got, "0.2200 (1)") || !strings.Contains(got, "A    2          1         1        1             1") {
		t.Fatalf("unexpected reportInterp output:\n%s", got)
	}
}
