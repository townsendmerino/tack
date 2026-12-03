package tui

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/proto"
)

var pickNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func earlier(id, title string, ago time.Duration, status string) proto.SessionInfo {
	t := pickNow.Add(-ago)
	return proto.SessionInfo{ID: proto.SessionID(id), Title: title, LastTurnAt: &t, Mode: proto.ModeAsk, Status: status}
}

// picking is an App on a picker of two sessions, the backend its Open gives, and the ids Open was asked for.
func picking(err error) (*App, *fakeBackend, *[]proto.SessionID) {
	fb, asked := &fakeBackend{}, &[]proto.SessionID{}
	a := &App{Now: func() time.Time { return pickNow }, Picker: &Picker{Workspace: "~/repo",
		Sessions: []proto.SessionInfo{earlier("s_1", "Fix the bug", 2*time.Hour, proto.StatusIdle), earlier("s_2", "Why?", 30*time.Hour, proto.StatusInterrupted)},
		Open: func(id proto.SessionID) (Backend, error) {
			*asked = append(*asked, id)
			if err != nil {
				return nil, err
			}
			return fb, nil
		}}}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	return a, fb, asked
}

func pressKey(a *App, t tea.KeyType) tea.Cmd { _, cmd := a.Update(tea.KeyMsg{Type: t}); return cmd }

// runAll runs cmd and every command its messages lead to, batches included.
func runAll(a *App, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	m := cmd()
	if b, ok := m.(tea.BatchMsg); ok {
		for _, c := range b {
			runAll(a, c)
		}
		return
	}
	_, next := a.Update(m)
	runAll(a, next)
}

// TestPickerSessions: the rows are the prompted sessions, the last used first, without subagents.
func TestPickerSessions(t *testing.T) {
	child := earlier("s_child", "look", 0, proto.StatusIdle)
	child.Parent = "s_1"
	all := []proto.SessionInfo{earlier("s_1", "a", time.Hour, ""), child, {ID: "s_empty"}, earlier("s_2", "b", time.Minute, "")}
	var ids []proto.SessionID
	for _, s := range PickerSessions(all) {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []proto.SessionID{"s_2", "s_1"}) {
		t.Errorf("rows %v", ids)
	}
	if len(all) != 4 || all[1].ID != "s_child" {
		t.Error("the caller's list was changed")
	}
}

// TestPickerFrame: the new session is selected first, each row shows its title, age, mode and state, a session with a
// question open says so, and a narrow or short screen keeps the selected row in view within its size.
func TestPickerFrame(t *testing.T) {
	a, _, _ := picking(nil)
	a.Picker.Sessions[1].Pending = 1
	f := a.Frame()
	for _, want := range []string{"tack · ~/repo", "▸ New session", "  Fix the bug", "2h ago       ask    idle", "yesterday    ask    waiting for you", "just type to start"} {
		if !strings.Contains(f, want) {
			t.Errorf("no %q in\n%s", want, f)
		}
	}
	for range 30 {
		a.Picker.Sessions = append(a.Picker.Sessions, earlier("s_x", "old", time.Hour, ""))
	}
	a.Picker.Sessions[19].Title = "this one"
	for range 20 {
		pressKey(a, tea.KeyDown)
	}
	for _, size := range [][2]int{{80, 12}, {30, 8}, {10, 3}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(a.Frame(), "\n")
		if len(lines) > size[1] || !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "▸ this") }) {
			t.Errorf("%v: %d lines\n%s", size, len(lines), a.Frame())
		}
		for _, l := range lines {
			if cells(l) > size[0] {
				t.Errorf("%v: %q is too wide", size, l)
			}
		}
	}
}

// TestPickerOpensTheSelectedRow: Enter opens a new session from the first row and the chosen one from another, and the
// screen is then the session's.
func TestPickerOpensTheSelectedRow(t *testing.T) {
	for downs, want := range map[int]proto.SessionID{0: "", 1: "s_1", 2: "s_2", 3: ""} {
		a, _, asked := picking(nil)
		for range downs {
			pressKey(a, tea.KeyDown)
		}
		run(a, pressKey(a, tea.KeyEnter))
		if !slices.Equal(*asked, []proto.SessionID{want}) || a.Picker != nil || a.Backend == nil {
			t.Errorf("%d down: opened %q, picker %v, backend %v", downs, *asked, a.Picker, a.Backend)
		}
	}
}

// TestPickerTypingStartsANewSession: typing opens a new session whatever row is selected, once, and everything typed until
// it is open reaches its composer, an Enter included. An Esc pressed meanwhile cancels nothing.
func TestPickerTypingStartsANewSession(t *testing.T) {
	a, fb, asked := picking(nil)
	pressKey(a, tea.KeyDown)
	_, open := a.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	typed(a, "ix it")
	pressKey(a, tea.KeyEsc)
	if f := a.Frame(); !strings.Contains(f, "opening…") {
		t.Errorf("while it opens:\n%s", f)
	}
	runAll(a, open)
	if !slices.Equal(*asked, []proto.SessionID{""}) || string(a.input) != "fix it" || fb.cancels != 0 {
		t.Fatalf("opened %q, composer %q, %d cancels", *asked, string(a.input), fb.cancels)
	}
	run(a, pressKey(a, tea.KeyEnter))
	if !slices.Equal(fb.sent, []string{"fix it"}) {
		t.Errorf("sent %q", fb.sent)
	}
}

// TestPickerKeepsARefusedOpen: a session that cannot be opened leaves the picker on screen with the reason, and what was
// typed meanwhile does not go to the next session opened.
func TestPickerKeepsARefusedOpen(t *testing.T) {
	a, fb, _ := picking(errors.New("open in another tack process"))
	pressKey(a, tea.KeyDown)
	cmd := pressKey(a, tea.KeyEnter)
	typed(a, "hello")
	run(a, cmd)
	if f := a.Frame(); a.Picker == nil || !strings.Contains(f, "! open in another tack process") || !strings.Contains(f, "▸ Fix the bug") {
		t.Fatalf("after the refusal:\n%s", f)
	}
	a.Picker.Open = func(proto.SessionID) (Backend, error) { return fb, nil }
	run(a, pressKey(a, tea.KeyEnter))
	if a.Picker != nil || len(a.input) != 0 {
		t.Errorf("picker %v, composer %q", a.Picker, string(a.input))
	}
}

// TestPickerQuestionWaitsFromTheOpening: a question in the replay takes its keys only a second after the session is on
// screen, however long it took to open, so a key typed meanwhile answers nothing.
func TestPickerQuestionWaitsFromTheOpening(t *testing.T) {
	a, fb, _ := picking(nil)
	now := pickNow
	a.Now = func() time.Time { return now }
	pressKey(a, tea.KeyDown)
	open := pressKey(a, tea.KeyEnter)
	a.Update(EventMsg(ev(t, 1, proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "bash", Input: json.RawMessage(`{"command":"ls"}`)})))
	a.Update(EventMsg(ev(t, 2, proto.EvPermissionRequested, proto.PermissionRequested{ID: "c1", Tool: "bash", Mode: proto.ModeAsk})))
	now = now.Add(5 * time.Second)
	typed(a, "a")
	runAll(a, open)
	if _, open := a.Screen.Pending(); !open || len(fb.answers) != 0 {
		t.Fatalf("question open %v, answers %v; want it open and unanswered", open, fb.answers)
	}
	now = now.Add(questionWait)
	press(a, rune1('a'))
	if len(fb.answers) != 1 {
		t.Errorf("after the wait: answers %v", fb.answers)
	}
}

func TestAgo(t *testing.T) {
	for d, want := range map[time.Duration]string{-time.Minute: "just now", 59 * time.Second: "just now", 5 * time.Minute: "5m ago", 23 * time.Hour: "23h ago",
		47 * time.Hour: "yesterday", 72 * time.Hour: "3 days ago", 30 * 24 * time.Hour: "2026-11-03"} {
		if got := ago(pickNow, pickNow.Add(-d)); got != want {
			t.Errorf("%v: %q; want %q", d, got, want)
		}
	}
}
