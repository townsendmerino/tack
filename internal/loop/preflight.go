package loop

import (
	"context"

	"github.com/townsendmerino/tack/internal/proto"
)

// preflight runs Config.Preflight at the session's first turn and records what it found, caused by the turn's
// user.message. It reports whether the environment failed the check, so the turn must end before any request. A
// check that does not apply (no command), or one the turn's cancel or halt cut short, records nothing.
func (s *Session) preflight(ctx context.Context, first bool, cause int64) (bool, error) {
	if !first || s.cfg.Preflight == nil {
		return false, nil
	}
	p := s.cfg.Preflight(ctx)
	if p.Command == "" || ctx.Err() != nil { // none applied, or the turn was cancelled or halted under it: not a result
		return false, nil
	}
	if n := len(p.Output); n > proto.PreflightOutputMax {
		p.Output = p.Output[n-proto.PreflightOutputMax:]
	}
	if _, err := s.record(proto.EvPreflight, cause, p); err != nil {
		return false, err
	}
	return p.Outcome == proto.PreflightEnvironment, nil
}
