package loop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/tools"
)

// innerCalls runs a run_script call's inner calls (tools.WithInnerCall) the way the loop runs a call of its own:
//   - only a read-only tool runs, as a top-level read-only call does with no permission decision (permit); the read
//     deny-list (perms.IsSecret) is the tools' own, through Workspace.Resolve, so it holds inside a script as outside;
//   - each call is charged to the turn's and the session's tool-call budgets as it runs, and a call past either is
//     refused, so a call after the script in the same turn sees what the script spent;
//   - its result is redacted and its control characters escaped before the script sees it, so no script can rebuild a
//     credential the redaction caught; the kinds caught are kept for the call's tool.finished.
type innerCalls struct {
	s     *Session
	turn  *int // the turn's tool calls so far
	bud   Budget
	kinds []string
}

func (c *innerCalls) call(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	t, ok := c.s.cfg.Tools.Get(name)
	if !ok || !t.ReadOnly() || name == tools.ScriptTool {
		return tools.Result{Text: "error: not run: " + name + " is not a read-only tool", IsError: true}, nil
	}
	if *c.turn >= c.bud.MaxToolCalls || c.s.calls >= c.bud.SessionToolCalls {
		return tools.Result{}, tools.ErrBudgetSpent
	}
	*c.turn++
	c.s.calls++
	r, err := t.Run(ctx, c.s.cfg.WS, input)
	var k []string
	if err != nil { // its message reaches the script and the outputs: redacted as a result is
		msg, ek := perms.Redact(err.Error())
		c.kinds = mergeKinds(c.kinds, ek)
		return r, errors.New(escapeControl(msg))
	}
	r.Text, k = perms.Redact(r.Text)
	c.kinds = mergeKinds(c.kinds, k)
	r.Text = escapeControl(r.Text)
	return r, nil
}

// mergeKinds adds the kinds in add not already in kinds.
func mergeKinds(kinds, add []string) []string {
	for _, k := range add {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	return kinds
}
