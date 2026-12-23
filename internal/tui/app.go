package tui

import (
	"errors"
	"slices"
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

// App is the Bubble Tea model (DESIGN §10): a View (Screen) of the session, a multi-line composer under it, and keys. It holds no
// connection state; a prompt goes through Backend, whose call runs in a command so the UI never blocks on the daemon.
type App struct {
	Screen  View
	Backend Backend
	// Picker, when set, has the screen until it opens a session, which sets Backend (picker.go).
	Picker *Picker
	// Pick, when set, builds a fresh Picker for /sessions mid-session; nil means no earlier sessions can be listed.
	Pick func() *Picker
	// Open, when set, opens a session by id or creates a fresh one for "" (/new).
	Open func(proto.SessionID) (Backend, error)
	// Debounce is how long @ completion waits after a key before asking; zero means 50 ms.
	Debounce time.Duration

	complete      completion
	confirmAuto   bool      // the confirmation for moving to auto is open (mode.go)
	pane          string    // the pane shown above the composer: "", or a name from panes (panes.go)
	rule          *ruleEdit // the rule editor is open (rule.go)
	input         []rune
	cursor        int      // rune offset in input (0 <= cursor <= len(input))
	ctrlCArmed    bool     // a first Ctrl+C cancelled a running turn; the next consecutive Ctrl+C leaves the screen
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

// turnRunning reports whether a turn has work in flight or an open permission question awaiting an answer.
func (a *App) turnRunning() bool {
	if a.Screen.Status.Phase != "" {
		return true
	}
	_, asking := a.Screen.Pending()
	return asking
}

// clampCursor keeps cursor within [0, len(input)] even if a test mutates input directly.
func (a *App) clampCursor() {
	if a.cursor < 0 {
		a.cursor = 0
	}
	if a.cursor > len(a.input) {
		a.cursor = len(a.input)
	}
}

func (a *App) clearInput() {
	a.input = nil
	a.cursor = 0
}

func (a *App) setInput(rs []rune) {
	a.input = rs
	a.cursor = len(rs)
}

func (a *App) insertRunes(rs ...rune) {
	a.clampCursor()
	if len(rs) == 0 {
		return
	}
	a.input = slices.Insert(a.input, a.cursor, rs...)
	a.cursor += len(rs)
}

// handleCtrlC clears a non-empty composer draft first; with an empty composer it cancels a running turn on the first
// press and leaves the screen on a second consecutive press or when idle.
func (a *App) handleCtrlC() tea.Cmd {
	if len(a.input) > 0 {
		a.histPos = 0
		a.ctrlCArmed = false
		a.clearInput()
		return a.refresh()
	}
	if a.turnRunning() && !a.ctrlCArmed {
		a.ctrlCArmed = true
		a.rule = nil
		a.confirmAuto = false
		return a.cancel()
	}
	return a.leave()
}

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
	case ReleasedMsg:
		var pe *proto.Error
		switch {
		case m.Err == nil:
		case errors.As(m.Err, &pe) && pe.Code == proto.CodeMethodNotFound:
			a.Screen.note("! the daemon is older than this screen and cannot release a hold; restart it")
		default:
			a.Screen.note("! release: " + m.Err.Error())
		}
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
				a.clearInput()
			}
		case errors.As(m.Err, &pe) && pe.Code == proto.CodeNotRunning:
			a.Screen.note("! no turn is running to steer; Enter sends it as a prompt")
			if len(a.input) == 0 { // /steer emptied the composer: give the text back
				a.setInput([]rune(m.Text))
			}
		default:
			a.Screen.note("! steer: " + m.Err.Error())
			if len(a.input) == 0 {
				a.setInput([]rune(m.Text))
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

// key handles the picker, modal prompts, transcript focus, completion popup, and composer input.
func (a *App) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	a.clampCursor()
	if k.Type != tea.KeyCtrlC {
		a.ctrlCArmed = false
	}
	if a.Picker != nil {
		if k.Type == tea.KeyCtrlC || k.Type == tea.KeyCtrlD {
			return a, a.leave()
		}
		if k.Type == tea.KeyEsc && !a.Picker.opening {
			if a.Backend == nil {
				return a, a.leave()
			}
			a.Picker = nil
			return a, nil
		}
		if k.Type == tea.KeyEnter && !a.Picker.opening {
			if id, ok := a.Picker.selectedID(); ok && a.Picker.Current != "" && id == a.Picker.Current {
				a.Picker = nil
				return a, nil
			}
		}
		return a, a.Picker.key(k)
	}
	if a.confirmAuto && k.Type != tea.KeyCtrlC && k.Type != tea.KeyCtrlD {
		return a, a.confirmKey(k) // the confirmation takes the next key, whatever it is
	}
	if a.rule != nil && k.Type != tea.KeyCtrlC && k.Type != tea.KeyCtrlD {
		return a, a.ruleKey(k) // the editor takes every other key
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
	beforeCursor := a.cursor
	m, cmd := a.typing(k)
	if string(a.input) != before || (a.cursor != beforeCursor && len(a.complete.items) > 0) {
		cmd = tea.Batch(cmd, a.refresh())
	}
	return m, cmd
}

// cancel asks the daemon to end the running turn.
func (a *App) cancel() tea.Cmd {
	b := a.Backend
	return func() tea.Msg { return CancelledMsg{Err: b.Cancel()} }
}

// lineBounds returns the start and end rune offsets of the logical line containing pos in a.input.
func (a *App) lineBounds(pos int) (start, end int) {
	start = pos
	for start > 0 && a.input[start-1] != '\n' {
		start--
	}
	end = pos
	for end < len(a.input) && a.input[end] != '\n' {
		end++
	}
	return start, end
}

// deleteWordBefore deletes one whitespace-delimited word before the cursor, stopping at a line break unless the cursor
// sits immediately after the line break.
func (a *App) deleteWordBefore() {
	if a.cursor <= 0 {
		return
	}
	i := a.cursor
	if a.input[i-1] == '\n' {
		a.input = slices.Delete(a.input, i-1, i)
		a.cursor = i - 1
		return
	}
	for i > 0 && a.input[i-1] != '\n' && unicode.IsSpace(a.input[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(a.input[i-1]) {
		i--
	}
	a.input = slices.Delete(a.input, i, a.cursor)
	a.cursor = i
}

// moveVertical moves the cursor one logical line up (-1) or down (+1) in a multi-line draft.
func (a *App) moveVertical(dir int) bool {
	if !slices.Contains(a.input, '\n') {
		return false
	}
	start, end := a.lineBounds(a.cursor)
	col := a.cursor - start
	if dir < 0 {
		if start == 0 {
			return false
		}
		prevStart, prevEnd := a.lineBounds(start - 1)
		a.cursor = min(prevStart+col, prevEnd)
		return true
	}
	if end >= len(a.input) {
		return false
	}
	nextStart, nextEnd := a.lineBounds(end + 1)
	a.cursor = min(nextStart+col, nextEnd)
	return true
}

func (a *App) typing(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.Type {
	case tea.KeyShiftTab:
		return a, a.cycleMode()
	case tea.KeyCtrlC:
		return a, a.handleCtrlC()
	case tea.KeyCtrlD:
		if len(a.input) == 0 {
			return a, a.leave()
		}
		a.histPos = 0
		if a.cursor < len(a.input) {
			a.input = slices.Delete(a.input, a.cursor, a.cursor+1)
		}
		return a, nil
	case tea.KeyEsc:
		if a.pane != "" && !a.turnRunning() {
			a.pane = ""
			return a, nil
		}
		// Esc ends the turn, a pending question included (the daemon denies it); the composer keeps its text.
		return a, a.cancel()
	}
	// While a question is open and the composer is empty, its keys answer it and other letters are ignored so a key
	// meant for the composer does not answer after the wait. When the composer holds a draft, typing continues normally.
	if q, ok := a.Screen.Pending(); ok && len(a.input) == 0 && (k.Type == tea.KeyRunes || k.Type == tea.KeySpace || k.Type == tea.KeyEnter) {
		if k.Type == tea.KeyRunes && len(k.Runes) == 1 && a.questionReady() {
			if cmd, answered := a.answerQuestion(q, k.Runes[0]); answered {
				return a, cmd
			}
		}
		return a, nil
	}
	switch k.Type {
	case tea.KeyTab:
		if len(a.Screen.entries) > 0 {
			a.Screen.Focus = true
			a.Screen.Selected = len(a.Screen.entries) - 1
			a.Screen.followSelected = true
		}
		return a, nil
	case tea.KeyLeft:
		if a.cursor > 0 {
			a.cursor--
		}
		return a, nil
	case tea.KeyRight:
		if a.cursor < len(a.input) {
			a.cursor++
		}
		return a, nil
	case tea.KeyHome, tea.KeyCtrlA:
		start, _ := a.lineBounds(a.cursor)
		a.cursor = start
		return a, nil
	case tea.KeyEnd, tea.KeyCtrlE:
		_, end := a.lineBounds(a.cursor)
		a.cursor = end
		return a, nil
	case tea.KeyUp:
		if !a.historyUp() && a.histPos == 0 {
			a.moveVertical(-1)
		}
		return a, nil
	case tea.KeyDown:
		if !a.historyDown() && a.histPos == 0 {
			a.moveVertical(1)
		}
		return a, nil
	case tea.KeyCtrlW:
		a.histPos = 0
		a.deleteWordBefore()
	case tea.KeyCtrlU:
		a.histPos = 0
		start, _ := a.lineBounds(a.cursor)
		if a.cursor > start {
			a.input = slices.Delete(a.input, start, a.cursor)
			a.cursor = start
		}
	case tea.KeyCtrlK:
		a.histPos = 0
		_, end := a.lineBounds(a.cursor)
		if end > a.cursor {
			a.input = slices.Delete(a.input, a.cursor, end)
		} else if a.cursor < len(a.input) && a.input[a.cursor] == '\n' {
			a.input = slices.Delete(a.input, a.cursor, a.cursor+1)
		}
	case tea.KeyDelete:
		a.histPos = 0
		if a.cursor < len(a.input) {
			a.input = slices.Delete(a.input, a.cursor, a.cursor+1)
		}
	case tea.KeyCtrlJ:
		a.histPos = 0
		a.insertRunes('\n')
	case tea.KeyCtrlS: // steer the running turn with the composer's text (raw mode delivers Ctrl-S; no flow control)
		return a, a.steer(strings.TrimSpace(string(a.input)))
	case tea.KeyEnter:
		if k.Alt {
			a.histPos = 0
			a.insertRunes('\n')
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
				a.clearInput()
				a.histPos = 0
			}
			return a, cmd
		}
		a.recordPrompt(text)
		a.clearInput()
		a.histPos = 0
		a.Screen.Scroll = 0
		b := a.Backend
		return a, func() tea.Msg { return SentMsg{Err: b.Prompt(text)} }
	case tea.KeyBackspace:
		a.histPos = 0
		if k.Alt {
			a.deleteWordBefore()
			break
		}
		if a.cursor > 0 {
			a.input = slices.Delete(a.input, a.cursor-1, a.cursor)
			a.cursor--
		}
	case tea.KeyPgUp:
		a.Screen.Scroll += max(a.height/2, 1)
	case tea.KeyPgDown:
		a.Screen.Scroll = max(a.Screen.Scroll-max(a.height/2, 1), 0)
	case tea.KeySpace:
		a.histPos = 0
		a.insertRunes(' ')
	case tea.KeyRunes:
		a.histPos = 0
		runes := k.Runes
		if k.Paste { // a paste keeps its lines: CRLF and CR are one newline each, and every other control is still dropped
			runes = []rune(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(runes)))
		}
		var clean []rune
		for _, r := range runes {
			if k.Paste && r == '\n' {
				clean = append(clean, r)
				continue
			}
			if !hiddenRune(r) && r != utf8.RuneError && r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f) {
				clean = append(clean, r)
			}
		}
		a.insertRunes(clean...)
	}
	return a, nil
}

// Frame is the screen: the view above the composer, which soft-wraps long lines and windows vertically around the cursor.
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
			e.typing = len(a.input) > 0 && !a.Screen.Focus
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
	var body strings.Builder
	body.WriteString(a.Screen.Render(a.width, avail-len(rows)-len(paneRows)))
	for _, r := range paneRows {
		body.WriteString("\n" + r)
	}
	for _, r := range rows {
		body.WriteString("\n" + r)
	}
	return body.String() + "\n" + strings.Join(composer, "\n")
}

// maxComposerRows is the most lines the composer shows; vertically windowed around the cursor when it holds more.
const maxComposerRows = 5

// composerRows soft-wraps the composer's logical lines within a.width cells, draws "▏" at a.cursor, and windows up to
// maxComposerRows around the cursor's visual row while leaving the transcript at least one row.
func (a *App) composerRows() []string {
	a.clampCursor()
	cursorLine, cursorCol := 0, 0
	for _, r := range a.input[:a.cursor] {
		if r == '\n' {
			cursorLine++
			cursorCol = 0
		} else {
			cursorCol++
		}
	}
	lines := strings.Split(string(a.input), "\n")
	var visRows []string
	cursorVisRow := 0
	type tok struct {
		r      rune
		cursor bool
	}
	for li, s := range lines {
		rs := []rune(s)
		tokens := make([]tok, 0, len(rs)+1)
		for j, r := range rs {
			if li == cursorLine && j == cursorCol {
				tokens = append(tokens, tok{r: '▏', cursor: true})
			}
			tokens = append(tokens, tok{r: r})
		}
		if li == cursorLine && cursorCol == len(rs) {
			tokens = append(tokens, tok{r: '▏', cursor: true})
		}
		p0, pCont := "  ", "  "
		if li == 0 {
			p0 = "> "
		}
		if a.width <= 2 {
			p0, pCont = "", ""
		}
		curPrefix := p0
		curWidth := cells(curPrefix)
		var curRow []rune
		for _, tk := range tokens {
			rw := runewidth.RuneWidth(tk.r)
			if curWidth > cells(curPrefix) && curWidth+rw > a.width {
				visRows = append(visRows, curPrefix+string(curRow))
				curRow = curRow[:0]
				curPrefix = pCont
				curWidth = cells(curPrefix)
			}
			if curWidth+rw <= a.width {
				curRow = append(curRow, tk.r)
				curWidth += rw
			} else if tk.cursor && a.width >= 1 {
				if len(curRow) == 0 {
					curPrefix = ""
				}
				curRow = []rune{'▏'}
				curWidth = 1
			}
			if tk.cursor {
				cursorVisRow = len(visRows)
			}
		}
		visRows = append(visRows, curPrefix+string(curRow))
	}
	n := min(len(visRows), maxComposerRows, max(a.height-1, 1))
	first := max(len(visRows)-n, 0)
	if cursorVisRow < first {
		first = cursorVisRow
	} else if cursorVisRow >= first+n {
		first = cursorVisRow - n + 1
	}
	return visRows[first : first+n]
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
