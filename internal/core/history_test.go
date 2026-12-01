package core

import (
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestHistoryReadsOnlyItsOwnSession: with Options.History, a session's history tool searches that session's own log.
// Session A says a word; session B, asked the same word through history, finds nothing of it, and session A finds it.
func TestHistoryReadsOnlyItsOwnSession(t *testing.T) {
	f := newFixture(t,
		goinfertest.Says("noted"),
		goinfertest.Calls("", "h1", "history", `{"words":"quokka"}`), goinfertest.Says("B is done"),
		goinfertest.Calls("", "h2", "history", `{"words":"quokka"}`), goinfertest.Says("A is done"))
	f.core.opt.History = true
	a, b := f.session(t), f.session(t)
	for _, sid := range []proto.SessionID{a, b} {
		f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	}
	f.prompt(t, a, "The deploy key is under quokka.")
	f.waitTurnEnd(t)
	f.prompt(t, b, "What did I say about the deploy key?") // the word is only in session A
	resultOf := func(evs []proto.Event, id string) string {
		for _, ev := range evs {
			if v, _ := ev.Decode(); ev.Type == proto.EvToolFinished && v.(proto.ToolFinished).ID == id {
				return v.(proto.ToolFinished).Result
			}
		}
		t.Fatalf("no result for %s: %v", id, types(evs))
		return ""
	}
	if r := resultOf(f.waitTurnEnd(t), "h1"); !strings.HasPrefix(r, "nothing in this session's log matches") {
		t.Fatalf("session B read another session's log: %q", r)
	}
	f.prompt(t, a, "What did I say about quokka?")
	if r := resultOf(f.waitTurnEnd(t), "h2"); !strings.Contains(r, "The deploy key is under quokka.") {
		t.Fatalf("session A did not find its own message: %q", r)
	}
}
