package loop

import (
	"context"
	"testing"

	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// lateSource serves through a server whose response completes although the turn was cancelled while it was on its way:
// Stream cancels the turn's context, as session/cancel does, then answers anyway, as an HTTP client can when the
// response arrives as the cancel lands.
type lateSource struct {
	models.Source
	cancel context.CancelCauseFunc
}

func (l lateSource) Ensure(ctx context.Context) (server.Server, error) {
	srv, err := l.Source.Ensure(ctx)
	return lateServer{Server: srv, cancel: l.cancel}, err
}

type lateServer struct {
	server.Server
	cancel context.CancelCauseFunc
}

func (l lateServer) Stream(_ context.Context, req server.Request, onDelta func(server.Delta)) (*server.Response, error) {
	l.cancel(ErrUserCancel)
	return l.Server.Stream(context.Background(), req, onDelta)
}

// TestACancelThatLandsAsTheResponseCompletesEndsTheTurnCancelled: a turn cancelled while its response was on its way
// ends cancelled even when the response arrives whole: the user asked to stop, and a turn that ended normally would
// let a queued follow-up start on its own (core's afterTurn).
func TestACancelThatLandsAsTheResponseCompletesEndsTheTurnCancelled(t *testing.T) {
	h := newHarness(t, Budget{}, goinfertest.Says("done"))
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	h.sess.cfg.Source = lateSource{Source: h.sess.cfg.Source, cancel: cancel}
	if _, err := h.sess.Start("a question"); err != nil {
		t.Fatal(err)
	}
	stop, err := h.sess.Run(ctx)
	if err != nil || stop != proto.StopCancelled {
		t.Fatalf("stop %q, %v; want cancelled", stop, err)
	}
	ends := h.payloads(proto.EvTurnEnd)
	if len(ends) != 1 || ends[0].(proto.TurnEnd).StopReason != proto.StopCancelled {
		t.Fatalf("turn.end %v; want one, cancelled", ends)
	}
	h.checkRebuild(t)
}
