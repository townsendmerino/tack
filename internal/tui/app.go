package tui

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"github.com/townsendmerino/tack/internal/proto"
)

// EventMsg is one of the session's events, in log order, from the daemon's subscription.
type EventMsg proto.Event

// SentMsg is the answer to a Backend.Prompt: nil Err means the daemon took the prompt.
type SentMsg struct{ Err error }

// Backend is what the terminal layer needs from the daemon connection: start a turn with the user's message, and answer an
// open permission question by the seq of its permission.requested event (decision allow or deny, scope once or session). The
// session's events come back as EventMsg through the program's Send.
type Backend interface {
	// Prompt sends the composer's text: it starts a turn, or, while one runs, queues a follow-up that starts once the turn
	// ends normally (session/prompt with queue; DESIGN §6.3).
	Prompt(text string) error
	// Steer sends text to the running turn, which takes it at its next request boundary (session/steer).
	Steer(text string) error
	// Followup sends a queued follow-up now, or drops it (session/followup; action proto.FollowupSend or FollowupDrop).
	Followup(id, action string) error
	Respond(id string, seq int64, decision, scope, rule string) error
	// Cancel ends the session's running turn (session/cancel); with none running it does nothing and succeeds.
	Cancel() error
	// Complete lists the workspace paths a query after an @ matches (workspace/complete), best first.
	Complete(query string) ([]proto.CompletionItem, error)
	// Release lifts the session's hold (session/release): the guard held it for the owner's review, and only a person at this screen can.
	Release() error
	// SetMode moves the session to a mode (session/setMode) and returns the mode it has now, which a repository's ceiling can
	// make lower than the one asked for. confirmed says the user confirmed a move to auto: only the y key sets it.
	SetMode(m proto.Mode, confirmed bool) (proto.Mode, error)
}

// ReleasedMsg is the answer to a Backend.Release: the session.released event that follows is what ends the hold on screen.
type ReleasedMsg struct{ Err error }

// CancelledMsg is the answer to a Backend.Cancel: the turn's end arrives as events.
type CancelledMsg struct{ Err error }

// AnsweredMsg is the answer to a Backend.Respond: nil Err means the daemon took it, and the permission.resolved event that
// follows is what closes the question on screen.
type AnsweredMsg struct{ Err error }

// App is the Bubble Tea model (DESIGN §10): a View (Screen) of the session, a one-line composer under it, and keys. It holds no
// connection state; a prompt goes through Backend, whose call runs in a command so the UI never blocks on the daemon.
type App struct {
	Screen  View
	Backend Backend
	// Picker, when set, has the screen until it opens a session, which sets Backend (picker.go).
	Picker *Picker
	// Pick, when set, builds a fresh Picker for /sessions mid-session; nil means no earlier sessions can be listed.
	Pick func() *Picker
	// Debounce is how long @ completion waits after a key before asking; zero means 50 ms.
	Debounce time.Duration

	complete      completion
	confirmAuto   bool      // the confirmation for moving to auto is open (mode.go)
	pane          string    // the pane shown above the composer: "", or a name from panes (panes.go)
	rule          *ruleEdit // the rule editor is open (rule.go)
	input         []rune
	history       []string // earlier prompts in this session (Up/Down when composer is empty)
	histPos       int      // 0 = not browsing; 1 = newest, len(history) = oldest
	width, height int
	quit          bool
	// Now reads the time an event arrives at, which is when the status line's phase it starts began; nil means time.Now.
	Now func() time.Time
	// The clock: now is the last TickMsg, and since when the current phase began. The view keeps no clock; Frame gives it
	// the elapsed time, now less since.
	now, since time.Time
	question   questionClock
}

// questionWait is how long a question is on screen before it takes its keys (ADR-009): a key pressed as it opens was meant for
// the composer, and an accident must not allow a command.
const questionWait = time.Second

// questionClock is the open question's clock: its seq, and when it arrived.
type questionClock struct {
	seq int64
	at  time.Time
}

// questionReadyMsg redraws the screen once a question's wait is over.
type questionReadyMsg struct{}

// waitForQuestion starts the wait of a question that has just opened, and asks for the redraw at its end.
func (a *App) waitForQuestion() tea.Cmd {
	q, open := a.Screen.Pending()
	if !open || q.Seq == a.question.seq {
		return nil
	}
	a.question = questionClock{q.Seq, a.arrived()}
	return tea.Tick(questionWait, func(time.Time) tea.Msg { return questionReadyMsg{} })
}

// questionReady reports whether the open question has waited long enough to take its keys.
func (a *App) questionReady() bool { return a.arrived().Sub(a.question.at) >= questionWait }

// ConfigMsg is the daemon's word on its config, from the terminal layer: Stale says the file changed since the daemon read
// it, so it runs with an older config (daemon/status's config_stale).
type ConfigMsg struct{ Stale bool }

// TickMsg is the terminal layer's clock, once a second: the only time the screen reads, so the view stays a pure fold
// of the session's events.
type TickMsg time.Time

// tick asks for the next TickMsg a second from now.
func tick() tea.Cmd { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return TickMsg(t) }) }

// Init starts the clock; the caller subscribes before it runs the program.
func (a *App) Init() tea.Cmd { return tick() }

// Update folds in an event, a resize, a key or a prompt's answer.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case ConfigMsg:
		a.Screen.Status.OldConfig = m.Stale
	case TickMsg:
		a.now = time.Time(m)
		if a.since.IsZero() {
			a.since = a.now
		}
		return a, tick()
	case EventMsg:
		began := a.Screen.Status.Began
		ev := proto.Event(m)
		a.Screen.Apply(ev)
		if ev.Type == proto.EvUserMessage {
			if p, err := ev.Decode(); err == nil {
				a.recordPrompt(contentText(p.(proto.UserMessage).Content))
			}
		}
		if a.Screen.Status.Began != began {
			a.since = a.arrived() // a new phase: its time counts from its event's arrival
		}
		if _, open := a.Screen.Pending(); !open {
			a.rule = nil // the question is gone, answered elsewhere or ended: a rule for it would go to nothing
		}
		return a, a.waitForQuestion()
	case SentMsg:
		if m.Err != nil {
			a.Screen.note("! prompt: " + m.Err.Error())
		}
	case AnsweredMsg:
		var pe *proto.Error
		switch {
		case m.Err == nil:
		case errors.As(m.Err, &pe) && pe.Code == proto.CodeNotPending:
			a.Screen.note("! that question was already answered")
		case errors.As(m.Err, &pe) && pe.Code == proto.CodeMethodNotFound:
			a.Screen.note("! the daemon is older than this screen and cannot take answers; restart it")
		default:
			a.Screen.note("! answer: " + m.Err.Error())
		}
	case OpenedMsg:
		return a, a.opened(m)
	case ModeSetMsg:
		a.modeSet(m)
	case CancelledMsg:
		var pe *proto.Error
		switch {
		case m.Err == nil:
		case errors.As(m.Err, &pe) && pe.Code == proto.CodeMethodNotFound:
			a.Screen.note("! the daemon is older than this screen and cannot cancel; restart it")
		default:
			a.Screen.note("! cancel: " + m.Err.Error())
		}
	case SteeredMsg:
		var pe *proto.Error
		switch {
		case m.Err == nil:
			if strings.TrimSpace(string(a.input)) == m.Text {
				a.input = nil
			}
		case errors.As(m.Err, &pe) && pe.Code == proto.CodeNotRunning:
			a.Screen.note("! no turn is running to steer; Enter sends it as a prompt")
			if len(a.input) == 0 { // /steer emptied the composer: give the text back
				a.input = []rune(m.Text)
			}
		default:
			a.Screen.note("! steer: " + m.Err.Error())
			if len(a.input) == 0 {
				a.input = []rune(m.Text)
			}
		}
	case FollowupMsg:
		if m.Err != nil {
			a.Screen.note("! follow-up: " + m.Err.Error())
		}
	case debounceMsg:
		return a, a.debounced(m)
	case completedMsg:
		a.completed(m)
	case tea.WindowSizeMsg:
		a.width, a.height = m.Width, m.Height
	case tea.KeyMsg:
		return a.key(m)
	}
	return a, nil
}

// key handles the popup's keys when paths or commands are offered, and otherwise the composer's; a key that changes the composer starts a
// new completion request.
func (a *App) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.Picker != nil && k.Type != tea.KeyCtrlC && k.Type != tea.KeyCtrlD {
		if k.Type == tea.KeyEsc && a.Backend != nil && !a.Picker.opening {
			a.Picker = nil
			return a, nil
		}
		return a, a.Picker.key(k)
	}
	if a.Screen.Focus {
		return a.transcriptKey(k)
	}
	if len(a.complete.items) > 0 {
		switch k.Type {
		case tea.KeyDown:
			a.complete.sel = (a.complete.sel + 1) % len(a.complete.items)
			return a, nil
		case tea.KeyUp:
			a.complete.sel = (a.complete.sel + len(a.complete.items) - 1) % len(a.complete.items)
			return a, nil
		case tea.KeyTab:
			return a, a.accept()
		case tea.KeyEnter:
			if !k.Alt && !a.typedWhole() { // Alt+Enter is a new line, whatever is offered
				return a, a.accept()
			}
		case tea.KeyEsc:
			a.complete.reqID++ // an answer still on its way is for a popup that was closed
			a.complete.items, a.complete.sel = nil, 0
			return a, nil
		}
	}
	before := string(a.input)
	m, cmd := a.typing(k)
	if string(a.input) != before {
		cmd = tea.Batch(cmd, a.refresh())
	}
	return m, cmd
}

// cancel asks the daemon to end the running turn.
func (a *App) cancel() tea.Cmd {
	b := a.Backend
	return func() tea.Msg { return CancelledMsg{Err: b.Cancel()} }
}

func (a *App) typing(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.confirmAuto && k.Type != tea.KeyCtrlC && k.Type != tea.KeyCtrlD {
		return a, a.confirmKey(k) // the confirmation takes the next key, whatever it is
	}
	if a.rule != nil && k.Type != tea.KeyCtrlC && k.Type != tea.KeyCtrlD {
		return a, a.ruleKey(k) // the editor takes every other key
	}
	switch k.Type {
	case tea.KeyShiftTab:
		return a, a.cycleMode()
	case tea.KeyCtrlC, tea.KeyCtrlD:
		a.quit = true
		return a, tea.Quit
	case tea.KeyEsc:
		// Esc ends the turn, a pending question included (the daemon denies it); the composer keeps its text.
		return a, a.cancel()
	}
	// While a question is open its keys answer it, and nothing else is typed: a letter the user meant for the composer must
	// not be taken for an answer after the question has gone, nor one meant as an answer land in the composer.
	if q, ok := a.Screen.Pending(); ok && (k.Type == tea.KeyRunes || k.Type == tea.KeySpace || k.Type == tea.KeyEnter) {
		decision, scope := "", "once"
		if k.Type == tea.KeyRunes && len(k.Runes) == 1 && a.questionReady() {
			switch unicode.ToLower(k.Runes[0]) {
			case 'a':
				decision = proto.DecisionAllow
			case 's':
				decision, scope = proto.DecisionAllow, "session"
			case 'd':
				decision = proto.DecisionDeny
			case 'e':
				a.openRuleEdit()
				return a, nil
			}
		}
		if decision == "" {
			return a, nil
		}
		b := a.Backend
		return a, func() tea.Msg { return AnsweredMsg{Err: b.Respond(q.ID, q.Seq, decision, scope, "")} }
	}
	switch k.Type {
	case tea.KeyTab:
		if len(a.Screen.entries) > 0 {
			a.Screen.Focus = true
			a.Screen.Selected = len(a.Screen.entries) - 1
		}
		return a, nil
	case tea.KeyUp:
		a.historyUp()
		return a, nil
	case tea.KeyDown:
		a.historyDown()
		return a, nil
	case tea.KeyCtrlJ:
		a.histPos = 0
		a.input = append(a.input, '\n')
	case tea.KeyCtrlS: // steer the running turn with the composer's text (raw mode delivers Ctrl-S; no flow control)
		return a, a.steer(strings.TrimSpace(string(a.input)))
	case tea.KeyEnter:
		if k.Alt {
			a.histPos = 0
			a.input = append(a.input, '\n')
			break
		}
		text := strings.TrimSpace(string(a.input))
		if text == "" {
			return a, nil
		}
		if isLeaveWord(text) {
			return a, a.leave()
		}
		if strings.HasPrefix(text, "//") {
			text = text[1:] // a prompt that really starts with a slash
		} else if cmd, handled, known := a.runSlash(text); handled {
			if known {
				a.input = nil
				a.histPos = 0
			}
			return a, cmd
		}
		a.recordPrompt(text)
		a.input = nil
		a.histPos = 0
		a.Screen.Scroll = 0
		b := a.Backend
		return a, func() tea.Msg { return SentMsg{Err: b.Prompt(text)} }
	case tea.KeyBackspace:
		a.histPos = 0
		if len(a.input) > 0 {
			a.input = a.input[:len(a.input)-1]
		}
	case tea.KeyPgUp:
		a.Screen.Scroll += max(a.height/2, 1)
	case tea.KeyPgDown:
		a.Screen.Scroll = max(a.Screen.Scroll-max(a.height/2, 1), 0)
	case tea.KeySpace:
		a.histPos = 0
		a.input = append(a.input, ' ')
	case tea.KeyRunes:
		a.histPos = 0
		runes := k.Runes
		if k.Paste { // a paste keeps its lines: CRLF and CR are one newline each, and every other control is still dropped
			runes = []rune(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(runes)))
		}
		for _, r := range runes {
			if k.Paste && r == '\n' {
				a.input = append(a.input, r)
				continue
			}
			if !hiddenRune(r) && r != utf8.RuneError && r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f) {
				a.input = append(a.input, r)
			}
		}
	}
	return a, nil
}

// Frame is the screen: the view above the composer line, which is cut from its left when it outgrows the width so the
// cursor end stays visible.
func (a *App) Frame() string {
	if a.width <= 0 || a.height <= 0 {
		return ""
	}
	if a.Picker != nil {
		return a.Picker.frame(a.width, a.height, a.arrived())
	}
	a.Screen.Status.Elapsed = 0
	if a.Screen.Status.Phase != "" && !a.since.IsZero() {
		a.Screen.Status.Elapsed = a.now.Sub(a.since)
	}
	if q, open := a.Screen.Pending(); open {
		if e := a.Screen.call(q.ID); e != nil {
			e.early = !a.questionReady()
		}
	}
	if a.height < 2 {
		return a.Screen.Render(a.width, a.height)
	}
	composer := a.composerRows()
	rows := append(append(a.confirmRows(), a.ruleRows()...), a.popup()...)
	avail := a.height - len(composer)
	if len(rows) > avail-2 { // the popup never takes the screen: the transcript keeps at least two rows
		rows = rows[:max(avail-2, 0)]
	}
	paneRows := a.paneRows(avail - 2 - len(rows)) // what the popup left, less the transcript's two rows
	body := a.Screen.Render(a.width, avail-len(rows)-len(paneRows))
	for _, r := range paneRows {
		body += "\n" + r
	}
	for _, r := range rows {
		body += "\n" + r
	}
	return body + "\n" + strings.Join(composer, "\n")
}

// maxComposerRows is the most lines the composer shows; the last ones, when it holds more.
const maxComposerRows = 5

// composerRows draws the composer's last lines: "> " before the first line of the text and two spaces before the rest, each
// cut from its left to fit the width, with the cursor mark after the last. It leaves the transcript at least one row.
func (a *App) composerRows() []string {
	lines := strings.Split(string(a.input), "\n")
	n := min(len(lines), maxComposerRows, max(a.height-1, 1))
	first := len(lines) - n
	out := make([]string, 0, n)
	for i := first; i < len(lines); i++ {
		line, room := "  "+lines[i], a.width
		if i == 0 {
			line = "> " + lines[i]
		}
		if i == len(lines)-1 {
			room-- // the cursor mark
		}
		for runewidth.StringWidth(line) > room {
			_, w := utf8.DecodeRuneInString(line)
			line = line[w:]
		}
		if i == len(lines)-1 {
			line += "▏"
		}
		out = append(out, line)
	}
	return out
}

// View renders Frame; it is the tea.Model method.
func (a *App) View() string { return a.Frame() }

// SteeredMsg is the answer to a Backend.Steer: the user.steer event that follows shows where it entered.
type SteeredMsg struct {
	Text string // what was sent: the composer is cleared on success only if it still holds this
	Err  error
}

// steer sends text to the running turn; with no text it does nothing. The composer keeps the text until the daemon takes
// it (SteeredMsg), so a refused steer can still be sent as a prompt.
func (a *App) steer(text string) tea.Cmd {
	if text == "" {
		return nil
	}
	b := a.Backend
	return func() tea.Msg { return SteeredMsg{Text: text, Err: b.Steer(text)} }
}

// FollowupMsg is the answer to a Backend.Followup.
type FollowupMsg struct{ Err error }

// arrived is the time now, by Now.
func (a *App) arrived() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}
