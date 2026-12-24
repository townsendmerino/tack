package loop

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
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
