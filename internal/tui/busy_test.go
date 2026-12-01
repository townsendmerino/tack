package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/proto"
)

// TestStatusShowsWhatIsInFlight: while a request is out the status line says which request of the turn it is and its
// phase, reading the prompt (with the prompt's estimate) until the first streamed token, then writing; a running tool
// says so; between them, and after the turn, nothing is in flight. A new turn counts its requests from 1.
func TestStatusShowsWhatIsInFlight(t *testing.T) {
	var s Status
	apply := func(typ proto.EventType, p any) string {
		s.Apply(event(t, typ, p))
		return s.Line()
	}
	user := proto.UserMessage{Content: []proto.ContentBlock{proto.Text("go")}}
	steps := []struct {
		typ      proto.EventType
		payload  any
		want, no string
	}{
		{proto.EvUserMessage, user, "", "request"},
		{proto.EvRequestSent, proto.RequestSent{Request: 7, Server: "s", Model: "m", Prompt: 2140}, "request 1 · reading the prompt · ~2.1k prompt", "writing"},
		{proto.EvAssistantDelta, proto.AssistantDelta{Kind: "text", Text: "Hm"}, "request 1 · writing", "reading"},
		{proto.EvAssistantMessage, proto.AssistantMessage{}, "", "request 1"},
		{proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "bash"}, "", "running"},
		{proto.EvToolStarted, proto.ToolStarted{ID: "c1"}, "running bash", "request"},
		{proto.EvToolFinished, proto.ToolFinished{ID: "c1", Outcome: proto.OutcomeOK}, "", "running"},
		{proto.EvRequestSent, proto.RequestSent{Request: 8, Server: "s", Model: "m"}, "request 2 · reading the prompt", "~"},
		{proto.EvRequestSent, proto.RequestSent{Request: 0, Server: "s", Model: "m"}, "summarizing", "request 3"},
		{proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}, "", "request"},
		{proto.EvUserMessage, user, "", "request"},
		{proto.EvRequestSent, proto.RequestSent{Request: 9, Server: "s", Model: "m"}, "request 1 · reading the prompt", ""},
	}
	for i, st := range steps {
		line := apply(st.typ, st.payload)
		if st.want != "" && !strings.Contains(line, st.want) || st.no != "" && strings.Contains(line, st.no) {
			t.Errorf("step %d (%s): %q, want %q and not %q", i, st.typ, line, st.want, st.no)
		}
	}
}

// TestTheClockTicksTheElapsedTime: the terminal layer's ticks give the status line its elapsed time, counted from when
// the current phase began, so a new phase starts from 0; a tick re-arms the next, and with nothing in flight no time is
// shown. The View alone, with no ticks, shows none, so recorded streams render the same frame every time.
func TestTheClockTicksTheElapsedTime(t *testing.T) {
	a := &App{Backend: &fakeBackend{}}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 6})
	t0 := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	if _, cmd := a.Update(TickMsg(t0)); cmd == nil {
		t.Fatal("a tick did not arm the next")
	}
	a.Update(EventMsg(event(t, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "s", Model: "m", Prompt: 900})))
	a.Update(TickMsg(t0.Add(3 * time.Second)))
	if f := a.Frame(); !strings.Contains(f, "reading the prompt · ~0.9k prompt · 3s") {
		t.Errorf("after 3 s:\n%s", f)
	}
	a.Update(TickMsg(t0.Add(75 * time.Second)))
	if f := a.Frame(); !strings.Contains(f, "· 1m15s") {
		t.Errorf("after 75 s:\n%s", f)
	}
	a.Update(EventMsg(event(t, proto.EvAssistantDelta, proto.AssistantDelta{Kind: "text", Text: "x"})))
	a.Update(TickMsg(t0.Add(77 * time.Second)))
	if f := a.Frame(); !strings.Contains(f, "writing · ~0.9k prompt · 2s") {
		t.Errorf("writing, 2 s after it began:\n%s", f)
	}
	var alone View // the same events, no clock
	alone.Apply(event(t, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "s", Model: "m", Prompt: 900}))
	alone.Apply(event(t, proto.EvAssistantDelta, proto.AssistantDelta{Kind: "text", Text: "x"}))
	if line := alone.Render(100, 3); !strings.Contains(line, "writing · ~0.9k prompt") || strings.Contains(line, "prompt · ") {
		t.Errorf("the View alone:\n%s", line)
	}
	a.Update(EventMsg(event(t, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn})))
	a.Update(TickMsg(t0.Add(80 * time.Second)))
	if f := a.Frame(); strings.Contains(f, "writing") || strings.Contains(f, "· 3s") || strings.Contains(f, "1m") {
		t.Errorf("after the turn:\n%s", f)
	}
}

// TestAFinishedToolSaysHowLongItRan: a finished tool's line ends with the time from its tool.started to its
// tool.finished, read from the events' own times, so a replay draws the same line.
func TestAFinishedToolSaysHowLongItRan(t *testing.T) {
	var v View
	t0 := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	at := func(e proto.Event, d time.Duration) proto.Event { e.Time = t0.Add(d); return e }
	v.Apply(at(ev(t, 1, proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "bash", Input: []byte(`{"command":"go test ./..."}`)}), 0))
	v.Apply(at(ev(t, 2, proto.EvToolStarted, proto.ToolStarted{ID: "c1"}), 0))
	v.Apply(at(ev(t, 3, proto.EvToolFinished, proto.ToolFinished{ID: "c1", Outcome: proto.OutcomeOK, Result: "ok"}), 2500*time.Millisecond))
	v.Apply(at(ev(t, 4, proto.EvToolCall, proto.ToolCall{ID: "c2", Name: "read", Input: []byte(`{"path":"a.go"}`)}), 3*time.Second))
	v.Apply(at(ev(t, 5, proto.EvToolStarted, proto.ToolStarted{ID: "c2"}), 3*time.Second))
	v.Apply(at(ev(t, 6, proto.EvToolFinished, proto.ToolFinished{ID: "c2", Outcome: proto.OutcomeOK, Result: "x"}), 3*time.Second+20*time.Millisecond))
	f := v.Render(80, 10)
	if !strings.Contains(f, "ok · 2.5s") {
		t.Errorf("a 2.5 s run:\n%s", f)
	}
	if strings.Contains(f, "x · 0") {
		t.Errorf("a run under 0.1 s shows a time:\n%s", f)
	}
}

// TestAToolCutOffByACrashShowsNoTime: a call started before a crash ends when recovery writes it off (outcome unknown),
// which says nothing about how long it ran, so its line shows no time.
func TestAToolCutOffByACrashShowsNoTime(t *testing.T) {
	var v View
	t0 := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	v.Apply(ev(t, 1, proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "bash", Input: []byte(`{"command":"go test"}`)}))
	started := ev(t, 2, proto.EvToolStarted, proto.ToolStarted{ID: "c1"})
	started.Time = t0
	v.Apply(started)
	done := ev(t, 3, proto.EvToolFinished, proto.ToolFinished{ID: "c1", Outcome: proto.OutcomeUnknown, Result: "interrupted"})
	done.Time = t0.Add(5 * time.Minute)
	v.Apply(done)
	if f := v.Render(80, 6); strings.Contains(f, "5m00s") {
		t.Errorf("a written-off call shows a time:\n%s", f)
	}
}
