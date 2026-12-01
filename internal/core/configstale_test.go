package core

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestANewSessionIsRefusedWhenTheConfigChanged: once Options.ConfigStale says the config file changed, session/new is
// refused with CodeConfigChanged and its message, daemon/status says so, and a session made before it runs on with the
// config it started with. Without the check (tack run's own core) nothing is refused.
func TestANewSessionIsRefusedWhenTheConfigChanged(t *testing.T) {
	f := newFixture(t, goinfertest.Says("first"), goinfertest.Says("second"))
	var stale atomic.Pointer[string] // written here, read on the connection's goroutine
	stale.Store(new(""))
	f.core.opt.ConfigStale = func() string { return *stale.Load() }
	ws := gitWorkspace(t, "")
	before, err := f.sessionIn(t, ws, proto.ModePlan)
	if err != nil {
		t.Fatal(err)
	}
	var st proto.DaemonStatusResult
	if err := f.client.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err != nil || st.ConfigStale {
		t.Fatalf("unchanged: stale %v, %v", st.ConfigStale, err)
	}
	const why = "the config changed; restart the daemon: tack daemon stop"
	stale.Store(new(why))
	_, err = f.sessionIn(t, ws, proto.ModePlan)
	var pe *proto.Error
	if !errors.As(err, &pe) || pe.Code != proto.CodeConfigChanged || pe.Message != why {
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

// TestReopenAndForkAreRefusedWhenTheConfigChanged: a session not loaded in this core is reopened from its log with the
// core's config, and a fork makes one, so both are refused like session/new once the config changed; a session already
// loaded is not reopened and runs on.
func TestReopenAndForkAreRefusedWhenTheConfigChanged(t *testing.T) {
	f := newFixture(t, goinfertest.Says("first"), goinfertest.Says("second"))
	ws := gitWorkspace(t, "")
	sid, err := f.sessionIn(t, ws, proto.ModePlan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	f.prompt(t, sid, "go")
	f.waitTurnEnd(t)

	g := newFixture(t) // another core over the same store: sid is not loaded in it
	g.core.opt.Store = f.core.opt.Store
	g.core.opt.ConfigStale = func() string { return "changed; tack daemon stop" }
	var pe *proto.Error
	err = g.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	if !errors.As(err, &pe) || pe.Code != proto.CodeConfigChanged {
		t.Errorf("reopen: %v", err)
	}
	err = g.client.Call(proto.MethodSessionFork, proto.SessionForkParams{Session: sid, AtSeq: 1}, nil)
	if !errors.As(err, &pe) || pe.Code != proto.CodeConfigChanged {
		t.Errorf("fork: %v", err)
	}
	f.core.opt.ConfigStale = g.core.opt.ConfigStale // the loaded session's own core: it runs on
	f.prompt(t, sid, "again")
	f.waitTurnEnd(t)
}

// TestStatusNamesTheAppliedProfile: daemon/status names Options.Profile, the profile the daemon's config applied.
func TestStatusNamesTheAppliedProfile(t *testing.T) {
	f := newFixtureSet(t, goinfertest.NewScripted("m", 16384), func(o *Options) { o.Profile = "interactive-v1" })
	var st proto.DaemonStatusResult
	if err := f.client.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err != nil || st.Profile != "interactive-v1" {
		t.Errorf("profile %q, %v", st.Profile, err)
	}
}
