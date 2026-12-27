package loop

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

func TestBanFailedRepeat_excludesFailedAndStalledCallsUntilEdit(t *testing.T) {
	b := testBudget
	b.MaxRequests, b.MaxToolCalls = 10, 10

	// Step 1: read missing file -> fails -> banned on Request 2 only.
	// Step 2: read existing mcp/token_budget.go -> succeeds (not banned on Request 3).
	// Step 3: repeat exact read mcp/token_budget.go -> unchanged repeat -> banned on Request 4!
	// Step 4: answer and end turn.
	replies := func() []goinfertest.Reply {
		return []goinfertest.Reply{
			goinfertest.Calls("", "c1", "read", `{"path":"does_not_exist.go"}`),
			goinfertest.Calls("", "c2", "read", `{"path":"mcp/token_budget.go"}`),
			goinfertest.Calls("", "c3", "read", `{"path":"mcp/token_budget.go"}`),
			goinfertest.Says("done checking"),
		}
	}

	off := newHarness(t, b, replies()...)
	if stop, err := off.sess.Turn(context.Background(), "check"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("off: stop %q, %v", stop, err)
	}
	for i, req := range off.script.Requests {
		if strings.Contains(string(req), "goinfer_interp") {
			t.Fatalf("off request %d unexpectedly sent goinfer_interp: %s", i+1, req)
		}
	}

	on := newHarness(t, b, replies()...)
	on.sess.cfg.BanFailedRepeat = true
	if stop, err := on.sess.Turn(context.Background(), "check"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("on: stop %q, %v", stop, err)
	}
	if len(on.script.Requests) != 4 {
		t.Fatalf("on: %d requests, want 4", len(on.script.Requests))
	}

	excludedOf := func(reqIdx int) []string {
		t.Helper()
		var body struct {
			GoinferInterp *struct {
				Exclude []struct {
					Name  string          `json:"name"`
					Input json.RawMessage `json:"input"`
				} `json:"exclude_tool_calls"`
			} `json:"goinfer_interp"`
		}
		if err := json.Unmarshal(on.script.Requests[reqIdx], &body); err != nil {
			t.Fatalf("req %d unmarshal: %v", reqIdx+1, err)
		}
		if body.GoinferInterp == nil {
			return nil
		}
		var out []string
		for _, c := range body.GoinferInterp.Exclude {
			out = append(out, c.Name+":"+string(c.Input))
		}
		return out
	}

	if got := excludedOf(0); len(got) != 0 {
		t.Fatalf("req 1 exclusions = %v, want none", got)
	}
	if got := excludedOf(1); len(got) != 1 || got[0] != `read:{"path":"does_not_exist.go"}` {
		t.Fatalf("req 2 exclusions = %v, want failed does_not_exist.go read", got)
	}
	// Step-failed exclusion clears once Request 2 ran a different call, and Request 2's first successful read is not yet a repeat.
	if got := excludedOf(2); len(got) != 0 {
		t.Fatalf("req 3 exclusions = %v, want none after first valid read", got)
	}
	// Request 3 repeated read(mcp/token_budget.go) unchanged, so Request 4 must exclude it.
	if got := excludedOf(3); len(got) != 1 || got[0] != `read:{"path":"mcp/token_budget.go"}` {
		t.Fatalf("req 4 exclusions = %v, want stalled read(mcp/token_budget.go)", got)
	}
}

func TestBanRepeatTool_nudgesAtToolNameAndSkipsNearlyFull(t *testing.T) {
	b := testBudget
	b.MaxRequests, b.MaxToolCalls = 10, 10

	// Step 1: read existing file -> ok (no exclusion).
	// Step 2: repeat exact read -> unchanged -> Request 3 excludes tool name "read" (not exact path!).
	// Step 3: glob succeeds -> clears exclusion on Request 4.
	// Step 4 & 5: two consecutive missing-file read errors -> Request 6 excludes tool name "read".
	// Step 6: finish.
	replies := func() []goinfertest.Reply {
		return []goinfertest.Reply{
			goinfertest.Calls("", "c1", "read", `{"path":"mcp/token_budget.go"}`),
			goinfertest.Calls("", "c2", "read", `{"path":"mcp/token_budget.go"}`),
			goinfertest.Calls("", "c3", "glob", `{"pattern":"*.go"}`),
			goinfertest.Calls("", "c4", "read", `{"path":"missing_a.go"}`),
			goinfertest.Calls("", "c5", "read", `{"path":"missing_b.go"}`),
			goinfertest.Says("done"),
		}
	}

	on := newHarness(t, b, replies()...)
	on.sess.cfg.BanRepeatTool = true
	if stop, err := on.sess.Turn(context.Background(), "check"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("on: stop %q, %v", stop, err)
	}
	if len(on.script.Requests) != 6 {
		t.Fatalf("on: %d requests, want 6", len(on.script.Requests))
	}

	excludedToolsOf := func(reqIdx int) []string {
		t.Helper()
		var body struct {
			GoinferInterp *struct {
				ExcludeTools []string `json:"exclude_tools"`
			} `json:"goinfer_interp"`
		}
		if err := json.Unmarshal(on.script.Requests[reqIdx], &body); err != nil {
			t.Fatalf("req %d unmarshal: %v", reqIdx+1, err)
		}
		if body.GoinferInterp == nil {
			return nil
		}
		return body.GoinferInterp.ExcludeTools
	}

	if got := excludedToolsOf(0); len(got) != 0 {
		t.Fatalf("req 1 exclude_tools = %v, want none", got)
	}
	if got := excludedToolsOf(1); len(got) != 0 {
		t.Fatalf("req 2 exclude_tools = %v, want none", got)
	}
	if got := excludedToolsOf(2); len(got) != 1 || got[0] != "read" {
		t.Fatalf("req 3 exclude_tools = %v, want [read]", got)
	}
	if got := excludedToolsOf(3); len(got) != 0 {
		t.Fatalf("req 4 exclude_tools = %v, want none after glob nudge", got)
	}
	if got := excludedToolsOf(4); len(got) != 0 {
		t.Fatalf("req 5 exclude_tools = %v, want none after single error", got)
	}
	if got := excludedToolsOf(5); len(got) != 1 || got[0] != "read" {
		t.Fatalf("req 6 exclude_tools = %v, want [read] after 2 consecutive read errors", got)
	}

	// Verify [window nearly full: ...] results never trigger exclude_tools.
	var st banRepeatToolState
	nf := proto.ToolFinished{ID: "x", Outcome: proto.OutcomeOK, Result: nearlyFullOpen + " this output (4000 bytes)]"}
	st.observe("read", json.RawMessage(`{"path":"a.go"}`), nf, tools.Result{Text: nf.Result}, true)
	st.observe("read", json.RawMessage(`{"path":"a.go"}`), nf, tools.Result{Text: nf.Result}, true)
	if got := st.active(); len(got) != 0 {
		t.Fatalf("nearlyFull repeat triggered exclude_tools = %v, want none", got)
	}
}
