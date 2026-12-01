package core

import (
	"errors"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestANewSessionIsRefusedWhenTheConfigChanged: once Options.ConfigStale says the config file changed, session/new is
// refused with CodeConfigChanged and its message, daemon/status says so, and a session made before it runs on with the
// config it started with. Without the check (tack run's own core) nothing is refused.
func TestANewSessionIsRefusedWhenTheConfigChanged(t *testing.T) {
	f := newFixture(t, goinfertest.Says("first"), goinfertest.Says("second"))
	stale := ""
	f.core.opt.ConfigStale = func() string { return stale }
	ws := gitWorkspace(t, "")
	before, err := f.sessionIn(t, ws, proto.ModePlan)
	if err != nil {
		t.Fatal(err)
	}
	var st proto.DaemonStatusResult
	if err := f.client.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err != nil || st.ConfigStale {
		t.Fatalf("unchanged: stale %v, %v", st.ConfigStale, err)
	}
	stale = "the config changed; restart the daemon: tack daemon stop"
	_, err = f.sessionIn(t, ws, proto.ModePlan)
	var pe *proto.Error
	if !errors.As(err, &pe) || pe.Code != proto.CodeConfigChanged || pe.Message != stale {
		t.Fatalf("a new session after the change: %v", err)
	}
	if err := f.client.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err != nil || !st.ConfigStale {
		t.Errorf("changed: stale %v, %v", st.ConfigStale, err)
	}
	if err := f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: before}, nil); err != nil {
		t.Fatal(err)
	}
	f.prompt(t, before, "go on")
	f.waitTurnEnd(t)

	g := newFixture(t)
	if _, err := g.sessionIn(t, gitWorkspace(t, ""), proto.ModePlan); err != nil {
		t.Errorf("with no check: %v", err)
	}
}
