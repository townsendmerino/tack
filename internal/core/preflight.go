package core

import (
	"context"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/tools"
)

// PreflightCap is the most time [run] preflight's build check may take before it is killed. A check killed at the cap
// is the code's failure, not the environment's (shell.EnvironmentFailure).
const PreflightCap = 2 * time.Minute

// preflightCheck is loop.Config.Preflight for a session in root: its build check (tools.BuildCheck: declared, the
// workspace's [[verify]] build, else Go's build; never its tests) run once through the session's own sandboxed shell, as its bash calls run,
// and judged by shell.EnvironmentFailure. The owner turned it on, so it is approved by mode; the sandbox still holds
// it.
func preflightCheck(sh tools.Shell, root, declared string) func(context.Context) proto.Preflight {
	return func(ctx context.Context) proto.Preflight {
		cmd := tools.BuildCheck(root, declared)
		if cmd == "" {
			return proto.Preflight{}
		}
		p := proto.Preflight{Command: cmd}
		res, err := sh.Run(shell.WithApproval(ctx, perms.ByMode), cmd, PreflightCap)
		switch why := shell.EnvironmentFailure(res); {
		case ctx.Err() != nil: // a cancel or a halt stopped it: neither the environment's nor the code's
			return proto.Preflight{}
		case err != nil:
			p.Outcome, p.Reason = proto.PreflightEnvironment, err.Error()
		case why != "":
			p.Outcome, p.Reason = proto.PreflightEnvironment, why
		case res.Exit != 0:
			p.Outcome = proto.PreflightFailed
		default:
			p.Outcome = proto.PreflightPassed
		}
		p.Output = res.Output
		return p
	}
}
