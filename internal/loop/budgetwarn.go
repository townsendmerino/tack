package loop

import (
	"fmt"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

// The warning before a per-turn budget ends the turn (Config.BudgetWarning;
// docs/tasks/task-loop-lessons-from-codeaf-2026-12.md, L5). It is given at most once a turn, after the tool results of
// the next request, as steering is (steer.go), and recorded as budget.warning so Rebuild makes the same request.

// budgetWarnPercent is the share of a per-turn budget whose use brings the warning: it leaves a fifth to finish in.
const budgetWarnPercent = 80

// nearBudget is the warning for the per-turn budget most used, when one has used budgetWarnPercent of its limit. sent
// is the requests already sent, so the one carrying the warning is among those left. edit says the turn is an edit
// task's, which ends by calling done.
func nearBudget(b Budget, sent, calls, tokens int, elapsed time.Duration, edit bool) (proto.BudgetWarning, bool) {
	var w proto.BudgetWarning
	share, left := 0.0, ""
	for _, c := range []struct {
		name        string
		used, limit float64
		left        func() string
	}{
		{"requests", float64(sent), float64(b.MaxRequests), func() string {
			return fmt.Sprintf("%d of its %d model requests are left, counting this one", b.MaxRequests-sent, b.MaxRequests)
		}},
		{"tool_calls", float64(calls), float64(b.MaxToolCalls), func() string {
			return fmt.Sprintf("%d of its %d tool calls are left", max(0, b.MaxToolCalls-calls), b.MaxToolCalls)
		}},
		{"wall_ms", float64(elapsed.Milliseconds()), float64(b.MaxWall.Milliseconds()), func() string {
			return fmt.Sprintf("%s of its %s of time are left", (b.MaxWall - elapsed).Round(time.Second), b.MaxWall)
		}},
		{"tokens", float64(tokens), float64(b.TurnTokens), func() string {
			return fmt.Sprintf("%d of its %d tokens are left", b.TurnTokens-tokens, b.TurnTokens)
		}},
	} {
		if c.used*100 >= budgetWarnPercent*c.limit && c.used/c.limit > share {
			share, left = c.used/c.limit, c.left()
			w = proto.BudgetWarning{Budget: c.name, Limit: c.limit, Value: c.used}
		}
	}
	if share == 0 {
		return w, false
	}
	finish := "give your answer."
	if edit {
		finish = "make your last change and call done."
	}
	w.Text = fmt.Sprintf("[tack: this turn is near its budget: %s. Finish the most important part now, then %s]", left, finish)
	return w, true
}
