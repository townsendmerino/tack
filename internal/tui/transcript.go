package tui

import (
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/proto"
)

// transcriptKey handles keyboard navigation while the transcript has focus (ADR-009, K3).
// Navigation keys never overlap with Question keys (a, s, d, e), so an open question whose wait has elapsed can be
// answered directly while focused on the transcript without losing a composer draft; Esc returns focus to the composer
// without cancelling a running turn (Rule 7).
func (a *App) transcriptKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.Type {
	case tea.KeyCtrlC:
		return a, a.handleCtrlC()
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
	case tea.KeyPgUp, tea.KeyCtrlU:
		a.Screen.followSelected = false
		a.Screen.Scroll += max(a.height/2, 1)
		return a, nil
	case tea.KeyPgDown, tea.KeyCtrlD:
		a.Screen.followSelected = false
		a.Screen.Scroll = max(a.Screen.Scroll-max(a.height/2, 1), 0)
		return a, nil
	case tea.KeyRunes:
		if len(k.Runes) != 1 {
			return a, nil
		}
		if q, ok := a.Screen.Pending(); ok && a.questionReady() {
			if cmd, answered := a.answerQuestion(q, k.Runes[0]); answered {
				return a, cmd
			}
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
				a.Screen.followSelected = true
			}
		case 'G':
			if n := len(a.Screen.entries); n > 0 {
				a.Screen.Selected = n - 1
				a.Screen.Scroll = 0
				a.Screen.followSelected = true
			}
		case 'i':
			a.Screen.Focus = false
		case '/', '@':
			a.Screen.Focus = false
			a.insertRunes(k.Runes[0])
			return a, a.refresh()
		}
	}
	return a, nil
}

// answerQuestion handles single-key permission responses (a, s, d, e) for an open question q, reporting whether r is
// an answer key.
func (a *App) answerQuestion(q Question, r rune) (tea.Cmd, bool) {
	decision, scope := "", "once"
	switch unicode.ToLower(r) {
	case 'a':
		decision = proto.DecisionAllow
	case 's':
		decision, scope = proto.DecisionAllow, "session"
	case 'd':
		decision = proto.DecisionDeny
	case 'e':
		a.openRuleEdit()
		return nil, true
	default:
		return nil, false
	}
	b := a.Backend
	return func() tea.Msg { return AnsweredMsg{Err: b.Respond(q.ID, q.Seq, decision, scope, "")} }, true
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
	a.setInput([]rune(a.history[len(a.history)-a.histPos]))
	return true
}

// historyDown moves one step newer in prompt history, clearing the composer past the newest entry.
func (a *App) historyDown() bool {
	if a.histPos == 0 {
		return false
	}
	a.histPos--
	if a.histPos == 0 {
		a.clearInput()
	} else {
		a.setInput([]rune(a.history[len(a.history)-a.histPos]))
	}
	return true
}

func (v *View) stepSelect(delta int) {
	n := len(v.entries)
	if n == 0 {
		return
	}
	v.Selected = min(max(v.Selected+delta, 0), n-1)
	v.followSelected = true
}

func (v *View) setFold(folded bool) {
	if v.Selected < 0 || v.Selected >= len(v.entries) {
		return
	}
	e := &v.entries[v.Selected]
	if e.kind == "thinking" {
		if folded {
			e.expanded = false
		} else if strings.TrimSpace(e.rawResult) != "" {
			e.expanded = true
		}
		e.folded = false
		v.followSelected = true
		return
	}
	e.folded = folded
	if folded {
		e.expanded = false
	}
	v.followSelected = true
}

func (v *View) toggleFold() {
	if v.Selected < 0 || v.Selected >= len(v.entries) {
		return
	}
	e := &v.entries[v.Selected]
	if e.kind == "thinking" {
		if strings.TrimSpace(e.rawResult) != "" {
			e.expanded = !e.expanded
		}
		e.folded = false
		v.followSelected = true
		return
	}
	e.folded = !e.folded
	if e.folded {
		e.expanded = false
	}
	v.followSelected = true
}

func (v *View) openSelected() {
	if v.Selected < 0 || v.Selected >= len(v.entries) {
		return
	}
	e := &v.entries[v.Selected]
	e.folded = false
	if strings.TrimSpace(e.rawResult) != "" {
		e.expanded = !e.expanded
	}
	v.followSelected = true
}

func (v *View) toggleAllFolds() {
	anyOpen := false
	for i := range v.entries {
		switch v.entries[i].kind {
		case "tool":
			if !v.entries[i].folded {
				anyOpen = true
			}
		case "thinking":
			if v.entries[i].expanded {
				anyOpen = true
			}
		}
		if anyOpen {
			break
		}
	}
	for i := range v.entries {
		switch v.entries[i].kind {
		case "tool":
			v.entries[i].folded = anyOpen
			if anyOpen {
				v.entries[i].expanded = false
			}
		case "thinking":
			v.entries[i].folded = false
			if anyOpen {
				v.entries[i].expanded = false
			} else if strings.TrimSpace(v.entries[i].rawResult) != "" {
				v.entries[i].expanded = true
			}
		}
	}
}
