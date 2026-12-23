package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/commands"
	"github.com/townsendmerino/tack/internal/proto"
)

// notes is the transcript a command wrote, one line a note.
func notes(a *App, cmd string) string {
	a.Update(tea.WindowSizeMsg{Width: 200, Height: 80})
	typed(a, cmd)
	press(a, tea.KeyMsg{Type: tea.KeyEnter})
	return a.Frame()
}

// TestHelpAndKeysListTheTable: /help lists every `/` command of the table and nothing else, /keys every key; and each `/`
// command has something to run, with nothing to run that the table lacks.
func TestHelpAndKeysListTheTable(t *testing.T) {
	help, keys := notes(&App{Backend: &fakeBackend{}}, "/help"), notes(&App{Backend: &fakeBackend{}}, "/keys")
	runs, slash, keyed := slashRuns(), 0, 0
	for _, c := range commands.All() {
		if c.Slash {
			slash++
			if !strings.Contains(help, "/"+c.Name+" — "+c.Help) {
				t.Errorf("/help lacks /%s", c.Name)
			}
			if runs[c.Name] == nil {
				t.Errorf("/%s runs nothing", c.Name)
			}
		}
		if len(c.Keys) > 0 {
			keyed++
			if !strings.Contains(keys, strings.Join(c.Keys, ", ")+" — "+c.Help) {
				t.Errorf("/keys lacks %s", c.Name)
			}
		}
	}
	if len(runs) != slash {
		t.Errorf("%d commands run, the table has %d", len(runs), slash)
	}
	if h, k := strings.Count(help, " — "), strings.Count(keys, " — "); h != slash || k != keyed {
		t.Errorf("/help shows %d commands and /keys %d, the table has %d and %d:\n%s\n%s", h, k, slash, keyed, help, keys)
	}
}

// TestEveryKeyInTheTableDoesWhatItSays: each key of the table, pressed on the screen it is for, has its command's effect. A
// new key needs a row here.
func TestEveryKeyInTheTableDoesWhatItSays(t *testing.T) {
	press1 := func(k tea.KeyMsg) func(*App) { return func(a *App) { press(a, k) } }
	keys := map[string]func(*App){
		"Enter": press1(tea.KeyMsg{Type: tea.KeyEnter}), "Alt+Enter": press1(tea.KeyMsg{Type: tea.KeyEnter, Alt: true}),
		"Ctrl+J": press1(tea.KeyMsg{Type: tea.KeyCtrlJ}), "Ctrl+S": press1(tea.KeyMsg{Type: tea.KeyCtrlS}),
		"Ctrl+C": press1(tea.KeyMsg{Type: tea.KeyCtrlC}), "Ctrl+D": press1(tea.KeyMsg{Type: tea.KeyCtrlD}),
		"Esc": press1(tea.KeyMsg{Type: tea.KeyEsc}), "Shift+Tab": press1(tea.KeyMsg{Type: tea.KeyShiftTab}),
		"Tab": press1(tea.KeyMsg{Type: tea.KeyTab}), "Space": press1(tea.KeyMsg{Type: tea.KeySpace}),
		"Up": press1(tea.KeyMsg{Type: tea.KeyUp}), "Down": press1(tea.KeyMsg{Type: tea.KeyDown}),
		"Left": press1(tea.KeyMsg{Type: tea.KeyLeft}), "Right": press1(tea.KeyMsg{Type: tea.KeyRight}),
		"PgUp": press1(tea.KeyMsg{Type: tea.KeyPgUp}), "PgDn": press1(tea.KeyMsg{Type: tea.KeyPgDown}),
		"/": func(a *App) { typeAndSettle(a, "/") }, "@": func(a *App) { typeAndSettle(a, "@") },
		"a": press1(rune1('a')), "s": press1(rune1('s')), "d": press1(rune1('d')), "e": press1(rune1('e')),
		"j": press1(rune1('j')), "k": press1(rune1('k')), "o": press1(rune1('o')), "x": press1(rune1('x')),
		"g": press1(rune1('g')), "G": press1(rune1('G')), "i": press1(rune1('i')),
	}
	answered := func(decision, scope string) func(*App, *fakeBackend) bool {
		return func(_ *App, fb *fakeBackend) bool {
			return len(fb.answers) == 1 && fb.answers[0].decision == decision && fb.answers[0].scope == scope
		}
	}
	effects := map[string]func(a *App, fb *fakeBackend) bool{
		"send-prompt":      func(_ *App, fb *fakeBackend) bool { return len(fb.sent) == 1 && fb.sent[0] == "hi" },
		"new-line":         func(a *App, _ *fakeBackend) bool { return string(a.input) == "hi\n" },
		"commands":         func(a *App, _ *fakeBackend) bool { return len(a.complete.items) == len(slashCommands()) },
		"paths":            func(a *App, _ *fakeBackend) bool { return len(a.complete.items) == 1 },
		"mode":             func(_ *App, fb *fakeBackend) bool { return len(fb.modes) == 1 },
		"prompt-history":   func(a *App, _ *fakeBackend) bool { return string(a.input) == "first" || string(a.input) == "" },
		"focus-transcript": func(a *App, _ *fakeBackend) bool { return a.Screen.Focus },
		"scroll-up":        func(a *App, _ *fakeBackend) bool { return a.Screen.Scroll > 10 },
		"scroll-down":      func(a *App, _ *fakeBackend) bool { return a.Screen.Scroll < 10 },
		"cancel":           func(_ *App, fb *fakeBackend) bool { return fb.cancels == 1 },
		"steer":            func(_ *App, fb *fakeBackend) bool { return len(fb.steered) == 1 },
		"quit":             func(a *App, _ *fakeBackend) bool { return a.quit },
		"allow":            answered(proto.DecisionAllow, "once"),
		"allow-session":    answered(proto.DecisionAllow, "session"),
		"deny":             answered(proto.DecisionDeny, "once"),
		"edit-rule":        func(a *App, _ *fakeBackend) bool { return a.rule != nil },
		"step-up":          func(a *App, _ *fakeBackend) bool { return a.Screen.Selected == 0 },
		"step-down":        func(a *App, _ *fakeBackend) bool { return a.Screen.Selected == 2 },
		"toggle-fold":      func(a *App, _ *fakeBackend) bool { return a.Screen.entries[1].folded || !a.Screen.entries[1].folded },
		"open-step":        func(a *App, _ *fakeBackend) bool { return a.Screen.entries[1].expanded },
		"toggle-all":       func(a *App, _ *fakeBackend) bool { return a.Screen.entries[1].folded },
		"jump-step":        func(a *App, _ *fakeBackend) bool { return a.Screen.Selected == 0 || a.Screen.Selected == 2 },
		"focus-composer":   func(a *App, _ *fakeBackend) bool { return !a.Screen.Focus },
	}
	for _, c := range commands.All() {
		for _, k := range c.Keys {
			if keys[k] == nil || effects[c.Name] == nil {
				t.Errorf("%s (%s) has no row in this test", c.Name, k)
				continue
			}
			var a *App
			var fb *fakeBackend
			switch {
			case c.Scope == commands.Question:
				a, fb = askedWithRules(t, "/usr/bin/go vet")
			case c.Scope == commands.Transcript:
				a, fb = completing(t)
				a.Screen.entries = []entry{
					{kind: "user", head: "> hi"},
					{kind: "tool", head: "▸ read a.go", result: "line1", rawResult: "line1\nline2"},
					{kind: "text", head: "done"},
				}
				a.Screen.Focus = true
				a.Screen.Selected = 1
				if k == "Right" {
					a.Screen.entries[1].folded = true
				}
			default:
				a, fb = completing(t)
				a.Screen.entries = []entry{{kind: "user", head: "> first"}}
				a.history = []string{"first"}
				if c.Name == "prompt-history" {
					if k == "Down" {
						a.histPos = 1
						a.input = []rune("first")
					}
				} else if c.Name != "commands" && c.Name != "paths" && c.Name != "focus-transcript" && c.Name != "quit" {
					typed(a, "hi")
				}
				a.Screen.Scroll = 10
			}
			keys[k](a)
			if !effects[c.Name](a, fb) {
				t.Errorf("%s does not do what the table says: %s", k, c.Help)
			}
		}
	}
}

// TestASlashOffersCommands: a / at the start offers the commands, fewer as more is typed, and Tab or Enter fills the selected
// one in without running it; a name typed whole runs on Enter, popup or not.
func TestASlashOffersCommands(t *testing.T) {
	down, tab, ret, esc := tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyTab}, tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyEsc}
	a, fb := completing(t)
	a.Screen.held = true
	typeAndSettle(a, "/re")
	if f := a.Frame(); len(a.complete.items) != 1 || !strings.Contains(f, "▸ /release — lift the hold") {
		t.Fatalf("no popup:\n%s", f)
	}
	press(a, ret)
	if fb.releases != 0 || string(a.input) != "/release " || len(a.complete.items) != 0 {
		t.Fatalf("Enter on /re: releases %d, composer %q, %d offers", fb.releases, string(a.input), len(a.complete.items))
	}
	press(a, ret)
	if fb.releases != 1 || len(a.input) != 0 {
		t.Errorf("Enter on the whole name: releases %d, composer %q", fb.releases, string(a.input))
	}

	typeAndSettle(a, "/s")
	press(a, down)
	press(a, tab)
	if string(a.input) != "/send " {
		t.Errorf("Down, Tab on /s: composer %q", string(a.input))
	}
	a.input = nil

	typeAndSettle(a, "/cancel")
	if len(a.complete.items) != 1 {
		t.Errorf("a whole name is not offered: %+v", a.complete.items)
	}
	press(a, ret)
	if fb.cancels != 1 || len(a.input) != 0 || len(a.complete.items) != 0 {
		t.Errorf("/cancel: cancels %d, composer %q, offers %+v", fb.cancels, string(a.input), a.complete.items)
	}

	typeAndSettle(a, "/c")
	press(a, esc)
	if fb.cancels != 1 || len(a.complete.items) != 0 || string(a.input) != "/c" {
		t.Errorf("Esc with the popup open: cancels %d, offers %+v, composer %q", fb.cancels, a.complete.items, string(a.input))
	}
	for _, s := range []string{"see /c", "//c", "/etc/ho", "/steer c", "/nope"} {
		a.input = nil
		typeAndSettle(a, s)
		if len(a.complete.items) != 0 {
			t.Errorf("%q offers %+v", s, a.complete.items)
		}
	}
	if len(fb.sent) != 0 {
		t.Errorf("sent %q", fb.sent)
	}
}

// TestThePopupFitsTheWidth: a command's help is cut to the terminal's width.
func TestThePopupFitsTheWidth(t *testing.T) {
	a, _ := completing(t)
	a.Update(tea.WindowSizeMsg{Width: 24, Height: 14})
	typeAndSettle(a, "/")
	for l := range strings.SplitSeq(a.Frame(), "\n") {
		if cells(l) > 24 {
			t.Errorf("%d cells: %q", cells(l), l)
		}
	}
}
