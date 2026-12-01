package loop

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestPreflightEnvironmentEndsTheTurnBeforeAnyRequest: a check the environment failed is recorded, its output cut to
// its last PreflightOutputMax bytes, and the turn ends StopEnvironment with nothing sent to the model. The log still
// rebuilds the conversation.
func TestPreflightEnvironmentEndsTheTurnBeforeAnyRequest(t *testing.T) {
	h := newHarness(t, Budget{}, goinfertest.Says("never asked"))
	long := strings.Repeat("x", proto.PreflightOutputMax) + "the end"
	h.sess.cfg.Preflight = func(context.Context) proto.Preflight {
		return proto.Preflight{Command: "go build ./...", Outcome: proto.PreflightEnvironment, Reason: "the sandbox refused", Output: long}
	}
	stop, err := h.sess.Turn(context.Background(), "Fix it.")
	if err != nil || stop != proto.StopEnvironment {
		t.Fatalf("stop %q, %v", stop, err)
	}
	if len(h.script.Requests) != 0 {
		t.Fatalf("%d requests sent", len(h.script.Requests))
	}
	ps := h.payloads(proto.EvPreflight)
	if len(ps) != 1 {
		t.Fatalf("%d preflight events", len(ps))
	}
	if p := ps[0].(proto.Preflight); p.Reason != "the sandbox refused" || len(p.Output) != proto.PreflightOutputMax || !strings.HasSuffix(p.Output, "the end") {
		t.Fatalf("recorded %+v", p)
	}
	h.checkRebuild(t)
}

// TestPreflightLeavesTheRequestsAsTheyWere: with a check that passes, or one the code fails, every request the model is
// sent is the same bytes as with no preflight at all; the check runs at the first turn only.
func TestPreflightLeavesTheRequestsAsTheyWere(t *testing.T) {
	replies := []goinfertest.Reply{goinfertest.Says("one"), goinfertest.Says("two")}
	run := func(p *proto.Preflight) ([][]byte, int) {
		h := newHarness(t, Budget{}, replies...)
		calls := 0
		if p != nil {
			h.sess.cfg.Preflight = func(context.Context) proto.Preflight { calls++; return *p }
		}
		for _, q := range []string{"First.", "Second."} {
			if stop, err := h.sess.Turn(context.Background(), q); err != nil || stop != proto.StopEndTurn {
				t.Fatalf("stop %q, %v", stop, err)
			}
		}
		h.checkRebuild(t)
		var out [][]byte
		for _, r := range h.script.Requests {
			out = append(out, r)
		}
		return out, calls
	}
	off, _ := run(nil)
	for _, p := range []proto.Preflight{
		{Command: "go build ./...", Outcome: proto.PreflightPassed},
		{Command: "go build ./...", Outcome: proto.PreflightFailed, Output: "./x.go:3: undefined: c"},
	} {
		on, calls := run(&p)
		if calls != 1 {
			t.Errorf("%s: the check ran %d times over two turns, want 1", p.Outcome, calls)
		}
		if len(on) != len(off) || len(off) != 2 {
			t.Fatalf("%s: %d requests, %d without", p.Outcome, len(on), len(off))
		}
		for i := range off {
			if !bytes.Equal(on[i], off[i]) {
				t.Errorf("%s: request %d differs:\n on: %s\noff: %s", p.Outcome, i+1, on[i], off[i])
			}
		}
	}
}

// TestPreflightCancelledIsACancel: a turn cancelled while its preflight runs ends "cancelled", not "environment", even
// when the check, cut short, reports the environment's failure; nothing of the check is recorded and nothing is sent.
func TestPreflightCancelledIsACancel(t *testing.T) {
	h := newHarness(t, Budget{}, goinfertest.Says("never asked"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.sess.cfg.Preflight = func(context.Context) proto.Preflight {
		cancel() // the user cancels while the build runs, and the killed build looks like the environment's failure
		return proto.Preflight{Command: "go build ./...", Outcome: proto.PreflightEnvironment, Reason: "killed"}
	}
	stop, err := h.sess.Turn(ctx, "Fix it.")
	if err != nil || stop != proto.StopCancelled {
		t.Fatalf("stop %q, %v; want cancelled", stop, err)
	}
	if n := len(h.payloads(proto.EvPreflight)); n != 0 || len(h.script.Requests) != 0 {
		t.Fatalf("%d preflight events, %d requests", n, len(h.script.Requests))
	}
}

// TestPreflightTimeIsNotChargedToTheTurn: the time preflight's check takes does not count against the turn's wall budget.
// A check that takes an hour by the session's clock, against a one-minute budget, leaves the turn to run and end
// normally; without the shift it would trip wall_ms at once.
func TestPreflightTimeIsNotChargedToTheTurn(t *testing.T) {
	b := testBudget
	b.MaxWall = time.Minute
	h := newHarness(t, b, goinfertest.Says("done"))
	now := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	h.sess.cfg.Now = func() time.Time { return now }
	h.sess.cfg.Preflight = func(context.Context) proto.Preflight {
		now = now.Add(time.Hour) // a slow build
		return proto.Preflight{Command: "go build ./...", Outcome: proto.PreflightPassed}
	}
	if stop, err := h.sess.Turn(context.Background(), "hi"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("stop %q, %v; budgets tripped: %v", stop, err, h.payloads(proto.EvBudgetExceeded))
	}
}
