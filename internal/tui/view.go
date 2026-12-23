package tui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"

	"github.com/townsendmerino/tack/internal/proto"
)

// View is the TUI's screen as a pure model (DESIGN §10): Apply folds in a session's events, in log order, and Render
// draws the transcript's tail above the status line. It does no I/O and keeps no clock, so a recorded event stream
// renders the same frame every time (the golden frames in testdata). The key hints on an open question are what the
// terminal layer binds; the view takes no input.
//
// Widths are counted in terminal cells (go-runewidth).
type View struct {
	Status Status
	// held is true from session.held until session.released: the guard has the session for the owner's review (/release).
	held bool
	// Scroll is how many lines the frame sits above the transcript's bottom; Render clamps it at the top.
	Scroll int
	// Focus is true when keyboard focus is in the transcript (ADR-009, K3); Selected is the focused entry index.
	Focus          bool
	Selected       int
	followSelected bool

	entries []entry
	calls   map[string]int // tool call id → its index in entries
	// stream is the open response's blocks, by delta index, drawn below the entries until assistant.message replaces
	// them or the turn ends.
	stream    []entry
	streamIdx map[int]int
	unread    map[proto.EventType]bool // the event types already noted as unreadable
	pending   *Question                // the open permission question, if any
	todos     todoState                // the session's task list, from the model's todo calls (todos.go)
	changes   changeState              // the files its edits and writes changed (changes.go)
	inspect   inspectState             // requests, window fill and composition (inspector.go)
	queued    []string                 // follow-ups queued and not yet sent or dropped, in order
}

// Question is an open permission question: the tool call's id and the seq of the permission.requested event, which
// permission/respond must name.
type Question struct {
	ID  string
	Seq int64
	// Rules is the rules allowing for the session would add, as the daemon listed them in the question: what the e key may edit.
	Rules []string
}

// Pending is the question awaiting an answer, from the events folded so far: a permission.requested with no
// permission.resolved after it and no turn.end. A replay that ends on one offers it, so a re-attached screen can answer.
func (v *View) Pending() (Question, bool) {
	if v.pending == nil {
		return Question{}, false
	}
	return *v.pending, true
}

// entry is one item of the transcript: a head paragraph and the paragraphs under it, which Render wraps.
type entry struct {
	kind  string // "user", "text", "thinking", "tool", "note"
	head  string
	lines []string

	// a tool call's or thinking block's state
	asking    *proto.PermissionRequested
	early     bool   // the question is too new to take its keys; only App, which has the clock, sets it
	typing    bool   // the composer holds draft text while unfocused on transcript, guarding answer keys
	resolved  string // the decision, for a call that asked, or that was denied without asking
	started   bool
	ran       time.Time // its tool.started event's time, zero before it
	result    string
	rawResult string
	folded    bool
	expanded  bool
}

// Apply folds one event into the view.
func (v *View) Apply(ev proto.Event) {
	v.Status.Apply(ev)
	p, err := ev.Decode()
	if err != nil { // a newer daemon's event, or a version skew: noted once per type
		if !v.unread[ev.Type] {
			if v.unread == nil {
				v.unread = map[proto.EventType]bool{}
			}
			v.unread[ev.Type] = true
			v.note("! unreadable event " + string(ev.Type) + ": " + err.Error())
		}
		return
	}
	if v.calls == nil {
		v.calls = map[string]int{}
	}
	v.inspect.apply(p)
	switch e := p.(type) {
	case proto.SessionCreated:
		if e.Parent != "" {
			v.note("↳ a helper of " + string(e.Parent) + ", in " + string(e.Mode) + " mode")
		}
	case proto.UserMessage:
		v.endStream()
		var b strings.Builder
		for _, c := range e.Content {
			b.WriteString(c.Text)
		}
		v.entries = append(v.entries, entry{kind: "user", head: "> " + b.String()})
	case proto.AssistantDelta:
		if v.streamIdx == nil {
			v.streamIdx = map[int]int{}
		}
		i, ok := v.streamIdx[e.Index]
		if !ok {
			i = len(v.stream)
			v.streamIdx[e.Index] = i
			v.stream = append(v.stream, entry{kind: e.Kind})
		}
		v.stream[i].head += e.Text
	case proto.AssistantMessage:
		v.endStream()
		for _, b := range e.Content {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					v.entries = append(v.entries, entry{kind: "text", head: b.Text})
				}
			case "thinking", "redacted_thinking":
				v.entries = append(v.entries, entry{
					kind:      "thinking",
					head:      fmt.Sprintf("· thought (%d chars)", utf8.RuneCountInString(b.Thinking)),
					rawResult: b.Thinking,
				})
			}
		}
	case proto.ToolCall:
		v.todos.call(e)
		v.changes.call(e)
		v.calls[e.ID] = len(v.entries)
		v.entries = append(v.entries, entry{kind: "tool", head: "● " + e.Name + callArg(e.Input)})
	case proto.PermissionRequested:
		if t := v.call(e.ID); t != nil {
			q := e
			t.asking = &q
			v.pending = &Question{ID: e.ID, Seq: ev.Seq, Rules: e.Rules}
		}
	case proto.PermissionResolved:
		if v.pending != nil && v.pending.ID == e.ID {
			v.pending = nil
		}
		if t := v.call(e.ID); t != nil {
			asked := t.asking != nil
			t.asking = nil
			switch {
			case e.Decision == proto.DecisionDeny:
				t.resolved = "✗ denied by " + e.By
				if len(e.Reasons) > 0 {
					t.resolved += ": " + strings.Join(e.Reasons, "; ")
				}
			case asked:
				t.resolved = "✓ allowed by " + e.By
				if e.Scope == "session" {
					t.resolved += " for the session"
					if e.RuleAdded != "" {
						t.resolved += " (" + e.RuleAdded + ")"
					}
				}
			}
		}
	case proto.ToolStarted:
		if t := v.call(e.ID); t != nil {
			t.started, t.ran = true, ev.Time
		}
	case proto.ToolFinished:
		v.todos.finished(e)
		v.changes.finished(e)
		if t := v.call(e.ID); t != nil {
			t.result = resultLine(e)
			t.rawResult = e.Result
			// A call started before a crash (unknown) ended when recovery wrote it off, not when it stopped running.
			if d := ev.Time.Sub(t.ran); !t.ran.IsZero() && e.Outcome != proto.OutcomeUnknown && d >= 100*time.Millisecond {
				t.result += " · " + ranFor(d)
			}
		}
	case proto.Checkpoint:
		v.changes.checkpoint(e)
		if t := v.call(e.ID); t != nil && e.Unavailable != "" {
			t.lines = append(t.lines, "! can't be rewound: "+e.Unavailable)
		}
	case proto.Rewind:
		v.note(fmt.Sprintf("↺ rewound %d paths to the checkpoint at %d", e.Changed, e.To))
	case proto.SessionHeld:
		v.held = true
		v.note("— this session is held for the owner's review: the guard counted these commands —")
		for _, c := range e.Commands {
			v.note("    " + strconv.QuoteToASCII(c)) // every control, escape, bidi and non-ASCII rune is spelled out, so nothing hides or spoofs what the owner reviews
		}
		v.note("— nothing more runs until you type /release —")
	case proto.SessionReleased:
		v.held = false
		v.note("· hold lifted")
	case proto.ModeChanged:
		s := "· mode is now " + string(e.Mode)
		if e.By == "system" {
			s += " (the change could not be applied, so the session stays as it was)"
		}
		v.note(s)
	case proto.RepoTrusted:
		v.note("— you trust this repository: its " + strings.Join(e.Trusted, ", ") + " is applied —")
	case proto.Compaction:
		s := fmt.Sprintf("— compacted at %s/%s: %d results masked", kilo(e.Prompt), kilo(e.Window), len(e.Masked))
		if len(e.Summarized) > 0 {
			s += fmt.Sprintf(", %d events summarized", len(e.Summarized))
		}
		v.note(s + " —")
	case proto.ErrorEvent:
		s := "! " + e.Class + " error: " + e.Message
		if e.Retrying {
			s += " (retrying)"
		}
		v.note(s)
	case proto.UserSteer:
		v.note("↳ steered: " + contentText(e.Content))
	case proto.FollowupQueued:
		if !slices.Contains(v.queued, e.ID) {
			v.queued = append(v.queued, e.ID)
		}
		if e.Waiting {
			v.note("⧗ waiting " + e.ID + ": " + contentText(e.Content) + " (it starts only when you send it: /send " + e.ID + ", or /drop " + e.ID + ")")
		} else {
			v.note("⧗ queued " + e.ID + ": " + contentText(e.Content) + " (starts after this turn if it ends normally; otherwise it waits for /send " + e.ID + ")")
		}
	case proto.FollowupResolved:
		v.queued = slices.DeleteFunc(v.queued, func(id string) bool { return id == e.ID })
		if e.Action == proto.FollowupDrop {
			v.note("· dropped " + e.ID)
		}
	case proto.Preflight:
		switch e.Outcome {
		case proto.PreflightEnvironment:
			v.note("! preflight: " + e.Command + " failed, and not because of the code: " + e.Reason + "; the model was not started")
		case proto.PreflightFailed:
			v.note("· preflight: " + e.Command + ": the workspace does not build; the model starts with it as it is")
		}
	case proto.BudgetWarning:
		v.note(fmt.Sprintf("· the %s budget is nearly used (%g of %g); the model was told", strings.ReplaceAll(e.Budget, "_", " "), e.Value, e.Limit))
	case proto.BudgetExceeded:
		v.note(fmt.Sprintf("! the %s budget tripped: %g of %g", strings.ReplaceAll(e.Budget, "_", " "), e.Value, e.Limit))
	case proto.DaemonHalted:
		s := "■ halted by " + e.Trigger
		if e.Reason != "" {
			s += ": " + e.Reason
		}
		v.note(s)
	case proto.DaemonHaltRefused:
		v.note(fmt.Sprintf("! the halt killed nothing (%d processes): %s", len(e.Processes), e.Reason))
	case proto.TurnEnd:
		v.pending = nil // a turn that ended has no question waiting
		v.endStream()
		switch e.StopReason {
		case proto.StopEndTurn, proto.StopDone, proto.StopHalted: // a halt said so already, in daemon.halted
		default:
			v.note("· the turn ended: " + strings.ReplaceAll(e.StopReason, "_", " "))
		}
		if e.StopReason != proto.StopEndTurn && e.StopReason != proto.StopDone && len(v.queued) > 0 {
			v.note("⧗ waiting: " + strings.Join(v.queued, ", ") + " (they start only when you send them: /send <id>, or /drop <id>)")
		}
	}
}

func (v *View) call(id string) *entry {
	if i, ok := v.calls[id]; ok {
		return &v.entries[i]
	}
	return nil
}

func (v *View) note(s string) { v.entries = append(v.entries, entry{kind: "note", head: s}) }

// endStream drops the open response's streamed blocks: assistant.message replaces them, and a turn that ended or a new
// message abandons them.
func (v *View) endStream() { v.stream, v.streamIdx = nil, nil }

// callArg is the argument a call is best known by: its command, path, query, pattern, prompt or symbol, else its input
// as JSON.
func callArg(in json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(in, &m) != nil || len(m) == 0 {
		return ""
	}
	for _, k := range []string{"command", "path", "query", "pattern", "prompt", "symbol"} {
		if s, ok := m[k].(string); ok {
			return " " + s
		}
	}
	return " " + string(in)
}

// resultLine is a finished call's result on one line: its outcome unless ok, its first line, and how many more.
func resultLine(e proto.ToolFinished) string {
	first, rest, _ := strings.Cut(strings.TrimRight(e.Result, "\n"), "\n")
	s := first
	if e.Outcome != proto.OutcomeOK { // the model is told "error: …"; the outcome says it here
		s = e.Outcome + ": " + strings.TrimPrefix(first, "error: ")
	}
	if rest != "" {
		s += fmt.Sprintf(" (+%d lines)", strings.Count(rest, "\n")+1)
	}
	if e.Truncated {
		s += " · full output kept"
	}
	if e.Tokens > 0 {
		s += " · " + kilo(e.Tokens) + " tokens"
	}
	return s
}

// paragraphs is the entry's text, one paragraph per line of it, each with the indent it is drawn at.
func (e *entry) paragraphs(selected bool) [][2]string {
	var out [][2]string
	add := func(indent, s string) {
		for l := range strings.SplitSeq(strings.TrimRight(s, "\n"), "\n") {
			out = append(out, [2]string{indent, l})
		}
	}
	head := e.head
	if selected {
		head = "▶ " + head
	}
	if e.folded && e.kind != "thinking" {
		add("", head+" … (folded)")
		return out
	}
	add("", head)
	for _, l := range e.lines {
		add("  ", l)
	}
	if e.kind == "thinking" {
		if e.expanded && strings.TrimSpace(e.rawResult) != "" {
			add("  ", e.rawResult)
		}
		return out
	}
	if e.kind != "tool" {
		return out
	}
	if q := e.asking; q != nil {
		if q.Command != "" {
			add("  ", "? run: "+q.Command)
			for _, p := range q.Parsed {
				add("    ", p)
			}
		} else {
			add("  ", "? allow "+q.Tool+" in "+string(q.Mode)+" mode")
		}
		for _, r := range q.Reasons {
			add("    ", "- "+r)
		}
		hint := "[a]llow once  [s] for the session  [d]eny"
		if len(q.Rules) > 0 {
			hint += "  [e]dit rule"
		}
		if e.early {
			hint = "(the answer keys work in a moment)"
		} else if e.typing {
			keys := "a/s/d"
			if len(q.Rules) > 0 {
				keys = "a/s/d/e"
			}
			hint = "(clear input or Tab to transcript to answer [" + keys + "])"
		}
		add("  ", hint)
	}
	if e.resolved != "" {
		add("  ", e.resolved)
	}
	switch {
	case e.expanded && e.rawResult != "":
		add("  ", "⎿ "+e.result)
		add("    ", e.rawResult)
	case e.result != "":
		add("  ", "⎿ "+e.result)
	case e.started:
		add("  ", "⎿ running")
	}
	return out
}

// wrapped is the entry wrapped to width, with a blank line before a user message that is not the first entry.
func (e *entry) wrapped(width int, first, selected bool) []string {
	var lines []string
	if e.kind == "user" && !first {
		lines = append(lines, "")
	}
	for _, p := range e.paragraphs(selected) {
		lines = append(lines, wrap(p[1], p[0], width)...)
	}
	return lines
}

// emptyTranscriptHint is shown on a fresh session before any transcript entries or streamed deltas exist.
const emptyTranscriptHint = "· type a prompt · @ files · /help commands · Shift+Tab mode"

// Render draws a frame of exactly height lines joined by newlines, none wider than width cells: the transcript's tail,
// Scroll lines up, then a rule and the status line (the status line alone below a height of 3).
func (v *View) Render(width, height int) string {
	if width < 1 || height < 1 {
		return ""
	}
	room := height - 2
	if height < 3 {
		room = height - 1
	}
	// Wrap from the bottom up, extending through v.Selected when transcript navigation moved selection.
	need := room + max(v.Scroll, 0)
	var tail []string // bottom line first
	push := func(e *entry, first, selected bool) {
		ls := e.wrapped(width, first, selected)
		for _, l := range slices.Backward(ls) {
			tail = append(tail, l)
		}
	}
	if len(v.entries) == 0 && len(v.stream) == 0 && room > 0 {
		ls := wrap(emptyTranscriptHint, "", width)
		for _, l := range slices.Backward(ls) {
			tail = append(tail, l)
		}
	}
	follow := v.Focus && v.followSelected && v.Selected >= 0 && v.Selected < len(v.entries) && room > 0
	selBottom, selHead := -1, -1
	for i := len(v.stream) - 1; i >= 0 && (len(tail) < need || follow); i-- {
		push(&v.stream[i], false, false)
	}
	for i := len(v.entries) - 1; i >= 0 && (len(tail) < need || (follow && i >= v.Selected)); i-- {
		selected := v.Focus && i == v.Selected
		if follow && i == v.Selected {
			e := &v.entries[i]
			first := i == 0
			ls := e.wrapped(width, first, true)
			selBottom = len(tail)
			headIdx := 0
			if e.kind == "user" && !first && len(ls) > 1 {
				headIdx = 1
			}
			selHead = selBottom + len(ls) - 1 - headIdx
			for _, l := range slices.Backward(ls) {
				tail = append(tail, l)
			}
			if upNeed := selHead + 1; upNeed > need {
				need = upNeed
			}
			continue
		}
		push(&v.entries[i], i == 0, selected)
	}
	if follow && selHead >= 0 {
		cur := max(v.Scroll, 0)
		if selHead > cur+room-1 {
			cur = selHead - room + 1
		} else if selBottom < cur {
			if selHead-selBottom >= room {
				cur = max(selHead-room+1, 0)
			} else {
				cur = selBottom
			}
		}
		v.Scroll = min(max(cur, 0), max(len(tail)-room, 0))
		v.followSelected = false
	}
	scroll := min(max(v.Scroll, 0), max(len(tail)-room, 0))
	frame := make([]string, 0, height)
	for len(frame) < room-(min(len(tail), scroll+room)-scroll) {
		frame = append(frame, "")
	}
	for i := min(len(tail), scroll+room) - 1; i >= scroll; i-- {
		frame = append(frame, tail[i])
	}
	if height >= 3 {
		frame = append(frame, strings.Repeat("─", width))
	}
	frame = append(frame, v.Status.Fit(width))
	return strings.Join(frame, "\n")
}

// cells is s's width in terminal cells: a wide rune counts two and a combining mark none.
func cells(s string) int { return runewidth.StringWidth(s) }

// wrap breaks one paragraph into lines of at most width cells at whitespace while preserving interior spacing,
// leading indentation and unified-diff leading indentation (+   / -   ). No returned line ends in a space.
func wrap(s, indent string, width int) []string {
	s = strings.TrimRight(visible(strings.ReplaceAll(s, "\t", "    ")), " ")
	body := strings.TrimLeftFunc(s, unicode.IsSpace)
	if body == "" {
		return []string{""}
	}
	firstIndent := indent + s[:len(s)-len(body)]
	contIndent := firstIndent
	if (body[0] == '+' || body[0] == '-') && len(body) > 1 && body[1] == ' ' {
		rest := strings.TrimLeft(body[1:], " ")
		if rest != "" && len(body)-1-len(rest) >= 2 {
			spaces := body[1 : len(body)-len(rest)]
			if cand := firstIndent + body[:1] + spaces; cells(cand) < width {
				contIndent = firstIndent + " " + spaces
				firstIndent = cand
				body = rest
			}
		}
	}
	if cells(firstIndent) >= width {
		firstIndent = ""
	}
	if cells(contIndent) >= width {
		contIndent = ""
	}
	type seg struct{ sp, word string }
	var segs []seg
	for rem := body; rem != ""; {
		sp := ""
		if len(segs) > 0 {
			j := strings.IndexFunc(rem, func(r rune) bool { return !unicode.IsSpace(r) })
			if j < 0 {
				break
			}
			sp, rem = rem[:j], rem[j:]
		}
		i := strings.IndexFunc(rem, unicode.IsSpace)
		if i < 0 {
			segs = append(segs, seg{sp: sp, word: rem})
			break
		}
		segs = append(segs, seg{sp: sp, word: rem[:i]})
		rem = rem[i:]
	}
	var out []string
	var line []rune
	lw := 0
	curIndent := firstIndent
	avail := width - cells(curIndent)
	flush := func() {
		out = append(out, strings.TrimRight(curIndent+string(line), " "))
		line, lw = line[:0], 0
		curIndent = contIndent
		avail = width - cells(curIndent)
	}
	for _, sg := range segs {
		r := []rune(sg.word)
		spCells := cells(sg.sp)
		if lw > 0 && lw+spCells+cells(sg.word) > avail {
			flush()
		}
		if lw > 0 {
			line = append(line, []rune(sg.sp)...)
			lw += spCells
		}
		for lw+cells(string(r)) > avail {
			n := 0
			for n < len(r) && lw+cells(string(r[:n+1])) <= avail {
				n++
			}
			if n == 0 && lw > 0 {
				flush()
				continue
			}
			if n == 0 {
				n = 1
			}
			line = append(line, r[:n]...)
			r = r[n:]
			flush()
		}
		line = append(line, r...)
		lw += cells(string(r))
	}
	if len(line) > 0 {
		flush()
	}
	return out
}

// fit cuts s to width cells, marking a cut with an ellipsis, with no trailing space; controls are made visible first.
func fit(s string, width int) string {
	s = strings.TrimRight(visible(strings.ReplaceAll(s, "\t", " ")), " ")
	if cells(s) <= width {
		return s
	}
	if width <= 1 {
		return runewidth.Truncate(s, width, "")
	}
	return strings.TrimRight(runewidth.Truncate(s, width-1, ""), " ") + "…"
}

// visible makes every control character in s a visible one, one cell each, so text from the model, a tool or a file
// cannot drive the terminal (an OSC 52 clipboard write, a screen clear, a colour): ESC is ␛, another C0 control its
// Unicode Control Pictures symbol (␀…␟), DEL ␡, and a C1 control (U+0080–U+009F, which a terminal may read as ESC
// and a letter) or a byte that is not UTF-8 is . Newlines are the caller's: wrap splits on them first, and fit's input
// is one line. Every string Render draws passes through here, in wrap or fit.
func visible(s string) string {
	clean := true
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f || r == utf8.RuneError || hiddenRune(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for _, r := range s { // ranging over a string yields RuneError for each byte that is not UTF-8
		switch {
		case r < 0x20:
			b.WriteRune(0x2400 + r)
		case r == 0x7f:
			b.WriteRune('␡')
		case r >= 0x80 && r <= 0x9f, hiddenRune(r):
			b.WriteRune(utf8.RuneError)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// hiddenRune reports whether r is a bidi override or isolate (U+202A–202E, U+2066–2069) or a zero-width rune
// (U+200B–200F, U+FEFF): each can reorder or hide text on screen, so visible draws it as U+FFFD.
func hiddenRune(r rune) bool {
	return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 || r >= 0x200B && r <= 0x200F || r == 0xFEFF
}

// contentText is the text of content blocks, joined.
func contentText(c []proto.ContentBlock) string {
	var b strings.Builder
	for _, x := range c {
		b.WriteString(x.Text)
	}
	return b.String()
}

// ranFor writes how long a tool ran: to a tenth of a second under 10 s, then as the status line's clock does.
func ranFor(d time.Duration) string {
	if d < 10*time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return clock(d)
}
