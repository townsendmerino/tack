package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/proto"
)

// TestTranscriptFocusAndFolding: Tab enters transcript focus, j/k/Up/Down step through entries, Space/Left/Right fold
// and unfold, o/Enter toggles full tool output, x collapses/expands all tool/thinking entries, g/G jump to first/latest,
// Esc returns to composer without cancelling, / and @ return to composer with that char typed, and Question keys (a/s/d/e)
// are ignored in transcript focus (ADR-009 Rules 2 & 7).
func TestTranscriptFocusAndFolding(t *testing.T) {
	fb := &fakeBackend{}
	a := &App{Backend: fb}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	a.Screen.entries = []entry{
		{kind: "user", head: "> explain main"},
		{kind: "tool", head: "▸ read main.go", result: "package main (+2 lines)", rawResult: "package main\nfunc main() {}\n"},
		{kind: "text", head: "It starts the binary."},
	}

	// Tab enters transcript focus at the last entry.
	press(a, tea.KeyMsg{Type: tea.KeyTab})
	if !a.Screen.Focus || a.Screen.Selected != 2 {
		t.Fatalf("after Tab: focus=%v sel=%d, want true, 2", a.Screen.Focus, a.Screen.Selected)
	}

	// k moves up to the tool entry; Space folds it; Frame shows "(folded)".
	press(a, rune1('k'))
	if a.Screen.Selected != 1 {
		t.Fatalf("after k: sel=%d, want 1", a.Screen.Selected)
	}
	press(a, tea.KeyMsg{Type: tea.KeySpace})
	if f := a.Frame(); !strings.Contains(f, "▶ ▸ read main.go … (folded)") {
		t.Fatalf("folded frame missing marker:\n%s", f)
	}

	// o unfolds and expands the full raw output.
	press(a, rune1('o'))
	if f := a.Frame(); !strings.Contains(f, "func main() {}") {
		t.Fatalf("expanded frame missing raw output:\n%s", f)
	}

	// x collapses all foldable entries, second x expands them again.
	press(a, rune1('x'))
	if !a.Screen.entries[1].folded {
		t.Fatal("first x should fold tool entry")
	}
	press(a, rune1('x'))
	if a.Screen.entries[1].folded {
		t.Fatal("second x should unfold tool entry")
	}

	// Question keys (a, s, d, e) do nothing in transcript focus (ADR-009 Rule 2).
	for _, r := range []rune{'a', 's', 'd', 'e'} {
		press(a, rune1(r))
	}
	if len(fb.answers) != 0 || a.rule != nil || !a.Screen.Focus {
		t.Fatalf("question keys acted in transcript focus: answers=%d rule=%v focus=%v", len(fb.answers), a.rule, a.Screen.Focus)
	}

	// g jumps to first, G jumps to latest and resets scroll.
	a.Screen.Scroll = 5
	press(a, rune1('g'))
	if a.Screen.Selected != 0 {
		t.Fatalf("after g: sel=%d, want 0", a.Screen.Selected)
	}
	press(a, rune1('G'))
	if a.Screen.Selected != 2 || a.Screen.Scroll != 0 {
		t.Fatalf("after G: sel=%d scroll=%d, want 2, 0", a.Screen.Selected, a.Screen.Scroll)
	}

	// Esc exits transcript focus WITHOUT cancelling a turn (Rule 7).
	press(a, tea.KeyMsg{Type: tea.KeyEsc})
	if a.Screen.Focus || fb.cancels != 0 {
		t.Fatalf("after Esc: focus=%v cancels=%d, want false, 0", a.Screen.Focus, fb.cancels)
	}

	// Tab back in, then / returns to composer with '/' typed.
	press(a, tea.KeyMsg{Type: tea.KeyTab})
	press(a, rune1('/'))
	if a.Screen.Focus || string(a.input) != "/" {
		t.Fatalf("after /: focus=%v input=%q, want false, %q", a.Screen.Focus, string(a.input), "/")
	}
}

// TestPromptHistory: Up/Down on an empty composer cycles earlier prompts, and Down past the newest clears it.
func TestPromptHistory(t *testing.T) {
	a := &App{Backend: &fakeBackend{}}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	typed(a, "first prompt")
	press(a, tea.KeyMsg{Type: tea.KeyEnter})
	typed(a, "second prompt")
	press(a, tea.KeyMsg{Type: tea.KeyEnter})

	press(a, tea.KeyMsg{Type: tea.KeyUp})
	if string(a.input) != "second prompt" {
		t.Fatalf("Up 1: %q, want second prompt", string(a.input))
	}
	press(a, tea.KeyMsg{Type: tea.KeyUp})
	if string(a.input) != "first prompt" {
		t.Fatalf("Up 2: %q, want first prompt", string(a.input))
	}
	press(a, tea.KeyMsg{Type: tea.KeyDown})
	if string(a.input) != "second prompt" {
		t.Fatalf("Down 1: %q, want second prompt", string(a.input))
	}
	press(a, tea.KeyMsg{Type: tea.KeyDown})
	if string(a.input) != "" {
		t.Fatalf("Down 2: %q, want empty", string(a.input))
	}
}

// TestSessionsSlashCommand: /sessions opens the picker mid-session, Esc cancels back to the active session, and
// selecting a session resets Screen and switches Backend.
func TestSessionsSlashCommand(t *testing.T) {
	fb1 := &fakeBackend{}
	fb2 := &fakeBackend{}
	now := time.Now()
	a := &App{
		Backend: fb1,
		Pick: func() *Picker {
			return &Picker{
				Workspace: "~/repo",
				Sessions:  []proto.SessionInfo{{ID: "s_other000000000000000000000", Title: "older", LastTurnAt: &now}},
				Open:      func(proto.SessionID) (Backend, error) { return fb2, nil },
			}
		},
	}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	a.Screen.note("old session line")

	typed(a, "/sessions")
	press(a, tea.KeyMsg{Type: tea.KeyEnter})
	if a.Picker == nil {
		t.Fatal("/sessions did not open picker")
	}

	// Esc closes picker and returns to active session.
	press(a, tea.KeyMsg{Type: tea.KeyEsc})
	if a.Picker != nil || a.Backend != fb1 {
		t.Fatal("Esc from mid-session picker did not return to active session")
	}

	// Open again, pick the other session, verify Screen reset and Backend switched.
	typed(a, "/sessions")
	press(a, tea.KeyMsg{Type: tea.KeyEnter})
	press(a, tea.KeyMsg{Type: tea.KeyDown})
	cmd := a.Picker.key(tea.KeyMsg{Type: tea.KeyEnter})
	a.Update(cmd())
	if a.Picker != nil || a.Backend != fb2 || len(a.Screen.entries) != 0 {
		t.Fatalf("after switch: picker=%v backendSwitched=%v entries=%d", a.Picker, a.Backend == fb2, len(a.Screen.entries))
	}
}
