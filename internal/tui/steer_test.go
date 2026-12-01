package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/proto"
)

// TestCtrlSSteersAndSlashCommandsReachTheQueue: Ctrl-S sends the composer's text to the running turn and empties it (an
// empty composer sends nothing); /steer does the same; a steer with no turn running says Enter sends it as a prompt;
// /send and /drop name a follow-up, and with no name they only say how.
func TestCtrlSSteersAndSlashCommandsReachTheQueue(t *testing.T) {
	fb := &fakeBackend{}
	a := &App{Backend: fb}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	if _, cmd := a.Update(tea.KeyMsg{Type: tea.KeyCtrlS}); cmd != nil {
		t.Fatal("an empty composer steered")
	}
	typed(a, "only the tests")
	_, cmd := a.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	run(a, cmd)
	if len(fb.steered) != 1 || fb.steered[0] != "only the tests" || len(a.input) != 0 {
		t.Fatalf("steered %q, composer %q", fb.steered, string(a.input))
	}
	typed(a, "/steer and the docs")
	_, cmd = a.Update(tea.KeyMsg{Type: tea.KeyEnter})
	run(a, cmd)
	if len(fb.steered) != 2 || fb.steered[1] != "and the docs" || len(fb.sent) != 0 {
		t.Fatalf("/steer: steered %q, sent %q", fb.steered, fb.sent)
	}
	fb.steerErr = &proto.Error{Code: proto.CodeNotRunning, Message: "no turn"}
	typed(a, "late")
	_, cmd = a.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	run(a, cmd)
	if f := a.Frame(); !strings.Contains(f, "no turn is running to steer") {
		t.Fatalf("a refused steer is not explained:\n%s", f)
	}
	if string(a.input) != "late" {
		t.Fatalf("a refused steer lost the composer's text: %q", string(a.input))
	}
	a.input = nil
	typed(a, "/steer later")
	_, cmd = a.Update(tea.KeyMsg{Type: tea.KeyEnter})
	run(a, cmd)
	if string(a.input) != "later" {
		t.Fatalf("a refused /steer did not give its text back: %q", string(a.input))
	}
	a.input, fb.steerErr = nil, nil
	for _, c := range []string{"/send f1", "/drop f2", "/send"} {
		typed(a, c)
		_, cmd = a.Update(tea.KeyMsg{Type: tea.KeyEnter})
		run(a, cmd)
	}
	if strings.Join(fb.followups, ",") != "send f1,drop f2" {
		t.Fatalf("follow-ups %q", fb.followups)
	}
	if f := a.Frame(); !strings.Contains(f, "name the follow-up") {
		t.Fatalf("/send with no name:\n%s", f)
	}
}

// TestTheViewSaysWhatWaits: a follow-up queued waiting says it starts only when sent; one queued plainly says it waits
// if the turn ends otherwise than normally; and a cancelled turn names every follow-up it leaves waiting, but not one
// already sent or dropped. A normal end names none.
func TestTheViewSaysWhatWaits(t *testing.T) {
	var v View
	text := func(s string) []proto.ContentBlock { return []proto.ContentBlock{proto.Text(s)} }
	v.Apply(ev(t, 1, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f1", Content: text("then run them")}))
	v.Apply(ev(t, 2, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f2", Content: text("and the docs"), Waiting: true}))
	v.Apply(ev(t, 3, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f3", Content: text("dropped one")}))
	v.Apply(ev(t, 4, proto.EvFollowupResolved, proto.FollowupResolved{ID: "f3", Action: proto.FollowupDrop}))
	f := v.Render(200, 40)
	if !strings.Contains(f, "waiting f2: and the docs (it starts only when you send it: /send f2") ||
		!strings.Contains(f, "queued f1: then run them (starts after this turn if it ends normally; otherwise it waits for /send f1)") {
		t.Fatalf("the queued notes:\n%s", f)
	}
	v.Apply(ev(t, 5, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopCancelled}))
	if f := v.Render(200, 40); !strings.Contains(f, "⧗ waiting: f1, f2 (they start only when you send them") {
		t.Fatalf("after a cancel:\n%s", f)
	}
	var n View
	n.Apply(ev(t, 1, proto.EvFollowupQueued, proto.FollowupQueued{ID: "f1", Content: text("next")}))
	n.Apply(ev(t, 2, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}))
	if f := n.Render(200, 40); strings.Contains(f, "⧗ waiting:") {
		t.Fatalf("a normal end named follow-ups waiting:\n%s", f)
	}
}
