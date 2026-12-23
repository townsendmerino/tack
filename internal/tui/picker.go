package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"github.com/townsendmerino/tack/internal/proto"
)

// Picker is the start picker (DESIGN §10): the workspace's earlier sessions under a "New session" row, which is selected
// first. Enter opens the selected row, and typing starts a new session with the text in its composer. It has the screen
// while App.Picker is set; App drops it once a session is open.
type Picker struct {
	// Workspace is the directory as the header shows it.
	Workspace string
	// Sessions are the rows, as PickerSessions gives them.
	Sessions []proto.SessionInfo
	// Current is the session already on screen when /sessions opened the picker; "" on the start picker.
	Current proto.SessionID
	// Open opens the session id, or a new one for "", and subscribes to it. It runs off the UI goroutine.
	Open func(id proto.SessionID) (Backend, error)

	sel     int          // 0 is the new session; i is Sessions[i-1]
	page    int          // rows visible in the last rendered frame, for PgUp/PgDn
	opening bool         // Open is running
	early   []tea.KeyMsg // text keys pressed while it runs, for the composer it opens
	failed  string       // why the last Open failed
}

// OpenedMsg is the answer to Picker.Open or /new.
type OpenedMsg struct {
	Backend Backend
	Err     error
}

// PickerSessions is what the picker lists of all: the sessions the user prompted, the last used first. A subagent's
// session is its parent's, and one with no prompt holds nothing to go back to.
func PickerSessions(all []proto.SessionInfo) []proto.SessionInfo {
	out := slices.DeleteFunc(slices.Clone(all), func(s proto.SessionInfo) bool { return s.Parent != "" || s.LastTurnAt == nil })
	slices.SortStableFunc(out, func(a, b proto.SessionInfo) int {
		return cmp.Or(b.LastTurnAt.Compare(*a.LastTurnAt), cmp.Compare(b.ID, a.ID))
	})
	return out
}

// selectedID returns the selected session's id when a session row (not "New session") is highlighted.
func (p *Picker) selectedID() (proto.SessionID, bool) {
	if p.sel <= 0 || p.sel-1 >= len(p.Sessions) {
		return "", false
	}
	return p.Sessions[p.sel-1].ID, true
}

// key takes a key while the picker has the screen. Text typed while a session opens is kept for its composer, so typing
// straight on loses nothing; any other key then is dropped, since Esc would end a turn the user has not seen yet.
func (p *Picker) key(k tea.KeyMsg) tea.Cmd {
	if p.opening {
		switch k.Type {
		case tea.KeyRunes, tea.KeySpace, tea.KeyBackspace, tea.KeyEnter, tea.KeyCtrlJ:
			p.early = append(p.early, k)
		}
		return nil
	}
	rows := len(p.Sessions) + 1
	step := max(p.page, 5)
	switch k.Type {
	case tea.KeyDown:
		p.sel = (p.sel + 1) % rows
	case tea.KeyUp:
		p.sel = (p.sel + rows - 1) % rows
	case tea.KeyHome:
		p.sel = 0
	case tea.KeyEnd:
		p.sel = rows - 1
	case tea.KeyPgUp:
		p.sel = max(p.sel-step, 0)
	case tea.KeyPgDown:
		p.sel = min(p.sel+step, rows-1)
	case tea.KeyEnter:
		if p.sel == 0 {
			return p.open("")
		}
		return p.open(p.Sessions[p.sel-1].ID)
	case tea.KeyRunes:
		p.sel = 0
		p.early = []tea.KeyMsg{k}
		return p.open("")
	}
	return nil
}

func (p *Picker) open(id proto.SessionID) tea.Cmd {
	p.opening, p.failed = true, ""
	open := p.Open
	return func() tea.Msg {
		b, err := open(id)
		return OpenedMsg{Backend: b, Err: err}
	}
}

// resetForSession clears per-session view and composer state while preserving the configured context window denominator.
func (a *App) resetForSession() {
	win := a.Screen.Status.Window
	a.Screen = View{Status: Status{Window: win}}
	a.history, a.histPos = nil, 0
	a.pane, a.rule, a.confirmAuto = "", nil, false
	a.clearInput()
	a.complete = completion{}
}

// opened ends the picker (or finishes /new) with the session's backend and gives the composer the keys pressed meanwhile;
// a failed open from the picker returns to the rows with the reason, while a failed /new notes the error in the transcript.
func (a *App) opened(m OpenedMsg) tea.Cmd {
	p := a.Picker
	if p == nil {
		if m.Err != nil {
			a.Screen.note("! new session: " + m.Err.Error())
			return nil
		}
		if a.Backend != nil {
			a.resetForSession()
		}
		a.Backend = m.Backend
		a.question.at = a.arrived()
		if r, ok := m.Backend.(interface{ Ready() }); ok {
			r.Ready()
		}
		return nil
	}
	if m.Err != nil {
		p.opening, p.early, p.failed = false, nil, m.Err.Error()
		return nil
	}
	if a.Backend != nil {
		a.resetForSession()
	}
	a.Backend, a.Picker = m.Backend, nil
	a.question.at = a.arrived() // a question in the replay is on screen only from now: its wait starts here
	if r, ok := m.Backend.(interface{ Ready() }); ok {
		r.Ready()
	}
	var cmds []tea.Cmd
	for _, k := range p.early {
		_, cmd := a.key(k)
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

// pickerColumns is the width from which a row shows more than its title.
const pickerColumns = 60

// frame draws the picker: the header, as many rows as fit around the selected one, and the keys.
func (p *Picker) frame(width, height int, now time.Time) string {
	foot := "↑↓ choose · Enter open · or just type to start a new session"
	if p.opening {
		foot = "opening…"
	}
	tail := []string{"", fit("  "+foot, width)}
	if p.failed != "" {
		tail = append([]string{"", fit("  ! "+p.failed, width)}, tail...)
	}
	out := []string{fit("  tack · "+p.Workspace, width), ""}
	room := max(height-len(out)-len(tail), 1)
	p.page = room
	first := max(min(p.sel-room/2, len(p.Sessions)+1-room), 0)
	for i := first; i < min(first+room, len(p.Sessions)+1); i++ {
		mark := "  "
		if i == p.sel {
			mark = "▸ "
		}
		out = append(out, fit(mark+p.row(i, width-2, now), width))
	}
	out = append(out, tail...)
	return strings.Join(out[:min(len(out), height)], "\n")
}

// row is row i's text: for a session its title (marked "(current)" when active), when it was last used, its mode and its state.
func (p *Picker) row(i, width int, now time.Time) string {
	if i == 0 {
		return "New session"
	}
	s := p.Sessions[i-1]
	title := cmp.Or(s.Title, "(no title)")
	current := p.Current != "" && s.ID == p.Current
	const tag = " (current)"
	if width < pickerColumns {
		if current {
			if width > cells(tag) {
				return fit(title, width-cells(tag)) + tag
			}
			return fit(title+tag, width)
		}
		return title
	}
	status := s.Status
	if s.Pending > 0 {
		status = "waiting for you"
	}
	cols := fmt.Sprintf("  %-11s  %-5s  %-15s", ago(now, *s.LastTurnAt), s.Mode, status)
	w := width - cells(cols)
	shown := fit(title, w)
	if current && w > cells(tag) {
		shown = fit(title, w-cells(tag)) + tag
	}
	return runewidth.FillRight(shown, w) + cols
}

// ago is how long before now t was, in the coarsest unit that says it, and the date beyond a week.
func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
	return t.In(now.Location()).Format("2006-01-02")
}
