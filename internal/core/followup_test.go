package core

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// held is a model server that holds its first /v1/messages request until release is closed, so a test can act while a
// turn is running; started is closed when that request arrives.
type held struct {
	*goinfertest.Scripted
	once             sync.Once
	started, release chan struct{}
}

func holdFirst(replies ...goinfertest.Reply) *held {
	return &held{Scripted: goinfertest.NewScripted("m", 16384, replies...), started: make(chan struct{}), release: make(chan struct{})}
}

func (h *held) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/messages" {
		h.once.Do(func() { close(h.started); <-h.release })
	}
	h.Scripted.ServeHTTP(w, r)
}

func text(s string) []proto.ContentBlock { return []proto.ContentBlock{proto.Text(s)} }

// promptQueued sends a queued prompt and returns its result.
func (f *fixture) promptQueued(t *testing.T, sid proto.SessionID, s string) proto.SessionPromptResult {
	t.Helper()
	var r proto.SessionPromptResult
	if err := f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid, Content: text(s), Queue: true}, &r); err != nil {
		t.Fatalf("queued prompt %q: %v", s, err)
	}
	return r
}

func userTexts(evs []proto.Event) []string {
	var out []string
	for _, ev := range evs {
		if v, err := ev.Decode(); err == nil {
			if m, ok := v.(proto.UserMessage); ok {
				out = append(out, m.Content[0].Text)
			}
		}
	}
	return out
}

func codeOf(err error) int {
	var pe *proto.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return 0
}

// TestAFollowupStartsAfterANormalEnd: while a turn runs, a plain prompt is still refused as busy, and a prompt with queue
// is never busy: it is queued (followup.queued, before the running turn's turn.end) and starts as a turn of its own once
// that turn ends normally, recorded followup.resolved send.
func TestAFollowupStartsAfterANormalEnd(t *testing.T) {
	m := holdFirst(goinfertest.Says("first"), goinfertest.Says("second"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	f.prompt(t, sid, "first task")
	<-m.started
	err := f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid, Content: text("plain")}, nil)
	if codeOf(err) != proto.CodeBusy {
		t.Fatalf("a plain prompt while running: %v; want busy", err)
	}
	if r := f.promptQueued(t, sid, "second task"); r.Followup != "f1" || r.Seq != 0 {
		t.Fatalf("queued: %+v", r)
	}
	close(m.release)
	first := f.waitTurnEnd(t)
	if !slices.Contains(types(first), proto.EvFollowupQueued) {
		t.Fatalf("the first turn's events lack followup.queued: %v", types(first))
	}
	second := f.waitTurnEnd(t)
	if got := userTexts(second); len(got) != 1 || got[0] != "second task" {
		t.Fatalf("the follow-up's turn: %q, %v", got, types(second))
	}
	if !slices.Contains(types(second), proto.EvFollowupResolved) {
		t.Fatalf("no followup.resolved: %v", types(second))
	}
}

// TestAFollowupWaitsAfterACancel: a turn that ends cancelled leaves its follow-up queued; it starts only when the user
// sends it (session/followup send), and a dropped one never starts.
func TestAFollowupWaitsAfterACancel(t *testing.T) {
	m := holdFirst(goinfertest.Says("first"), goinfertest.Says("sent"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	f.prompt(t, sid, "first task")
	<-m.started
	f.promptQueued(t, sid, "next task")
	f.promptQueued(t, sid, "dropped task")
	if err := f.client.Call(proto.MethodSessionCancel, proto.SessionCancelParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	close(m.release)
	f.waitTurnEnd(t)
	f.noTurnStarts(t, "a follow-up started after a cancel")
	if err := f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f2", Action: proto.FollowupDrop}, nil); err != nil {
		t.Fatal(err)
	}
	var r proto.SessionFollowupResult
	if err := f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}, &r); err != nil || r.Seq == 0 {
		t.Fatalf("send: %+v, %v", r, err)
	}
	if got := userTexts(f.waitTurnEnd(t)); len(got) != 1 || got[0] != "next task" {
		t.Fatalf("the sent follow-up's turn: %q", got)
	}
	err := f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f2", Action: proto.FollowupSend}, nil)
	if codeOf(err) != proto.CodeNoFollowup {
		t.Fatalf("sending a dropped follow-up: %v", err)
	}
}

// TestASteerReachesTheRunningTurn: session/steer during a turn's request enters the next request after the tool results
// answering it, recorded as user.steer; with no turn running it is refused.
func TestASteerReachesTheRunningTurn(t *testing.T) {
	m := holdFirst(goinfertest.Calls("", "t1", "glob", `{"pattern":"*.go"}`), goinfertest.Says("done"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	err := f.client.Call(proto.MethodSessionSteer, proto.SessionSteerParams{Session: sid, Content: text("x")}, nil)
	if codeOf(err) != proto.CodeNotRunning {
		t.Fatalf("a steer with no turn: %v", err)
	}
	f.prompt(t, sid, "list the go files")
	<-m.started
	if err := f.client.Call(proto.MethodSessionSteer, proto.SessionSteerParams{Session: sid, Content: text("only the tests")}, nil); err != nil {
		t.Fatal(err)
	}
	close(m.release)
	evs := f.waitTurnEnd(t)
	if !slices.Contains(types(evs), proto.EvUserSteer) || len(m.Requests) != 2 {
		t.Fatalf("events %v, %d requests", types(evs), len(m.Requests))
	}
	var req struct {
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(m.Requests[1], &req); err != nil {
		t.Fatal(err)
	}
	last := req.Messages[len(req.Messages)-1].Content
	if len(last) != 2 || last[0]["type"] != "tool_result" || last[1]["text"] != "only the tests" {
		t.Fatalf("the answer to t1: %v", last)
	}
}

// TestAReopenedSessionShowsItsQueue: the queue a session's log describes is every followup.queued not yet resolved, and
// the next id follows the last one issued.
func TestAReopenedSessionShowsItsQueue(t *testing.T) {
	ev := func(seq int64, typ proto.EventType, p any) proto.Event {
		e, err := proto.NewEvent(seq, time.Now(), typ, 0, p)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	q := followupsFrom([]proto.Event{
		ev(1, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f1", Content: text("a")}),
		ev(2, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f2", Content: text("b")}),
		ev(3, proto.EvFollowupResolved, proto.FollowupResolved{ID: "f1", Action: proto.FollowupSend}),
		ev(4, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f3", Content: text("c")}),
		ev(5, proto.EvFollowupResolved, proto.FollowupResolved{ID: "f3", Action: proto.FollowupDrop}),
	})
	if len(q.items) != 1 || q.items[0].id != "f2" || q.made != 3 {
		t.Fatalf("%+v", q)
	}
}

// TestAFollowupStartsOnce: two sends of one waiting follow-up at once start it once; the other is told it is not queued
// (or that a turn is running). A send refused because a turn runs leaves it queued, and it can be sent after.
func TestAFollowupStartsOnce(t *testing.T) {
	m := holdFirst(goinfertest.Says("first"), goinfertest.Says("second"), goinfertest.Says("third"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	f.prompt(t, sid, "first task")
	<-m.started
	f.promptQueued(t, sid, "next task")
	err := f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}, nil)
	if codeOf(err) != proto.CodeBusy {
		t.Fatalf("a send while the turn runs: %v; want busy", err)
	}
	if err := f.client.Call(proto.MethodSessionCancel, proto.SessionCancelParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	close(m.release)
	f.waitTurnEnd(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() {
			errs[i] = f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}, nil)
		})
	}
	wg.Wait()
	ok := 0
	for _, e := range errs {
		if e == nil {
			ok++
		} else if c := codeOf(e); c != proto.CodeNoFollowup && c != proto.CodeBusy {
			t.Errorf("the losing send: %v", e)
		}
	}
	if ok != 1 {
		t.Fatalf("%d sends started it: %v", ok, errs)
	}
	if got := userTexts(f.waitTurnEnd(t)); len(got) != 1 || got[0] != "next task" {
		t.Fatalf("the follow-up's turn: %q", got)
	}
	f.noTurnStarts(t, "the follow-up started twice")
}

// TestASteerNeverReachesTheNextTurn: a steer the turn ends before delivering (it made no tool call) is taken from the
// loop as the turn ends and queued waiting, so no turn starts on its own; sent by the user, it reaches that turn only as
// its own task, never as a user.steer inside it.
func TestASteerNeverReachesTheNextTurn(t *testing.T) {
	m := holdFirst(goinfertest.Says("first"), goinfertest.Says("second"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	f.prompt(t, sid, "first task")
	<-m.started
	if err := f.client.Call(proto.MethodSessionSteer, proto.SessionSteerParams{Session: sid, Content: text("and the docs")}, nil); err != nil {
		t.Fatal(err)
	}
	close(m.release)
	first := f.waitTurnEnd(t)
	f.noTurnStarts(t, "left steering started a turn of its own")
	if err := f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}, nil); err != nil {
		t.Fatal(err)
	}
	second := f.waitTurnEnd(t)
	if slices.Contains(types(first), proto.EvUserSteer) || slices.Contains(types(second), proto.EvUserSteer) {
		t.Fatalf("a user.steer was recorded: %v / %v", types(first), types(second))
	}
	if got := userTexts(second); len(got) != 1 || got[0] != "and the docs" {
		t.Fatalf("the sent steer's turn: %q", got)
	}
}

// sessionOf is the core's session sid, for a test that drives its state directly.
func (f *fixture) sessionOf(t *testing.T, sid proto.SessionID) *session {
	t.Helper()
	s, perr := f.core.session(sid)
	if perr != nil {
		t.Fatal(perr)
	}
	return s
}

// TestAPromptQueuedWhileATurnEndsWaitsItsTurn: between a turn's end (running cleared) and its afterTurn, a queued prompt
// joins the queue behind the follow-ups already there instead of starting at once; after a normal end afterTurn then
// starts the first, and after an abnormal one they wait. Either way session.ending is cleared, so a later queued prompt
// starts at once rather than waiting forever.
func TestAPromptQueuedWhileATurnEndsWaitsItsTurn(t *testing.T) {
	f := newFixture(t, goinfertest.Says("one"), goinfertest.Says("two"), goinfertest.Says("three"))
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	s := f.sessionOf(t, sid)

	// A turn has ended normally and its afterTurn has not run: an earlier follow-up is queued, then a new queued prompt.
	s.mu.Lock()
	s.ending = 7
	s.mu.Unlock()
	s.queueFollowup(text("earlier"), true, false)
	if r := f.promptQueued(t, sid, "later"); r.Followup != "f2" || r.Seq != 0 {
		t.Fatalf("a queued prompt while the turn ends: %+v; want it queued behind f1", r)
	}
	f.core.afterTurn(s, proto.StopEndTurn, 7, nil)
	if got := userTexts(f.waitTurnEnd(t)); len(got) != 1 || got[0] != "earlier" {
		t.Fatalf("the first turn after the end: %q; want the earlier follow-up", got)
	}
	if got := userTexts(f.waitTurnEnd(t)); len(got) != 1 || got[0] != "later" {
		t.Fatalf("the next: %q", got)
	}

	// An abnormal end: the follow-up queued before it waits (endTurn, as turn.end goes out), and afterTurn clears ending,
	// so the next queued prompt starts at once.
	s.queueFollowup(text("waits"), false, false)
	s.mu.Lock()
	s.running, s.turn = true, 9
	s.endTurn(false)
	s.mu.Unlock()
	// A prompt queued while that turn is ending (after its turn.end, before its afterTurn) waits too, and says so.
	if r := f.promptQueued(t, sid, "during the ending"); r.Followup == "" || r.Seq != 0 {
		t.Fatalf("a queued prompt during an abnormal ending: %+v; want it queued", r)
	}
	f.core.afterTurn(s, proto.StopCancelled, 9, nil)
	s.mu.Lock()
	ending, queued, next := s.ending, len(s.queue.items), s.queue.next()
	s.mu.Unlock()
	if ending != 0 || queued != 2 || next != "" {
		t.Fatalf("after an abnormal end: ending %d, %d queued, next %q; want 0 and both waiting", ending, queued, next)
	}
	if r := f.promptQueued(t, sid, "now"); r.Seq == 0 || r.Followup != "" {
		t.Fatalf("a queued prompt with no turn running or ending: %+v; want it started", r)
	}
	if got := userTexts(f.waitTurnEnd(t)); len(got) != 1 || got[0] != "now" {
		t.Fatalf("the started prompt's turn: %q", got)
	}
	// That turn ended normally, and the follow-up the abnormal end told to wait still waits for session/followup.
	f.noTurnStarts(t, "a follow-up an abnormal end left waiting started after a later normal end")
	s.mu.Lock()
	waiting := len(s.queue.items) == 2 && s.queue.next() == ""
	s.mu.Unlock()
	if !waiting {
		t.Fatalf("after the later normal end the queue is %+v; want both follow-ups still there, waiting", s.queue.items)
	}
}

// TestAnAbnormalEndMarksOnlyWhatCameBefore: turn A ends cancelled with f1 queued; turn B starts before A's afterTurn
// has run and f2 is queued during B. A's afterTurn, arriving late, does not mark f2: only f1, queued before A's
// turn.end, waits. Reopening the session from its log gives the same flags.
func TestAnAbnormalEndMarksOnlyWhatCameBefore(t *testing.T) {
	m := holdFirst(goinfertest.Says("a"), goinfertest.Says("b"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	s := f.sessionOf(t, sid)
	f.prompt(t, sid, "turn A")
	<-m.started
	f.promptQueued(t, sid, "f1, before A ends")
	if err := f.client.Call(proto.MethodSessionCancel, proto.SessionCancelParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	close(m.release)
	f.waitTurnEnd(t)
	f.noTurnStarts(t, "a follow-up started after a cancel")
	// Turn B is running (as if started in the gap) and queues f2; then A's afterTurn arrives.
	s.mu.Lock()
	s.running, s.ending = true, s.turn
	aTurn := s.turn
	s.turn++
	s.mu.Unlock()
	s.queueFollowup(text("f2, during B"), false, false)
	f.core.afterTurn(s, proto.StopCancelled, aTurn, nil)
	s.mu.Lock()
	live := map[string]bool{}
	for _, it := range s.queue.items {
		live[it.id] = it.waiting
	}
	s.running = false
	s.mu.Unlock()
	if len(live) != 2 || !live["f1"] || live["f2"] {
		t.Fatalf("live: %v; want f1 waiting and f2 not", live)
	}
	evs, err := f.core.opt.Store.Events(sid, 0)
	if err != nil {
		t.Fatal(err)
	}
	q := followupsFrom(evs)
	reopened := map[string]bool{}
	for _, it := range q.items {
		reopened[it.id] = it.waiting
	}
	if !maps.Equal(live, reopened) {
		t.Fatalf("reopened %v; live %v: they must agree", reopened, live)
	}
}

// TestAReopenedSessionKeepsWhatWaits: on reopen, a follow-up queued before a turn.end that is not normal is waiting, as
// the live session had it, and so is one queued waiting (left steering) or before a last turn with no turn.end; one
// queued after that turn.end, or around a normal end, is not.
func TestAReopenedSessionKeepsWhatWaits(t *testing.T) {
	ev := func(seq int64, typ proto.EventType, p any) proto.Event {
		e, err := proto.NewEvent(seq, time.Now(), typ, 0, p)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	q := followupsFrom([]proto.Event{
		ev(1, proto.EvUserMessage, proto.UserMessage{Content: text("turn A")}),
		ev(2, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f1", Content: text("before the cancel")}),
		ev(3, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopCancelled}),
		ev(4, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f2", Content: text("after it: not the cancel's")}),
		ev(5, proto.EvUserMessage, proto.UserMessage{Content: text("a plain prompt")}),
		ev(6, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f3", Content: text("during the next turn")}),
		ev(7, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}),
		ev(8, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f4", Content: text("left steering"), Waiting: true}),
	})
	want := map[string]bool{"f1": true, "f2": false, "f3": false, "f4": true}
	if len(q.items) != len(want) {
		t.Fatalf("%+v", q.items)
	}
	for _, it := range q.items {
		if it.waiting != want[it.id] {
			t.Errorf("%s waiting %v; want %v", it.id, it.waiting, want[it.id])
		}
	}
	// A last turn with no turn.end (the daemon stopped mid-turn) ended abnormally: what was queued waits.
	trailing := followupsFrom([]proto.Event{
		ev(1, proto.EvUserMessage, proto.UserMessage{Content: text("turn A")}),
		ev(2, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f1", Content: text("queued")}),
	})
	if len(trailing.items) != 1 || !trailing.items[0].waiting {
		t.Errorf("after a turn with no turn.end: %+v; want f1 waiting", trailing.items)
	}
	if q.next() != "f2" {
		t.Errorf("next %q; want f2, the first not waiting", q.next())
	}
}

// TestLeftSteeringWaits: steering a turn ended before delivering is queued waiting (followup.queued with waiting), so it
// is never started as a turn of its own; the user sends or drops it.
func TestLeftSteeringWaits(t *testing.T) {
	f := newFixture(t, goinfertest.Says("one"))
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	s := f.sessionOf(t, sid)
	s.mu.Lock()
	s.ending = 3
	s.mu.Unlock()
	f.core.afterTurn(s, proto.StopEndTurn, 3, []string{"also check the docs"})
	var queued *proto.FollowupQueued
	for _, ev := range f.drain(t) {
		if v, err := ev.Decode(); err == nil {
			if p, ok := v.(proto.FollowupQueued); ok {
				queued = &p
			}
			if ev.Type == proto.EvUserMessage {
				t.Fatalf("left steering started a turn: %v", ev)
			}
		}
	}
	if queued == nil || !queued.Waiting {
		t.Fatalf("followup.queued for the left steering: %+v; want waiting", queued)
	}
	s.mu.Lock()
	ending, next := s.ending, s.queue.next()
	s.mu.Unlock()
	if ending != 0 || next != "" {
		t.Fatalf("ending %d, next %q; want 0 and nothing to start", ending, next)
	}
}

// TestAStartThatFailsClearsEnding: when afterTurn's follow-up is refused at the turn's start (the log is held by another
// process), the follow-up goes back waiting, since nothing would retry it, and session.ending is still cleared, so a
// later queued prompt starts at once instead of joining a queue nothing will start; the user then sends the follow-up.
func TestAStartThatFailsClearsEnding(t *testing.T) {
	f := newFixture(t, goinfertest.Says("one"), goinfertest.Says("two"), goinfertest.Says("three"))
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	s := f.sessionOf(t, sid)
	f.prompt(t, sid, "first")
	f.waitTurnEnd(t)

	s.mu.Lock()
	s.ending = 11
	s.mu.Unlock()
	if _, err := s.queueFollowup(text("refused"), false, false); err != nil {
		t.Fatal(err)
	}
	other, err := f.core.opt.Store.OpenLog(sid) // as tack rewind would, between turns
	if err != nil {
		t.Fatal(err)
	}
	f.core.afterTurn(s, proto.StopEndTurn, 11, nil)
	other.Close()
	s.mu.Lock()
	ending, next := s.ending, s.queue.next()
	s.mu.Unlock()
	if ending != 0 || next != "" || len(s.queue.items) != 1 {
		t.Fatalf("after a refused start: ending %d, next %q, %v; want 0 and the follow-up queued, waiting", ending, next, s.queue.items)
	}
	if r := f.promptQueued(t, sid, "now"); r.Seq == 0 || r.Followup != "" {
		t.Fatalf("a queued prompt after the refused start: %+v; want it started", r)
	}
	if got := userTexts(f.waitTurnEnd(t)); len(got) != 1 || got[0] != "now" {
		t.Fatalf("%q", got)
	}
	f.noTurnStarts(t, "a refused follow-up started on its own")
	if err := f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}, nil); err != nil {
		t.Fatal(err)
	}
	if got := userTexts(f.waitTurnEnd(t)); len(got) != 1 || got[0] != "refused" {
		t.Fatalf("the sent follow-up: %q", got)
	}
}

// TestAnEmptySteerIsRefused: a steer with no text, or only spaces, is refused at the protocol.
func TestAnEmptySteerIsRefused(t *testing.T) {
	m := holdFirst(goinfertest.Says("first"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	f.prompt(t, sid, "first task")
	<-m.started
	for _, s := range []string{"", "  \n\t"} {
		err := f.client.Call(proto.MethodSessionSteer, proto.SessionSteerParams{Session: sid, Content: text(s)}, nil)
		if codeOf(err) != proto.CodeInvalidParams {
			t.Errorf("steer %q: %v; want invalid params", s, err)
		}
	}
	close(m.release)
	f.waitTurnEnd(t)
}

// TestAFollowupIsResolvedBeforeItRuns: followup.resolved send is recorded before the follow-up's turn's user.message, so
// a daemon that stops between them never runs it twice on reopen; a send refused because a turn runs records
// followup.queued again, so the log a reopened session reads still shows it waiting.
func TestAFollowupIsResolvedBeforeItRuns(t *testing.T) {
	m := holdFirst(goinfertest.Says("first"), goinfertest.Says("second"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	f.prompt(t, sid, "first task")
	<-m.started
	f.promptQueued(t, sid, "next task")
	err := f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}, nil)
	if codeOf(err) != proto.CodeBusy {
		t.Fatalf("a send while the turn runs: %v; want busy", err)
	}
	close(m.release)
	evs := append(f.waitTurnEnd(t), f.waitTurnEnd(t)...)
	if q := followupsFrom(evs); len(q.items) != 0 || q.made != 1 {
		t.Fatalf("the log's queue after the follow-up ran: %+v; want empty, one id issued", q)
	}
	resolved, started := -1, -1
	for i, ev := range evs {
		v, _ := ev.Decode()
		switch p := v.(type) {
		case proto.FollowupResolved:
			resolved = i
		case proto.UserMessage:
			if p.Content[0].Text == "next task" {
				started = i
			}
		}
	}
	if resolved < 0 || started < 0 || resolved > started {
		t.Fatalf("followup.resolved at %d, the follow-up's user.message at %d; want resolved first: %v", resolved, started, types(evs))
	}
	refusedThenQueued := followupsFrom(evs[:resolved])
	if len(refusedThenQueued.items) != 1 || refusedThenQueued.items[0].id != "f1" {
		t.Fatalf("after the refused send, the log's queue: %+v; want f1 still waiting", refusedThenQueued)
	}
}

// TestARequeuedFollowupKeepsItsPlace: a follow-up whose start was refused is recorded queued again at its place (At),
// so the queue a reopened session reads keeps the live order rather than moving it to the back.
func TestARequeuedFollowupKeepsItsPlace(t *testing.T) {
	ev := func(seq int64, typ proto.EventType, p any) proto.Event {
		e, err := proto.NewEvent(seq, time.Now(), typ, 0, p)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	q := followupsFrom([]proto.Event{
		ev(1, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f1", Content: text("a")}),
		ev(2, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f2", Content: text("b")}),
		ev(3, proto.EvFollowupResolved, proto.FollowupResolved{ID: "f1", Action: proto.FollowupSend}),
		ev(4, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f1", Content: text("a"), At: new(0)}),
	})
	if len(q.items) != 2 || q.items[0].id != "f1" || q.items[1].id != "f2" || q.made != 2 {
		t.Fatalf("%+v; want f1 back in front of f2, two ids issued", q)
	}
}

// TestFollowupMethodsNeedTheClientToken: session/steer and session/followup are refused on a connection that did not
// present the client token, as session/prompt and session/cancel are.
func TestFollowupMethodsNeedTheClientToken(t *testing.T) {
	f := newFixture(t, goinfertest.Says("x"))
	sid := f.session(t)
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close() })
	go f.core.Serve(context.Background(), b)
	cl := NewClient(a)
	if err := cl.Call(proto.MethodInitialize, proto.InitializeParams{Client: proto.ClientInfo{Name: "stranger", Version: "0"}, Protocol: proto.Version}, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method string
		params any
	}{
		{proto.MethodSessionSteer, proto.SessionSteerParams{Session: sid, Content: text("x")}},
		{proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}},
		{proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupDrop}},
		{proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid, Content: text("x"), Queue: true}},
	} {
		if err := cl.Call(c.method, c.params, nil); codeOf(err) != proto.CodeUnauthorized {
			t.Errorf("%s %+v without the token: %v; want unauthorized", c.method, c.params, err)
		}
	}
}

// noTurnStarts reads the session's events until none has come for quiet, and fails, saying why, if any is a user.message:
// a turn that should not have started. Every event is read, so one arriving first cannot hide a later user.message.
func (f *fixture) noTurnStarts(t *testing.T, why string) {
	t.Helper()
	const quiet = 300 * time.Millisecond
	for {
		select {
		case ev := <-f.events:
			if ev.Type == proto.EvUserMessage {
				t.Fatalf("%s: %v", why, ev)
			}
		case <-time.After(quiet):
			return
		}
	}
}

// TestASteerRacingATurnsStartIsSafe: a session/steer sent while a turn is starting either is refused (no turn running
// yet) or lands in that turn's own queue: the queue exists before running is set, under the same lock, so a steer never
// meets a nil queue (a crash on the first turn) or the previous turn's spent one. Many starts, each raced by steers;
// run under -race. A steer that lands, undelivered by a turn that only answers, is queued waiting, so each round waits
// for the session to go idle with nothing left to start.
func TestASteerRacingATurnsStartIsSafe(t *testing.T) {
	replies := make([]goinfertest.Reply, 0, 60)
	for range 60 {
		replies = append(replies, goinfertest.Says("ok"))
	}
	f := newFixture(t, replies...)
	sid := f.session(t)
	s := f.sessionOf(t, sid)
	idle := func(i int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(2 * time.Millisecond) {
			s.mu.Lock()
			done := !s.running && s.ending == 0 && s.queue.next() == "" // left steering waits
			s.mu.Unlock()
			if done {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("round %d: the session did not go idle", i)
			}
		}
	}
	landed := 0
	for i := range 20 {
		var wg sync.WaitGroup
		wg.Go(func() {
			for range 200 {
				if _, perr := f.core.steer(proto.SessionSteerParams{Session: sid, Content: text("steer")}); perr == nil {
					landed++ // read after wg.Wait
					return
				} else if perr.Code != proto.CodeNotRunning {
					t.Errorf("round %d: a steer racing the start: %v", i, perr)
					return
				}
			}
		})
		if _, perr := f.core.prompt(proto.SessionPromptParams{Session: sid, Content: text("go")}); perr != nil {
			t.Fatalf("round %d: %v", i, perr)
		}
		wg.Wait()
		idle(i)
		s.mu.Lock()
		q := s.steers
		s.mu.Unlock()
		if q == nil {
			t.Fatalf("round %d: the session has no steering queue after a turn", i)
		}
	}
	// The race was run: steers landed, and each, undelivered by a turn that only answers, is queued waiting.
	s.mu.Lock()
	queued, next := len(s.queue.items), s.queue.next()
	s.mu.Unlock()
	if landed == 0 || queued != landed || next != "" {
		t.Fatalf("%d steers landed, %d queued, next %q; want some landed, each queued waiting", landed, queued, next)
	}
}

// drain returns the session's events until none has come for a while.
func (f *fixture) drain(t *testing.T) []proto.Event {
	t.Helper()
	var out []proto.Event
	for {
		select {
		case ev := <-f.events:
			out = append(out, ev)
		case <-time.After(300 * time.Millisecond):
			return out
		}
	}
}

// TestARefusedSendNothingWillRetryWaits: a session/followup send refused at the turn's start (the log held by another
// opener) with no turn running or ending goes back waiting, since no afterTurn would start it; nothing starts on its own.
func TestARefusedSendNothingWillRetryWaits(t *testing.T) {
	f := newFixture(t, goinfertest.Says("one"), goinfertest.Says("two"))
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	s := f.sessionOf(t, sid)
	f.prompt(t, sid, "first")
	f.waitTurnEnd(t)
	s.queueFollowup(text("stranded?"), false, false)
	other, err := f.core.opt.Store.OpenLog(sid)
	if err != nil {
		t.Fatal(err)
	}
	err = f.client.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupSend}, nil)
	other.Close()
	if codeOf(err) != proto.CodeBusy {
		t.Fatalf("a send while the log is held: %v; want busy", err)
	}
	s.mu.Lock()
	waiting := len(s.queue.items) == 1 && s.queue.items[0].waiting
	s.mu.Unlock()
	if !waiting {
		t.Fatalf("the refused follow-up: %+v; want it back, waiting", s.queue.items)
	}
	f.noTurnStarts(t, "a refused follow-up started on its own")
}

// TestAQueuedPromptIsRefusedAsAPromptWouldBe: a queued prompt with no text, or while the daemon is halted or draining, is
// refused before it joins the queue, even while a turn runs; and one whose followup.queued cannot be written (the log
// held by another opener) is refused as busy and leaves nothing queued.
func TestAQueuedPromptIsRefusedAsAPromptWouldBe(t *testing.T) {
	m := holdFirst(goinfertest.Says("first"))
	f := newFixtureOn(t, m)
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	s := f.sessionOf(t, sid)
	var once sync.Once
	release := func() { once.Do(func() { close(m.release) }) }
	t.Cleanup(release) // a failing check below must not leave the model's request held
	f.prompt(t, sid, "first task")
	<-m.started
	queue := func(s string) error {
		return f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid, Content: text(s), Queue: true}, nil)
	}
	if err := queue("  \n"); codeOf(err) != proto.CodeInvalidParams {
		t.Errorf("a blank follow-up: %v; want invalid params", err)
	}
	f.core.mu.Lock()
	f.core.draining = true
	f.core.mu.Unlock()
	if err := queue("while draining"); codeOf(err) != proto.CodeShuttingDown {
		t.Errorf("while draining: %v; want shutting down", err)
	}
	f.core.mu.Lock()
	f.core.draining, f.core.halted = false, &proto.DaemonHalted{Trigger: "test"}
	f.core.mu.Unlock()
	if err := queue("while halted"); codeOf(err) != proto.CodeHalted {
		t.Errorf("while halted: %v; want halted", err)
	}
	f.core.mu.Lock()
	f.core.halted = nil
	f.core.mu.Unlock()
	s.mu.Lock()
	queued := len(s.queue.items)
	s.mu.Unlock()
	if queued != 0 {
		t.Fatalf("%d refused follow-ups were queued", queued)
	}
	release()
	f.waitTurnEnd(t)

	// The log held by another opener while a turn ends: the follow-up cannot be recorded, so it is refused, not queued.
	other, err := f.core.opt.Store.OpenLog(sid)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.ending = 99
	s.mu.Unlock()
	err = queue("unrecorded")
	other.Close()
	s.mu.Lock()
	s.ending = 0
	queued = len(s.queue.items)
	s.mu.Unlock()
	if codeOf(err) != proto.CodeBusy || queued != 0 {
		t.Fatalf("a follow-up the log cannot take: %v, %d queued; want busy and none", err, queued)
	}
}

// TestAFollowupWhoseQueuingFailsNeverRuns: a send, and a drop, that ask for a follow-up while its followup.queued append
// is in flight wait for that append; when it fails, the follow-up is gone, so the caller's error and what ran agree:
// the sender finds nothing to act on, nothing runs, nothing is left queued, and the log holds no followup.resolved for
// a follow-up it never says was queued.
//
// The failure is staged inside the append through the session's own beforeAside, which fails only that append and
// leaves the log healthy, so a follow-up wrongly sent or dropped would show in it.
func TestAFollowupWhoseQueuingFailsNeverRuns(t *testing.T) {
	for _, action := range []string{proto.FollowupSend, proto.FollowupDrop} {
		f := newFixture(t, goinfertest.Says("must not run"))
		sid := f.session(t)
		f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
		s := f.sessionOf(t, sid)
		got := make(chan *proto.Error, 1)
		started := make(chan struct{})
		s.beforeAside = func(typ proto.EventType) error { // inside queueFollowup's append, the follow-up queued, wmu held
			if typ != proto.EvFollowupQueued {
				return nil
			}
			s.beforeAside = nil
			go func() {
				close(started)
				if action == proto.FollowupSend {
					_, perr := f.core.sendFollowup(s, "f1", false)
					got <- perr
					return
				}
				_, perr := f.core.followup(proto.SessionFollowupParams{Session: sid, ID: "f1", Action: proto.FollowupDrop})
				got <- perr
			}()
			<-started
			waitBlockedOnLock(t, "core.(*Core).sendFollowup", "core.(*Core).followup") // the sender is at the queue or waiting
			return errors.New("disk full")                                             // this append alone fails
		}
		if _, err := s.queueFollowup(text("never queued"), false, false); err == nil {
			t.Fatalf("%s: the append did not fail", action)
		}
		perr := <-got
		if perr == nil || perr.Code != proto.CodeNoFollowup {
			t.Errorf("%s: the sender got %v; want no follow-up to act on", action, perr)
		}
		s.mu.Lock()
		left := len(s.queue.items)
		s.mu.Unlock()
		if left != 0 {
			t.Errorf("%s: %d follow-ups left queued", action, left)
		}
		evs, err := f.core.opt.Store.Events(sid, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			switch ev.Type {
			case proto.EvFollowupResolved, proto.EvFollowupQueued:
				t.Errorf("%s: the log holds %s for a follow-up never queued", action, ev.Type)
			case proto.EvUserMessage:
				t.Errorf("%s: a turn started", action)
			}
		}
		f.noTurnStarts(t, action+": the follow-up ran")
	}
}

// TestAFollowupWhoseResolutionCannotBeRecordedStaysQueued: a send, and a drop, whose followup.resolved append fails are
// refused and leave the follow-up queued, as the log still says. A send that went on would be run again by a reopened
// session; a drop that went on would come back with it.
func TestAFollowupWhoseResolutionCannotBeRecordedStaysQueued(t *testing.T) {
	for _, action := range []string{proto.FollowupSend, proto.FollowupDrop} {
		f := newFixture(t, goinfertest.Says("must not run"))
		sid := f.session(t)
		f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
		s := f.sessionOf(t, sid)
		s.mu.Lock()
		s.ending = 99 // a turn is ending, so the follow-up is queued, not started
		s.mu.Unlock()
		if _, err := s.queueFollowup(text("keep me"), false, true); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.ending = 0
		s.mu.Unlock()
		s.beforeAside = func(typ proto.EventType) error {
			if typ == proto.EvFollowupResolved {
				return errors.New("disk full")
			}
			return nil
		}
		_, perr := f.core.followup(proto.SessionFollowupParams{Session: sid, ID: "f1", Action: action})
		if perr == nil {
			t.Errorf("%s: not refused", action)
		}
		s.mu.Lock()
		left := len(s.queue.items)
		s.mu.Unlock()
		if left != 1 {
			t.Errorf("%s: %d follow-ups queued; want 1", action, left)
		}
		f.noTurnStarts(t, action+": the follow-up ran")
	}
}

// TestARefusedSendThatCannotBeRequeuedSaysSo: a send whose turn is refused after followup.resolved was recorded, and
// whose followup.queued then fails, keeps the follow-up and tells the subscribers, with its text, that the log lost it.
func TestARefusedSendThatCannotBeRequeuedSaysSo(t *testing.T) {
	f := newFixture(t, goinfertest.Says("must not run"))
	sid := f.session(t)
	f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	waitSubscribers(t, f, sid, 1) // the error is live-only: one emitted before the subscriber is registered never reaches it
	s := f.sessionOf(t, sid)
	s.mu.Lock()
	s.ending = 99
	s.mu.Unlock()
	if _, err := s.queueFollowup(text("lost words"), false, true); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.ending, s.running = 0, true // the prompt that sends it is refused: busy
	s.mu.Unlock()
	s.beforeAside = func(typ proto.EventType) error {
		if typ == proto.EvFollowupQueued {
			return errors.New("disk full")
		}
		return nil
	}
	_, perr := f.core.sendFollowup(s, "f1", false)
	s.mu.Lock()
	s.running = false
	left := len(s.queue.items)
	s.mu.Unlock()
	if perr == nil || left != 1 {
		t.Fatalf("a refused send: %v, %d queued; want refused and 1", perr, left)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-f.events:
			if ev.Type != proto.EvError {
				continue
			}
			if !strings.Contains(string(ev.Payload), "lost words") {
				t.Fatalf("the error leaves out the text: %s", ev.Payload)
			}
			return
		case <-deadline:
			t.Fatal("no error event")
		}
	}
}

// waitBlockedOnLock waits until a goroutine whose stack holds one of fns is parked on a sync.Mutex, which is where a
// sender ends up whether it waits for the queuing or has taken the follow-up and waits to record it. It fails the test
// after a few seconds, so a sender that never gets there cannot let the test pass.
func waitBlockedOnLock(t *testing.T, fns ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	buf := make([]byte, 1<<20)
	for time.Now().Before(deadline) {
		n := runtime.Stack(buf, true)
		for g := range strings.SplitSeq(string(buf[:n]), "\n\n") {
			if strings.Contains(g, "sync.(*Mutex).Lock") && slices.ContainsFunc(fns, func(fn string) bool { return strings.Contains(g, fn) }) {
				return
			}
		}
		runtime.Gosched()
	}
	t.Fatalf("no goroutine in %v reached a lock", fns)
}
