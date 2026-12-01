package tui

import (
	tea "github.com/charmbracelet/bubbletea"

	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

func event(t *testing.T, typ proto.EventType, payload any) proto.Event {
	t.Helper()
	ev, err := proto.NewEvent(0, time.Now(), typ, 0, payload)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// TestStatusLineShowsAFirstLoad: the status line says "loading model on nobara" while the session's model server
// loads (DESIGN §8.2, §10), and drops it once the server is ready; then it shows the window's fill and reused share.
func TestStatusLineShowsAFirstLoad(t *testing.T) {
	var s Status
	s.Apply(event(t, proto.EvSessionCreated, proto.SessionCreated{Workspace: "/w", Model: "main", Mode: proto.ModePlan}))
	s.Apply(event(t, proto.EvModelStatus, proto.ModelStatus{Server: "nobara", State: "loading", Message: "loading model on nobara"}))
	if line := s.Line(); !strings.Contains(line, "loading model on nobara") || !strings.Contains(line, "plan") {
		t.Fatalf("while loading: %q", line)
	}
	s.Apply(event(t, proto.EvModelStatus, proto.ModelStatus{Server: "nobara", State: "ready"}))
	reused := 9860
	s.Window = 16384
	s.Apply(event(t, proto.EvUsage, proto.Usage{Request: 1, Server: "goinfer@nobara", Prompt: 11240, Reused: &reused}))
	line := s.Line()
	if strings.Contains(line, "loading") || !strings.Contains(line, "11.2k/16.4k") || !strings.Contains(line, "88% reused") {
		t.Fatalf("once serving: %q; want no load, and the window's fill with its reused share", line)
	}
}

// TestStatusLineShowsAMove: a turn moved off this machine's model under memory pressure says so until its server
// serves.
func TestStatusLineShowsAMove(t *testing.T) {
	var s Status
	s.Apply(event(t, proto.EvModelStatus, proto.ModelStatus{Server: "nobara", State: "moved", Message: "memory pressure is critical on this machine; using nobara"}))
	if line := s.Line(); !strings.Contains(line, "using nobara") || !strings.Contains(line, "nobara") {
		t.Fatalf("after a move: %q", line)
	}
	s.Apply(event(t, proto.EvModelStatus, proto.ModelStatus{Server: "nobara", State: "ready"}))
	if line := s.Line(); strings.Contains(line, "using nobara") {
		t.Fatalf("once serving: %q", line)
	}
}

// TestStatusLineDropsAMoveOnceARequestGoesOut: a moved turn's notice lasts until a request goes out, on whatever
// server: one back on this machine's model says no "ready", nor does a remote that was already serving.
func TestStatusLineDropsAMoveOnceARequestGoesOut(t *testing.T) {
	var s Status
	s.Apply(event(t, proto.EvModelStatus, proto.ModelStatus{Server: "nobara", State: "moved", Message: "memory pressure is warning on this machine; using nobara"}))
	s.Apply(event(t, proto.EvRequestSent, proto.RequestSent{Request: 1, Model: "q", Server: "goinfer@local"}))
	if line := s.Line(); strings.Contains(line, "using nobara") || !strings.Contains(line, "goinfer@local") {
		t.Fatalf("a turn back on this machine: %q; want the move gone and the local server named", line)
	}
}

// TestStatusLineIgnoresTheSummarizer: the summarizer's request (request 0, outside the conversation) changes neither the
// model nor the prompt the line shows; it changes only what is in flight ("summarizing").
func TestStatusLineIgnoresTheSummarizer(t *testing.T) {
	var s Status
	s.Apply(event(t, proto.EvRequestSent, proto.RequestSent{Request: 1, Model: "q", Server: "goinfer@local"}))
	s.Apply(event(t, proto.EvUsage, proto.Usage{Request: 1, Server: "goinfer@local", Prompt: 9000}))
	s.Apply(event(t, proto.EvRequestSent, proto.RequestSent{Request: 0, Model: "q-fast", Server: "goinfer@local"}))
	s.Apply(event(t, proto.EvUsage, proto.Usage{Request: 0, Server: "goinfer@local", Prompt: 3000}))
	if after := s.Line(); !strings.HasPrefix(after, "q @ goinfer@local · ") || !strings.HasSuffix(after, " · 9.0k") ||
		strings.Contains(after, "q-fast") || strings.Contains(after, "3.0k") {
		t.Errorf("the summarizer moved the model or the fill: %q", after)
	}
}

// TestStatusLineNeverShowsAnUnreportedReuseAsZero: a server that reports no reuse gets the fill alone, not "0% reused"
// (DESIGN principle 6, measured or labelled).
func TestStatusLineNeverShowsAnUnreportedReuseAsZero(t *testing.T) {
	var s Status
	reused := 500
	s.Apply(event(t, proto.EvUsage, proto.Usage{Request: 1, Server: "openai@x", Prompt: 1000, Reused: &reused}))
	s.Apply(event(t, proto.EvUsage, proto.Usage{Request: 2, Server: "openai@x", Prompt: 1200}))
	if line := s.Line(); strings.Contains(line, "reused") || !strings.Contains(line, "1.2k") {
		t.Errorf("no reuse reported: %q; want the fill alone", line)
	}
}

// TestAModeChangeUpdatesTheStatusLine: mode.changed sets the mode the status line shows, and the transcript notes it.
func TestAModeChangeUpdatesTheStatusLine(t *testing.T) {
	var v View
	v.Apply(ev(t, 1, proto.EvSessionCreated, proto.SessionCreated{Workspace: "/w", Model: "m", Mode: proto.ModePlan}))
	if !strings.Contains(v.Status.Line(), "plan") {
		t.Fatalf("status %q", v.Status.Line())
	}
	v.Apply(ev(t, 2, proto.EvModeChanged, proto.ModeChanged{Mode: proto.ModeAsk, By: "user"}))
	if l := v.Status.Line(); !strings.Contains(l, "ask") || strings.Contains(l, "plan") {
		t.Errorf("status %q", l)
	}
	if f := v.Render(60, 8); !strings.Contains(f, "mode is now ask") {
		t.Errorf("no note:\n%s", f)
	}
	v.Apply(ev(t, 3, proto.EvModeChanged, proto.ModeChanged{Mode: proto.ModePlan, By: "system"}))
	if f := v.Render(100, 8); !strings.Contains(f, "stays as it was") {
		t.Errorf("no note for an undone change:\n%s", f)
	}
}

// TestStatusLineSaysTheDaemonRunsAnOlderConfig: a ConfigMsg saying the daemon's config is older than the file puts it on
// the status line, and one saying it is current takes it off.
func TestStatusLineSaysTheDaemonRunsAnOlderConfig(t *testing.T) {
	a := &App{Backend: &fakeBackend{}}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 6})
	a.Update(ConfigMsg{Stale: true})
	if f := a.Frame(); !strings.Contains(f, "daemon running with an older config") {
		t.Errorf("stale:\n%s", f)
	}
	a.Update(ConfigMsg{Stale: false})
	if f := a.Frame(); strings.Contains(f, "older config") {
		t.Errorf("current:\n%s", f)
	}
}
