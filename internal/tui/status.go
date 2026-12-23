package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

// Status is what the TUI's status line shows (DESIGN §10): the model and its server, a load in progress, the mode, and
// the window's fill with its reused share. Apply keeps it current from the session's events; Window may also be seeded
// from the configured main server context before any compaction event arrives.
type Status struct {
	Model  string
	Server string
	Load   string // a load in progress or a move, as model.status says it; "" once ready, or once a request goes out
	Mode   proto.Mode
	Prompt int  // the last request's prompt tokens
	Reused *int // of them, the ones the server reused from its cache; nil when it did not say
	Window int

	// What the turn has in flight, for the status line: the request's number in the turn (Turn), its phase ("reading the
	// prompt" until the first streamed token, then "writing"; "running <tool>"; "summarizing"), and its prompt's estimate
	// from request.sent. Phase is "" when nothing is in flight. Began counts each change of phase, so the terminal layer's
	// clock can tell when the current one began (App); Elapsed is that clock's reading, which nothing in the view sets.
	Turn    int
	Phase   string
	Est     int
	Began   int
	Elapsed time.Duration
	// OldConfig says the daemon runs with an older config than its file holds (ConfigMsg).
	OldConfig bool
	tools     map[string]string // tool call id to its name, for "running <tool>"
	running   []string          // the ids of the tools started and not finished, in the order they started
}

// Phases a request goes through, as the status line names them.
const (
	PhaseReading = "reading the prompt"
	PhaseWriting = "writing"
)

// phase moves to p. Began counts a change of what is in flight, not of its wording: tools running together are one
// phase from the first start to the last finish, however many are left.
func (s *Status) phase(p string) {
	if kind(p) != kind(s.Phase) {
		s.Began++
	}
	s.Phase = p
}

// kind is what a phase is for its clock: "running" for any tools, else the phase itself.
func kind(p string) string {
	if strings.HasPrefix(p, "running ") {
		return "running"
	}
	return p
}

// runningPhase names the tools still running: the one by name ("a tool" for a call the screen never saw), more by count,
// "" for none.
func (s *Status) runningPhase() string {
	switch len(s.running) {
	case 0:
		return ""
	case 1:
		if name := s.tools[s.running[0]]; name != "" {
			return "running " + name
		}
		return "running a tool"
	}
	return fmt.Sprintf("running %d tools", len(s.running))
}

// stop clears what is in flight, the turn's tool calls with it.
func (s *Status) stop() {
	s.Est, s.tools, s.running = 0, nil, nil
	s.phase("")
}

// PhaseSummarizing is the summarizer's request, outside the conversation.
const PhaseSummarizing = "summarizing"

// Apply updates the status from one of the session's events.
func (s *Status) Apply(ev proto.Event) {
	v, err := ev.Decode()
	if err != nil {
		return
	}
	switch e := v.(type) {
	case proto.SessionCreated:
		s.Model, s.Mode = e.Model, e.Mode
	case proto.ModeChanged:
		s.Mode = e.Mode
	case proto.ModelStatus:
		s.Server, s.Load = e.Server, ""
		if e.State != "ready" { // loading, or moved to another server under memory pressure
			s.Load = e.Message
		}
	case proto.UserMessage: // a new turn: its requests count from 1
		s.Turn = 0
		s.phase("")
	case proto.RequestSent: // a server is serving: what a load or a move said is over
		if e.Request == 0 { // compaction's summarizer, outside the conversation: not its model or prompt
			s.Est = 0
			s.phase(PhaseSummarizing)
			break
		}
		s.Model, s.Server, s.Load = e.Model, e.Server, ""
		s.Turn++
		s.Est = e.Prompt
		s.phase(PhaseReading)
	case proto.AssistantDelta: // the first streamed token: the server has read the prompt
		if s.Phase == PhaseReading {
			s.phase(PhaseWriting)
		}
	case proto.AssistantMessage:
		if s.Phase == PhaseReading || s.Phase == PhaseWriting {
			s.phase("")
		}
	case proto.ToolCall:
		if s.tools == nil {
			s.tools = map[string]string{}
		}
		s.tools[e.ID] = e.Name
	case proto.ToolStarted:
		s.running = append(s.running, e.ID)
		s.phase(s.runningPhase())
	case proto.ToolFinished:
		s.running = slices.DeleteFunc(s.running, func(id string) bool { return id == e.ID })
		if kind(s.Phase) == "running" {
			s.phase(s.runningPhase())
		}
	case proto.Compaction: // the summarizer's work is done, whatever it made
		if e.Window > 0 {
			s.Window = e.Window
		}
		if s.Phase == PhaseSummarizing {
			s.phase("")
		}
	case proto.ErrorEvent: // an error the loop will not retry ends what was in flight, but for a store error, which it goes on past
		if !e.Retrying && e.Class != proto.ErrorClassStore {
			s.stop()
		}
	case proto.TurnEnd, proto.DaemonHalted, proto.SessionHeld, proto.BudgetExceeded:
		s.stop()
	case proto.Usage:
		if e.Request == 0 {
			if s.Phase == PhaseSummarizing { // the summarizer answered
				s.phase("")
			}
			break
		}
		s.Server, s.Prompt, s.Reused = e.Server, e.Prompt, e.Reused
	}
}

// segments splits the status line into its leading Model @ Server label and the remaining status items.
func (s *Status) segments() (who string, rest []string) {
	w := s.Model
	if s.Server != "" {
		w += " @ " + s.Server
	}
	who = strings.TrimSpace(w)
	if s.Load != "" {
		rest = append(rest, s.Load)
	}
	if s.OldConfig {
		rest = append(rest, "daemon running with an older config")
	}
	if s.Phase != "" {
		busy := s.Phase
		if s.Phase == PhaseReading || s.Phase == PhaseWriting {
			busy = fmt.Sprintf("request %d · %s", s.Turn, s.Phase)
			if s.Est > 0 {
				busy += " · ~" + kilo(s.Est) + " prompt"
			}
		}
		if s.Elapsed >= time.Second {
			busy += " · " + clock(s.Elapsed)
		}
		rest = append(rest, busy)
	}
	if s.Mode != "" {
		rest = append(rest, string(s.Mode))
	}
	if s.Prompt > 0 {
		fill := kilo(s.Prompt)
		if s.Window > 0 {
			fill += "/" + kilo(s.Window)
		}
		if s.Reused != nil {
			fill += fmt.Sprintf(" (%.0f%% reused)", 100*float64(*s.Reused)/float64(s.Prompt))
		}
		rest = append(rest, fill)
	}
	return who, rest
}

// Line is the status on one line, its parts joined by " · ".
func (s *Status) Line() string {
	who, rest := s.segments()
	parts := append([]string{who}, rest...)
	return strings.Join(parts, " · ")
}

// Fit renders the status line within width terminal cells. On narrow widths (<80 cells), an overly long Model @ Server
// prefix is shortened before clipping mode, in-flight phase and window fill off the right edge.
func (s *Status) Fit(width int) string {
	if width <= 0 {
		return ""
	}
	full := s.Line()
	if cells(full) <= width || width >= 80 {
		return fit(full, width)
	}
	who, rest := s.segments()
	if who == "" || len(rest) == 0 {
		return fit(full, width)
	}
	const sep = " · "
	tail := strings.Join(rest, sep)
	minWho := min(cells(who), max(min(width/3, 12), 4))
	if budget := width - cells(sep) - cells(tail); budget >= minWho {
		return fit(fit(who, budget)+sep+tail, width)
	}
	capWho := min(cells(who), max(min(width/3, 16), 4))
	return fit(fit(who, capWho)+sep+tail, width)
}

// kilo writes a token count in thousands, to one decimal.
func kilo(n int) string { return fmt.Sprintf("%.1fk", float64(n)/1000) }

// clock writes an elapsed time in whole seconds: "12s", or "1m05s" from a minute.
func clock(d time.Duration) string {
	sec := int(d / time.Second)
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
}
