package tui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/proto"
)

// asked is an App whose bash call c1 has an open question, the permission.requested event at seq 7, up long enough to
// take its keys.
func asked(t *testing.T) (*App, *fakeBackend) {
	t.Helper()
	fb := &fakeBackend{}
	a := &App{Backend: fb}
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 14})
	a.Update(EventMsg(ev(t, 6, proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "bash", Input: json.RawMessage(`{"command":"rm x"}`)})))
	a.Update(EventMsg(ev(t, 7, proto.EvPermissionRequested, proto.PermissionRequested{ID: "c1", Tool: "bash", Mode: proto.ModeAsk,
		Command: "rm x", Reasons: []string{"rm deletes files"}})))
	waited(a)
	return a, fb
}

// waited puts a's clock past the wait of a question that opened just now.
func waited(a *App) { a.Now = func() time.Time { return time.Now().Add(time.Second) } }

// TestAQuestionIgnoresItsKeysForASecond: a key pressed as a question opens was meant for the composer, so for its first
// second the question ignores a, s, d and e, types none of them, and says they do not work yet; then they answer. A second
// question waits its own second. Esc ends the turn at any time.
func TestAQuestionIgnoresItsKeysForASecond(t *testing.T) {
	t0 := time.Unix(1000, 0)
	now := t0
	fb := &fakeBackend{}
	a := &App{Backend: fb, Now: func() time.Time { return now }}
	a.Update(tea.WindowSizeMsg{Width: 70, Height: 16})
	ask := func(id string, seq int64) tea.Cmd {
		a.Update(EventMsg(ev(t, seq-1, proto.EvToolCall, proto.ToolCall{ID: id, Name: "bash", Input: json.RawMessage(`{"command":"rm x"}`)})))
		_, cmd := a.Update(EventMsg(ev(t, seq, proto.EvPermissionRequested, proto.PermissionRequested{ID: id, Tool: "bash", Mode: proto.ModeAsk,
			Command: "rm x", Reasons: []string{"rm deletes files"}, Rules: []string{"/bin/rm"}})))
		return cmd
	}
	early := func(when string) {
		t.Helper()
		for _, r := range "asdeASDE" {
			press(a, rune1(r))
		}
		if len(fb.answers) != 0 || a.rule != nil || len(a.input) != 0 {
			t.Fatalf("%s: answers %+v, editor open %v, composer %q; want the keys ignored", when, fb.answers, a.rule != nil, string(a.input))
		}
		if f := a.Frame(); strings.Contains(f, "[a]llow") || !strings.Contains(f, "in a moment") {
			t.Fatalf("%s: the screen offers the keys:\n%s", when, f)
		}
	}
	if ask("c1", 7) == nil {
		t.Fatal("nothing will redraw the question when its keys start to work")
	}
	early("as it opens")
	now = t0.Add(time.Second - time.Millisecond)
	early("just under a second on")
	now = t0.Add(time.Second)
	if f := a.Frame(); !strings.Contains(f, "[a]llow") || strings.Contains(f, "in a moment") {
		t.Fatalf("after a second the keys are not offered:\n%s", f)
	}
	press(a, rune1('a'))
	if len(fb.answers) != 1 || fb.answers[0].seq != 7 {
		t.Fatalf("after a second: answers %+v; want the one", fb.answers)
	}
	a.Update(EventMsg(ev(t, 8, proto.EvPermissionResolved, proto.PermissionResolved{ID: "c1", Decision: proto.DecisionAllow, By: proto.DecidedByUser, Scope: "once"})))
	fb.answers = nil
	ask("c2", 10)
	early("a second question, as it opens")
	press(a, tea.KeyMsg{Type: tea.KeyEsc})
	if fb.cancels != 1 {
		t.Fatalf("Esc in the first second: %d cancels; want 1", fb.cancels)
	}
}

// press sends a key, and runs the command it returns, as the program would.
func press(a *App, k tea.KeyMsg) {
	_, cmd := a.Update(k)
	run(a, cmd)
}

func rune1(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

// TestTheKeysAnswerTheOpenQuestion: a, s and d answer the question the screen shows, naming its event's seq and the call's id,
// allow once, allow for the session, and deny; capitals do the same; the answer goes through the backend and not the composer.
func TestTheKeysAnswerTheOpenQuestion(t *testing.T) {
	for _, c := range []struct {
		key             rune
		decision, scope string
	}{
		{'a', proto.DecisionAllow, "once"}, {'s', proto.DecisionAllow, "session"}, {'d', proto.DecisionDeny, "once"},
		{'A', proto.DecisionAllow, "once"}, {'S', proto.DecisionAllow, "session"}, {'D', proto.DecisionDeny, "once"},
	} {
		a, fb := asked(t)
		press(a, rune1(c.key))
		want := answer{id: "c1", seq: 7, decision: c.decision, scope: c.scope}
		if len(fb.answers) != 1 || fb.answers[0] != want {
			t.Errorf("key %q: answers %+v, want %+v", c.key, fb.answers, want)
		}
		if len(a.input) != 0 || len(fb.sent) != 0 {
			t.Errorf("key %q reached the composer: %q, sent %q", c.key, string(a.input), fb.sent)
		}
	}
}

// TestKeysTypeWhenNothingIsAsked: with no open question, and after one is resolved, a, s and d are ordinary letters and answer
// nothing; while one is open, other letters are not typed into the composer.
func TestKeysTypeWhenNothingIsAsked(t *testing.T) {
	fb := &fakeBackend{}
	a := &App{Backend: fb}
	typed(a, "sad")
	if string(a.input) != "sad" || len(fb.answers) != 0 {
		t.Fatalf("composer %q, answers %+v", string(a.input), fb.answers)
	}
	a, fb = asked(t)
	typed(a, "xyz")
	if len(a.input) != 0 {
		t.Errorf("typed into the composer while a question is open: %q", string(a.input))
	}
	a.Update(EventMsg(ev(t, 8, proto.EvPermissionResolved, proto.PermissionResolved{ID: "c1", Decision: proto.DecisionAllow, By: proto.DecidedByUser, Scope: "once"})))
	typed(a, "ok")
	press(a, rune1('d'))
	if string(a.input) != "okd" || len(fb.answers) != 0 {
		t.Errorf("after the answer: composer %q, answers %+v", string(a.input), fb.answers)
	}
}

// TestAQuestionAnsweredElsewhereIsNotAskedAgain: a replayed question that already has its permission.resolved is not open, so
// a re-attached screen offers no keys for it; and a question the turn ending closes stops offering them too.
func TestAQuestionAnsweredElsewhereIsNotAskedAgain(t *testing.T) {
	a, fb := asked(t)
	a.Update(EventMsg(ev(t, 8, proto.EvPermissionResolved, proto.PermissionResolved{ID: "c1", Decision: proto.DecisionDeny, By: proto.DecidedByUser, Scope: "once"})))
	press(a, rune1('a'))
	if len(fb.answers) != 0 {
		t.Errorf("answered a resolved question: %+v", fb.answers)
	}
	a, fb = asked(t)
	a.Update(EventMsg(ev(t, 8, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopCancelled})))
	press(a, rune1('a'))
	if len(fb.answers) != 0 {
		t.Errorf("answered a question the turn's end closed: %+v", fb.answers)
	}
}

// TestARefusedAnswerShowsAsANote: a late answer (not_pending), an older daemon (method not found) and any other error say so in
// the transcript, and the question stays open until the daemon says it is resolved.
func TestARefusedAnswerShowsAsANote(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&proto.Error{Code: proto.CodeNotPending, Message: "x"}, "already answered"},
		{&proto.Error{Code: proto.CodeMethodNotFound, Message: "x"}, "older than this screen"},
		{errors.New("pipe closed"), "pipe closed"},
	} {
		a, fb := asked(t)
		fb.respondErr = c.err
		press(a, rune1('a'))
		if f := a.Frame(); !strings.Contains(f, c.want) || !strings.Contains(f, "[a]llow") {
			t.Errorf("error %v: want %q and the keys still offered:\n%s", c.err, c.want, f)
		}
	}
}
