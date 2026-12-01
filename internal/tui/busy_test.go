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
	t0 := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	clock := t0 // when each event arrives, here at the tick before it
	a := &App{Backend: &fakeBackend{}, Now: func() time.Time { return clock }}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 6})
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
	clock = t0.Add(75 * time.Second)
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

// TestNothingInFlightOutlivesItsEnd: a phase clears on every event that ends or interrupts it, not only turn.end: the
// summarizer's usage or the compaction it made, an error the loop will not retry, a halt, a hold, a budget, so no clock
// runs on for work that stopped. An error it will retry leaves the request in flight.
func TestNothingInFlightOutlivesItsEnd(t *testing.T) {
	summarizing := func(s *Status) {
		s.Apply(event(t, proto.EvRequestSent, proto.RequestSent{Request: 0, Server: "s", Model: "m"}))
	}
	reading := func(s *Status) {
		s.Apply(event(t, proto.EvRequestSent, proto.RequestSent{Request: 4, Server: "s", Model: "m"}))
	}
	for _, c := range []struct {
		name  string
		start func(*Status)
		typ   proto.EventType
		p     any
		clear bool
	}{
		{"the summarizer's usage", summarizing, proto.EvUsage, proto.Usage{Request: 0, Server: "s", Prompt: 900}, true},
		{"a compaction", summarizing, proto.EvCompaction, proto.Compaction{Request: 5, Trigger: "summary"}, true},
		{"an error not retried", reading, proto.EvError, proto.ErrorEvent{Class: "server", Message: "x"}, true},
		{"an error retried", reading, proto.EvError, proto.ErrorEvent{Class: "server", Message: "x", Retrying: true}, false},
		{"a store error, which the turn goes on past", reading, proto.EvError, proto.ErrorEvent{Class: proto.ErrorClassStore, Message: "x"}, false},
		{"a halt", reading, proto.EvDaemonHalted, proto.DaemonHalted{Trigger: proto.HaltByCommand}, true},
		{"a hold", reading, proto.EvSessionHeld, proto.SessionHeld{Commands: []string{"rm"}}, true},
		{"a budget", reading, proto.EvBudgetExceeded, proto.BudgetExceeded{Budget: "requests", Limit: 3}, true},
	} {
		var s Status
		c.start(&s)
		began := s.Began
		s.Apply(event(t, c.typ, c.p))
		if cleared := s.Phase == ""; cleared != c.clear || c.clear && s.Began == began {
			t.Errorf("%s: phase %q (began %d, was %d), want cleared %v", c.name, s.Phase, s.Began, began, c.clear)
		}
	}
}

// TestParallelToolsRunTogether: tools started together show as one phase, named while one runs and counted while more
// do, its clock running from the first start to the last finish; a start for a call the screen never saw is "a tool";
// the turn's end forgets its calls.
func TestParallelToolsRunTogether(t *testing.T) {
	var s Status
	apply := func(typ proto.EventType, p any) { s.Apply(event(t, typ, p)) }
	apply(proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "bash"})
	apply(proto.EvToolCall, proto.ToolCall{ID: "c2", Name: "read"})
	apply(proto.EvToolStarted, proto.ToolStarted{ID: "c1"})
	began := s.Began
	if s.Phase != "running bash" {
		t.Errorf("one running: %q", s.Phase)
	}
	apply(proto.EvToolStarted, proto.ToolStarted{ID: "c2"})
	if s.Phase != "running 2 tools" {
		t.Errorf("two running: %q", s.Phase)
	}
	apply(proto.EvToolFinished, proto.ToolFinished{ID: "c1", Outcome: proto.OutcomeOK})
	if s.Phase != "running read" || s.Began != began {
		t.Errorf("one left: %q, began %d (was %d)", s.Phase, s.Began, began)
	}
	apply(proto.EvToolStarted, proto.ToolStarted{ID: "c9"})
	if s.Phase != "running 2 tools" {
		t.Errorf("an unseen call beside one: %q", s.Phase)
	}
	apply(proto.EvToolFinished, proto.ToolFinished{ID: "c2", Outcome: proto.OutcomeOK})
	if s.Phase != "running a tool" {
		t.Errorf("only the unseen call: %q", s.Phase)
	}
	apply(proto.EvToolFinished, proto.ToolFinished{ID: "c9", Outcome: proto.OutcomeOK})
	if s.Phase != "" || s.Began == began {
		t.Errorf("all finished: %q", s.Phase)
	}
	apply(proto.EvToolCall, proto.ToolCall{ID: "c3", Name: "grep"})
	apply(proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn})
	if len(s.tools) != 0 || len(s.running) != 0 {
		t.Errorf("after the turn: %d calls, %d running", len(s.tools), len(s.running))
	}
}

// TestTheClockCountsFromTheEventsArrival: a phase's time counts from when its event arrived (App.Now), not from the tick
// before it, so a request that went out just before a tick does not show a second it has not had.
func TestTheClockCountsFromTheEventsArrival(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
	arrival := t0.Add(900 * time.Millisecond)
	a := &App{Backend: &fakeBackend{}, Now: func() time.Time { return arrival }}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 6})
	a.Update(TickMsg(t0))
	a.Update(EventMsg(event(t, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "s", Model: "m"})))
	a.Update(TickMsg(t0.Add(1500 * time.Millisecond)))
	if f := a.Frame(); strings.Contains(f, "· 1s") {
		t.Errorf("0.6 s after it arrived:\n%s", f)
	}
	a.Update(TickMsg(t0.Add(2 * time.Second)))
	if f := a.Frame(); !strings.Contains(f, "reading the prompt · 1s") {
		t.Errorf("1.1 s after it arrived:\n%s", f)
	}
}
