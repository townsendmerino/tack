package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// transcriptKey handles keyboard navigation while the transcript has focus (ADR-009, K3).
// Navigation keys never overlap with Question keys (a, s, d, e), and Esc returns focus to the composer without
// cancelling a running turn (Rule 7).
func (a *App) transcriptKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.Type {
	case tea.KeyCtrlC, tea.KeyCtrlD:
		a.quit = true
		return a, tea.Quit
	case tea.KeyEsc, tea.KeyTab:
		a.Screen.Focus = false
		return a, nil
	case tea.KeyUp:
		a.Screen.stepSelect(-1)
		return a, nil
	case tea.KeyDown:
		a.Screen.stepSelect(1)
		return a, nil
	case tea.KeyLeft:
		a.Screen.setFold(true)
		return a, nil
	case tea.KeyRight:
		a.Screen.setFold(false)
		return a, nil
	case tea.KeySpace:
		a.Screen.toggleFold()
		return a, nil
	case tea.KeyEnter:
		a.Screen.openSelected()
		return a, nil
	case tea.KeyPgUp:
		a.Screen.Scroll += max(a.height/2, 1)
		return a, nil
	case tea.KeyPgDown:
		a.Screen.Scroll = max(a.Screen.Scroll-max(a.height/2, 1), 0)
		return a, nil
	case tea.KeyRunes:
		if len(k.Runes) != 1 {
			return a, nil
		}
		switch k.Runes[0] {
		case 'k':
			a.Screen.stepSelect(-1)
		case 'j':
			a.Screen.stepSelect(1)
		case 'o':
			a.Screen.openSelected()
		case 'x':
			a.Screen.toggleAllFolds()
		case 'g':
			if len(a.Screen.entries) > 0 {
				a.Screen.Selected = 0
			}
		case 'G':
			if n := len(a.Screen.entries); n > 0 {
				a.Screen.Selected = n - 1
				a.Screen.Scroll = 0
			}
		case 'i':
			a.Screen.Focus = false
		case '/', '@':
			a.Screen.Focus = false
			a.input = append(a.input, k.Runes[0])
			return a, a.refresh()
		}
	}
	return a, nil
}

// recordPrompt remembers a non-empty user prompt for composer Up/Down history, skipping consecutive duplicates.
func (a *App) recordPrompt(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if len(a.history) > 0 && a.history[len(a.history)-1] == text {
		return
	}
	a.history = append(a.history, text)
}

// historyUp moves one step older in prompt history when the composer is empty or already browsing history.
func (a *App) historyUp() bool {
	if len(a.history) == 0 {
		return false
	}
	if a.histPos == 0 && len(a.input) > 0 {
		return false
	}
	if a.histPos < len(a.history) {
		a.histPos++
	}
	a.input = []rune(a.history[len(a.history)-a.histPos])
	return true
}

// historyDown moves one step newer in prompt history, clearing the composer past the newest entry.
func (a *App) historyDown() bool {
	if a.histPos == 0 {
		return false
	}
	a.histPos--
	if a.histPos == 0 {
		a.input = nil
	} else {
		a.input = []rune(a.history[len(a.history)-a.histPos])
	}
	return true
}

func (v *View) stepSelect(delta int) {
	n := len(v.entries)
	if n == 0 {
		return
	}
	v.Selected = min(max(v.Selected+delta, 0), n-1)
}

func (v *View) setFold(folded bool) {
	if v.Selected < 0 || v.Selected >= len(v.entries) {
		return
	}
	e := &v.entries[v.Selected]
	e.folded = folded
	if folded {
		e.expanded = false
	}
}

func (v *View) toggleFold() {
	if v.Selected < 0 || v.Selected >= len(v.entries) {
		return
	}
	e := &v.entries[v.Selected]
	e.folded = !e.folded
	if e.folded {
		e.expanded = false
	}
}

func (v *View) openSelected() {
	if v.Selected < 0 || v.Selected >= len(v.entries) {
		return
	}
	e := &v.entries[v.Selected]
	e.folded = false
	if e.rawResult != "" {
		e.expanded = !e.expanded
	}
}

func (v *View) toggleAllFolds() {
	anyUnfolded := false
	for i := range v.entries {
		if (v.entries[i].kind == "tool" || v.entries[i].kind == "thinking") && !v.entries[i].folded {
			anyUnfolded = true
			break
		}
	}
	for i := range v.entries {
		if v.entries[i].kind == "tool" || v.entries[i].kind == "thinking" {
			v.entries[i].folded = anyUnfolded
			if anyUnfolded {
				v.entries[i].expanded = false
			}
		}
	}
}
