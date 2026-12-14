package trace

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

func ev(t *testing.T, seq int64, at time.Time, typ proto.EventType, payload any) proto.Event {
	t.Helper()
	e, err := proto.NewEvent(seq, at, typ, 0, payload)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestBuildAndWaterfall: derives turns, requests (including prefix-loss marker and optional nil fields), tool
// permission-wait and run durations, compactions, and attached child subagent traces.
func TestBuildAndWaterfall(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC)
	reused800 := 800
	prefill400 := 400
	reused0 := 0
	prefill1600 := 1600
	prefillMS := 150
	tps := 42.5

	parentID := proto.SessionID("s_parent00000000000000000000")
	childID := proto.SessionID("s_child000000000000000000000")

	childEvs := []proto.Event{
		ev(t, 1, t0.Add(500*time.Millisecond), proto.EvSessionCreated, proto.SessionCreated{Workspace: "/repo", Model: "qwen3-8b", Mode: proto.ModePlan, Parent: parentID}),
		ev(t, 2, t0.Add(510*time.Millisecond), proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("find callers")}}),
		ev(t, 3, t0.Add(520*time.Millisecond), proto.EvRequestSent, proto.RequestSent{Request: 1}),
		ev(t, 4, t0.Add(620*time.Millisecond), proto.EvUsage, proto.Usage{Request: 1, Server: "local", Prompt: 300, Output: 20, WallMS: 100}),
		ev(t, 5, t0.Add(630*time.Millisecond), proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}),
	}

	parentEvs := []proto.Event{
		ev(t, 1, t0, proto.EvSessionCreated, proto.SessionCreated{Workspace: "/repo", Model: "qwen3-8b", Mode: proto.ModeAsk}),
		ev(t, 2, t0.Add(10*time.Millisecond), proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("Explain main.go")}}),
		ev(t, 3, t0.Add(20*time.Millisecond), proto.EvRequestSent, proto.RequestSent{Request: 1}),
		ev(t, 4, t0.Add(320*time.Millisecond), proto.EvUsage, proto.Usage{
			Request: 1, Server: "local", Prompt: 1200, Reused: &reused800, Prefilled: &prefill400, Output: 64,
			PrefillMS: &prefillMS, DecodeTPS: &tps, WallMS: 300,
		}),
		ev(t, 5, t0.Add(330*time.Millisecond), proto.EvToolCall, proto.ToolCall{ID: "tc1", Name: "bash", Input: json.RawMessage(`{"command":"go test"}`)}),
		ev(t, 6, t0.Add(340*time.Millisecond), proto.EvPermissionRequested, proto.PermissionRequested{ID: "tc1", Tool: "bash"}),
		ev(t, 7, t0.Add(650*time.Millisecond), proto.EvPermissionResolved, proto.PermissionResolved{ID: "tc1", Decision: proto.DecisionAllow, By: proto.DecidedByUser}),
		ev(t, 8, t0.Add(660*time.Millisecond), proto.EvToolStarted, proto.ToolStarted{ID: "tc1"}),
		ev(t, 9, t0.Add(755*time.Millisecond), proto.EvToolFinished, proto.ToolFinished{ID: "tc1", Outcome: proto.OutcomeOK, Result: "ok"}),
		ev(t, 10, t0.Add(760*time.Millisecond), proto.EvToolCall, proto.ToolCall{ID: "tc2", Name: "task", Input: json.RawMessage(`{"prompt":"find callers"}`)}),
		ev(t, 11, t0.Add(770*time.Millisecond), proto.EvToolStarted, proto.ToolStarted{ID: "tc2"}),
		ev(t, 12, t0.Add(900*time.Millisecond), proto.EvToolFinished, proto.ToolFinished{ID: "tc2", Outcome: proto.OutcomeOK, Result: "found", Tokens: 320, Calls: 1}),
		ev(t, 13, t0.Add(910*time.Millisecond), proto.EvCompaction, proto.Compaction{Request: 2, Trigger: "mask", Prompt: 14000, Window: 16384, Before: 4000, After: 500, Masked: []proto.MaskedResult{{ID: "tc1", Stub: "stub"}}}),
		ev(t, 14, t0.Add(920*time.Millisecond), proto.EvRequestSent, proto.RequestSent{Request: 2}),
		ev(t, 15, t0.Add(1230*time.Millisecond), proto.EvUsage, proto.Usage{
			Request: 2, Server: "local", Prompt: 1600, Reused: &reused0, Prefilled: &prefill1600, Output: 48, WallMS: 310,
		}),
		ev(t, 16, t0.Add(1250*time.Millisecond), proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}),
	}

	tr := Build(parentID, parentEvs, map[proto.SessionID][]proto.Event{childID: childEvs})
	if len(tr.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(tr.Turns))
	}
	turn := tr.Turns[0]
	if turn.WallMS != 1240 || len(turn.Requests) != 2 || len(turn.Compactions) != 1 {
		t.Fatalf("unexpected turn: %+v", turn)
	}
	r1, r2 := turn.Requests[0], turn.Requests[1]
	if r1.PrefixLost || !r2.PrefixLost {
		t.Fatalf("prefix_lost: r1=%v r2=%v, want false, true", r1.PrefixLost, r2.PrefixLost)
	}
	if r2.PrefillMS != nil || r2.DecodeTPS != nil {
		t.Fatalf("absent optional fields must stay nil: %+v", r2)
	}
	if len(r1.Tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(r1.Tools))
	}
	bashTool := r1.Tools[0]
	if bashTool.PermWaitMS == nil || *bashTool.PermWaitMS != 310 {
		t.Fatalf("perm wait = %v, want 310", bashTool.PermWaitMS)
	}
	if bashTool.RunMS == nil || *bashTool.RunMS != 95 {
		t.Fatalf("run ms = %v, want 95", bashTool.RunMS)
	}
	taskTool := r1.Tools[1]
	if taskTool.PermWaitMS != nil {
		t.Fatalf("task tool had no permission request; PermWaitMS must be nil, got %d", *taskTool.PermWaitMS)
	}
	if taskTool.Child == nil || taskTool.Child.Session != childID {
		t.Fatalf("expected attached child trace %s, got %+v", childID, taskTool.Child)
	}

	var buf bytes.Buffer
	FormatWaterfall(&buf, tr)
	out := buf.String()
	for _, want := range []string{
		"session " + string(parentID),
		`turn 1 [seq 2] "Explain main.go" · end_turn · 1.24s`,
		"req 1 [seq 3] local · prompt 1200 (reused 800, prefill 400) · out 64 · prefill 150ms · 42.5 tok/s · 300ms",
		"tool bash [seq 5] ok · perm 310ms · run 95ms",
		"tool task [seq 10] ok · run 130ms · 320 tok",
		"session " + string(childID),
		"compact [seq 13] mask · 14000/16384 tok · masked 1 · summarized 0 · saved 3500B",
		"[prefix lost]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("waterfall missing %q:\n%s", want, out)
		}
	}
}

func TestBuildAndFormatWaterfall_KVDivergence(t *testing.T) {
	t0 := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	reused, prefilled := 50, 70
	evs := []proto.Event{
		ev(t, 1, t0, proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("check")}}),
		ev(t, 2, t0.Add(10*time.Millisecond), proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "local", Model: "m"}),
		ev(t, 3, t0.Add(100*time.Millisecond), proto.EvUsage, proto.Usage{
			Request: 1, Server: "local", Prompt: 120, Reused: &reused, Prefilled: &prefilled,
			KV:     &proto.KVUsage{Reused: 50, Slot: 90, Match: 50, Precision: "f16"},
			Output: 10, WallMS: 90,
		}),
		ev(t, 4, t0.Add(110*time.Millisecond), proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}),
	}
	tr := Build("s-kv", evs, nil)
	if len(tr.Turns) != 1 || len(tr.Turns[0].Requests) != 1 || !tr.Turns[0].Requests[0].PrefixLost {
		t.Fatalf("expected PrefixLost from KV match<slot: %+v", tr)
	}
	var buf bytes.Buffer
	FormatWaterfall(&buf, tr)
	if !strings.Contains(buf.String(), "[prefix lost at token 50; re-prefilled 70]") {
		t.Fatalf("waterfall missing divergence marker:\n%s", buf.String())
	}
}

func TestBuildAndFormatWaterfall_RetrievalStages(t *testing.T) {
	t0 := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	runMS := 4
	evs := []proto.Event{
		ev(t, 1, t0, proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("find auth")}}),
		ev(t, 2, t0.Add(10*time.Millisecond), proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "local", Model: "m"}),
		ev(t, 3, t0.Add(50*time.Millisecond), proto.EvToolCall, proto.ToolCall{ID: "tc1", Name: "search"}),
		ev(t, 4, t0.Add(55*time.Millisecond), proto.EvToolFinished, proto.ToolFinished{
			ID: "tc1", Outcome: proto.OutcomeOK, RunMS: &runMS,
			Retrieval: &proto.RetrievalTrace{
				Mode:       "bm25",
				Generation: 2,
				TotalMS:    1.8,
				Lexical:    &proto.RetrievalStage{WallMS: 1.5, In: 120, Out: 5},
				Hits:       []proto.RetrievalHit{{Path: "auth.go", StartLine: 10, EndLine: 25, Score: 4.2}},
			},
		}),
		ev(t, 5, t0.Add(60*time.Millisecond), proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}),
	}
	tr := Build("s-ret", evs, nil)
	var buf bytes.Buffer
	FormatWaterfall(&buf, tr)
	if !strings.Contains(buf.String(), "search[bm25] lex 1.5ms (120→5)") {
		t.Fatalf("waterfall missing retrieval stage trace:\n%s", buf.String())
	}
}
