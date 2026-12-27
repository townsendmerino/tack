package loop

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

type wallApprover func(proto.PermissionRequested) (Approval, error)

func (f wallApprover) Approve(_ context.Context, req proto.PermissionRequested) (Approval, error) {
	return f(req)
}

// TestApprovalWaitIsNotChargedToTurnWallBudget verifies that interactive human approval waits inside Config.Approve
// pause the turn's MaxWall clock (and BudgetWarning's elapsed calculation), while active model/tool wall time outside
// Config.Approve continues to enforce MaxWall.
func TestApprovalWaitIsNotChargedToTurnWallBudget(t *testing.T) {
	t.Run("long_approval_completes_without_warning_or_trip", func(t *testing.T) {
		b := testBudget
		b.MaxWall = 30 * time.Minute
		h := newHarness(t, b,
			goinfertest.Calls("", "e1", "edit", `{"path":"mcp/token_budget.go","old_string":"func applyTokenBudget() {}","new_string":"func applyTokenBudget() {}\n"}`),
			goinfertest.Says("all set"),
		)
		now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
		cfg := h.sess.cfg
		cfg.Tools = tools.New(tools.Options{Write: true})
		cfg.Mode = proto.ModeAsk
		cfg.BudgetWarning = true
		cfg.Perms = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH"), Sandboxed: true}
		cfg.Now = func() time.Time { return now }
		cfg.Approve = wallApprover(func(proto.PermissionRequested) (Approval, error) {
			now = now.Add(45 * time.Minute) // human reviews diff / steps away longer than MaxWall
			return Approval{Allow: true}, nil
		})
		h.sess = New(cfg)

		stop, err := h.sess.Turn(context.Background(), "tidy token_budget.go")
		if err != nil || stop != proto.StopEndTurn {
			t.Fatalf("stop = %q, err = %v; want %q (exceeded: %v)", stop, err, proto.StopEndTurn, h.payloads(proto.EvBudgetExceeded))
		}
		if got := h.payloads(proto.EvBudgetWarning); len(got) != 0 {
			t.Fatalf("unexpected budget warning after approval wait: %+v", got)
		}
	})

	t.Run("active_work_still_trips_max_wall_excluding_approval_wait", func(t *testing.T) {
		b := testBudget
		b.MaxWall = 30 * time.Minute
		h := newHarness(t, b,
			goinfertest.Calls("", "e1", "edit", `{"path":"mcp/token_budget.go","old_string":"func applyTokenBudget() {}","new_string":"func applyTokenBudget() {}\n"}`),
			goinfertest.Calls("", "r2", "read", `{"path":"mcp/token_budget.go"}`),
			goinfertest.Says("unreachable"),
		)
		now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
		cfg := h.sess.cfg
		cfg.Tools = tools.New(tools.Options{Write: true})
		cfg.Mode = proto.ModeAsk
		cfg.BudgetWarning = true
		cfg.Perms = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH"), Sandboxed: true}
		cfg.Now = func() time.Time { return now }
		cfg.Approve = wallApprover(func(proto.PermissionRequested) (Approval, error) {
			now = now.Add(45 * time.Minute)
			return Approval{Allow: true}, nil
		})
		prevEmit := cfg.Emit
		cfg.Emit = func(ev proto.Event) {
			prevEmit(ev)
			if ev.Type == proto.EvToolStarted {
				if ts, err := ev.Decode(); err == nil && ts.(proto.ToolStarted).ID == "r2" {
					now = now.Add(31 * time.Minute) // active tool/model runtime exceeds 30m MaxWall
				}
			}
		}
		h.sess = New(cfg)

		stop, err := h.sess.Turn(context.Background(), "tidy and re-read")
		if err != nil || stop != proto.StopBudget {
			t.Fatalf("stop = %q, err = %v; want %q", stop, err, proto.StopBudget)
		}
		exceeded := h.payloads(proto.EvBudgetExceeded)
		if len(exceeded) != 1 {
			t.Fatalf("BudgetExceeded events = %+v, want 1", exceeded)
		}
		be := exceeded[0].(proto.BudgetExceeded)
		wantVal := float64((31 * time.Minute).Milliseconds())
		if be.Budget != "wall_ms" || be.Value != wantVal {
			t.Fatalf("BudgetExceeded = %+v, want wall_ms with Value=%v (excluding 45m approval wait)", be, wantVal)
		}
	})
}
