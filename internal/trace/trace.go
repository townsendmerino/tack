package trace

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

// Trace is the derived span tree for one session.
type Trace struct {
	Session   proto.SessionID `json:"session"`
	Workspace string          `json:"workspace,omitempty"`
	Model     string          `json:"model,omitempty"`
	TotalMS   int64           `json:"total_ms"`
	Turns     []Turn          `json:"turns"`
}

// Turn is one user prompt through its turn.end (or the end of the log if interrupted).
type Turn struct {
	Index       int              `json:"index"`
	Seq         int64            `json:"seq"`
	Prompt      string           `json:"prompt,omitempty"`
	StopReason  string           `json:"stop_reason,omitempty"`
	WallMS      int64            `json:"wall_ms"`
	Requests    []Request        `json:"requests,omitempty"`
	Compactions []CompactionSpan `json:"compactions,omitempty"`
}

// Request is one model request inside a turn, with its measured usage and the tool calls it produced.
type Request struct {
	Index       int            `json:"index"`
	Seq         int64          `json:"seq"`
	Server      string         `json:"server,omitempty"`
	ServerID    string         `json:"server_id,omitempty"`
	Prompt      int            `json:"prompt"`
	Reused      *int           `json:"reused,omitempty"`
	Prefilled   *int           `json:"prefilled,omitempty"`
	KV          *proto.KVUsage `json:"kv,omitempty"`
	Output      int            `json:"output"`
	WallMS      int            `json:"wall_ms"`
	QueueWaitMS *int           `json:"queue_wait_ms,omitempty"`
	TTFTMS      *int           `json:"ttft_ms,omitempty"`
	PrefillMS   *int           `json:"prefill_ms,omitempty"`
	DecodeMS    *int           `json:"decode_ms,omitempty"`
	DecodeTPS   *float64       `json:"decode_tps,omitempty"`
	PrefixLost  bool           `json:"prefix_lost,omitempty"`
	Tools       []ToolSpan     `json:"tools,omitempty"`
}

// ToolSpan is one tool call's permission wait and execution duration, computed from local daemon timestamps.
// Nil durations mean the corresponding events were absent (absent is not zero).
type ToolSpan struct {
	ID         string                `json:"id"`
	Name       string                `json:"name"`
	Seq        int64                 `json:"seq"`
	Outcome    string                `json:"outcome,omitempty"`
	PermWaitMS *int64                `json:"perm_wait_ms,omitempty"`
	RunMS      *int64                `json:"run_ms,omitempty"`
	Tokens     int                   `json:"tokens,omitempty"`
	Calls      int                   `json:"calls,omitempty"`
	Retrieval  *proto.RetrievalTrace `json:"retrieval,omitempty"`
	Child      *Trace                `json:"child,omitempty"`
}

// CompactionSpan records a masking or summarizing compaction during a turn.
type CompactionSpan struct {
	Seq        int64  `json:"seq"`
	Request    int    `json:"request"`
	Trigger    string `json:"trigger"`
	Prompt     int    `json:"prompt"`
	Window     int    `json:"window"`
	Masked     int    `json:"masked,omitempty"`
	Summarized int    `json:"summarized,omitempty"`
	SavedBytes int    `json:"saved_bytes,omitempty"`
}

// Build derives a Trace from id's events. children, when non-nil, maps child subagent session IDs to their event logs
// so task tool calls can attach their subagent's trace. Build performs no I/O.
func Build(id proto.SessionID, evs []proto.Event, children map[proto.SessionID][]proto.Event) Trace {
	tr := Trace{Session: id}

	// Track child traces keyed by their creation time order so task calls can attach matching subagents.
	var childQueue []Trace
	for cid, cevs := range children {
		if len(cevs) > 0 {
			childQueue = append(childQueue, Build(cid, cevs, nil))
		}
	}

	var (
		curTurn     *Turn
		turnStart   time.Time
		curReq      *Request
		sawPrompt   bool
		toolByID    = map[string]*ToolSpan{}
		permStart   = map[string]time.Time{}
		toolStart   = map[string]time.Time{}
		childCursor int
	)

	finishTurn := func(end time.Time, stop string) {
		if curTurn == nil {
			return
		}
		curTurn.StopReason = stop
		if !turnStart.IsZero() && !end.IsZero() && end.After(turnStart) {
			curTurn.WallMS = end.Sub(turnStart).Milliseconds()
		}
		tr.TotalMS += curTurn.WallMS
		tr.Turns = append(tr.Turns, *curTurn)
		curTurn = nil
		curReq = nil
		turnStart = time.Time{}
	}

	for _, ev := range evs {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch m := v.(type) {
		case proto.SessionCreated:
			tr.Workspace = m.Workspace
			tr.Model = m.Model

		case proto.UserMessage:
			if curTurn != nil {
				finishTurn(ev.Time, "interrupted")
			}
			curTurn = &Turn{
				Index:  len(tr.Turns) + 1,
				Seq:    ev.Seq,
				Prompt: firstLine(m.Content),
			}
			turnStart = ev.Time
			curReq = nil

		case proto.RequestSent:
			if curTurn == nil {
				curTurn = &Turn{Index: len(tr.Turns) + 1, Seq: ev.Seq}
				turnStart = ev.Time
			}
			curTurn.Requests = append(curTurn.Requests, Request{
				Index: m.Request,
				Seq:   ev.Seq,
			})
			curReq = &curTurn.Requests[len(curTurn.Requests)-1]

		case proto.Usage:
			if curTurn == nil {
				continue
			}
			// Find the matching request in the current turn (Request 0 is the summarizer).
			var target *Request
			for i := len(curTurn.Requests) - 1; i >= 0; i-- {
				if curTurn.Requests[i].Index == m.Request {
					target = &curTurn.Requests[i]
					break
				}
			}
			if target == nil {
				curTurn.Requests = append(curTurn.Requests, Request{Index: m.Request, Seq: ev.Seq})
				target = &curTurn.Requests[len(curTurn.Requests)-1]
				curReq = target
			}
			target.Server = m.Server
			target.ServerID = m.ServerID
			target.Prompt = m.Prompt
			target.Reused = cloneInt(m.Reused)
			target.Prefilled = cloneInt(m.Prefilled)
			if m.KV != nil {
				kvCopy := *m.KV
				target.KV = &kvCopy
			}
			target.Output = m.Output
			target.WallMS = m.WallMS
			target.QueueWaitMS = cloneInt(m.QueueWaitMS)
			target.TTFTMS = cloneInt(m.TTFTMS)
			target.PrefillMS = cloneInt(m.PrefillMS)
			target.DecodeMS = cloneInt(m.DecodeMS)
			target.DecodeTPS = cloneFloat(m.DecodeTPS)
			if m.KV != nil && m.KV.Slot > 0 && m.KV.Match < m.KV.Slot {
				target.PrefixLost = true
			} else if sawPrompt && m.Reused != nil && *m.Reused == 0 && m.Prompt > 0 {
				target.PrefixLost = true
			}
			if m.Prompt > 0 {
				sawPrompt = true
			}

		case proto.ToolCall:
			if curTurn == nil {
				continue
			}
			if curReq == nil {
				curTurn.Requests = append(curTurn.Requests, Request{Index: len(curTurn.Requests) + 1, Seq: ev.Seq})
				curReq = &curTurn.Requests[len(curTurn.Requests)-1]
			}
			curReq.Tools = append(curReq.Tools, ToolSpan{
				ID:   m.ID,
				Name: m.Name,
				Seq:  ev.Seq,
			})
			ts := &curReq.Tools[len(curReq.Tools)-1]
			toolByID[m.ID] = ts
			if m.Name == "task" && childCursor < len(childQueue) {
				ch := childQueue[childCursor]
				childCursor++
				ts.Child = &ch
			}

		case proto.PermissionRequested:
			permStart[m.ID] = ev.Time

		case proto.PermissionResolved:
			if ts, ok := toolByID[m.ID]; ok {
				if start, ok := permStart[m.ID]; ok && !start.IsZero() && !ev.Time.IsZero() {
					d := max(int64(0), ev.Time.Sub(start).Milliseconds())
					ts.PermWaitMS = &d
				}
			}

		case proto.ToolStarted:
			toolStart[m.ID] = ev.Time

		case proto.ToolFinished:
			if ts, ok := toolByID[m.ID]; ok {
				ts.Outcome = m.Outcome
				ts.Tokens = m.Tokens
				ts.Calls = m.Calls
				if m.Retrieval != nil {
					rc := *m.Retrieval
					ts.Retrieval = &rc
				}
				if m.RunMS != nil {
					d := int64(*m.RunMS)
					ts.RunMS = &d
				} else if start, ok := toolStart[m.ID]; ok && !start.IsZero() && !ev.Time.IsZero() {
					d := max(int64(0), ev.Time.Sub(start).Milliseconds())
					ts.RunMS = &d
				}
			}

		case proto.Compaction:
			if curTurn == nil {
				continue
			}
			saved := max(0, m.Before-m.After)
			curTurn.Compactions = append(curTurn.Compactions, CompactionSpan{
				Seq:        ev.Seq,
				Request:    m.Request,
				Trigger:    m.Trigger,
				Prompt:     m.Prompt,
				Window:     m.Window,
				Masked:     len(m.Masked),
				Summarized: len(m.Summarized),
				SavedBytes: saved,
			})

		case proto.TurnEnd:
			finishTurn(ev.Time, m.StopReason)
		}
	}
	if curTurn != nil {
		var lastTime time.Time
		if len(evs) > 0 {
			lastTime = evs[len(evs)-1].Time
		}
		finishTurn(lastTime, "open")
	}
	return tr
}

// FormatWaterfall writes tr as an indented human-readable text waterfall, one line per span.
func FormatWaterfall(w io.Writer, tr Trace) {
	formatTrace(w, tr, "")
}

func formatTrace(w io.Writer, tr Trace, indent string) {
	meta := tr.Model
	if tr.Workspace != "" {
		if meta != "" {
			meta = tr.Workspace + ", " + meta
		} else {
			meta = tr.Workspace
		}
	}
	if meta != "" {
		meta = " (" + meta + ")"
	}
	fmt.Fprintf(w, "%ssession %s%s · %d turns · %s\n", indent, tr.Session, meta, len(tr.Turns), fmtMS(tr.TotalMS))
	for _, t := range tr.Turns {
		prompt := t.Prompt
		if prompt != "" {
			prompt = fmt.Sprintf(" %q", prompt)
		}
		fmt.Fprintf(w, "%sturn %d [seq %d]%s · %s · %s\n", indent, t.Index, t.Seq, prompt, t.StopReason, fmtMS(t.WallMS))
		for _, c := range t.Compactions {
			fmt.Fprintf(w, "%s  compact [seq %d] %s · %d/%d tok · masked %d · summarized %d · saved %dB\n",
				indent, c.Seq, c.Trigger, c.Prompt, c.Window, c.Masked, c.Summarized, c.SavedBytes)
		}
		for _, r := range t.Requests {
			var parts []string
			if r.Server != "" {
				parts = append(parts, r.Server)
			}
			tok := fmt.Sprintf("prompt %d", r.Prompt)
			if r.Reused != nil {
				if r.Prefilled != nil {
					tok += fmt.Sprintf(" (reused %d, prefill %d)", *r.Reused, *r.Prefilled)
				} else {
					tok += fmt.Sprintf(" (reused %d)", *r.Reused)
				}
			}
			if r.PrefixLost {
				if r.KV != nil && r.KV.Slot > 0 && r.KV.Match < r.KV.Slot {
					reprefilled := r.Prompt - r.KV.Reused
					if r.Prefilled != nil {
						reprefilled = *r.Prefilled
					}
					tok += fmt.Sprintf(" [prefix lost at token %d; re-prefilled %d]", r.KV.Match, reprefilled)
				} else {
					tok += " [prefix lost]"
				}
			}
			parts = append(parts, tok)
			parts = append(parts, fmt.Sprintf("out %d", r.Output))
			if r.QueueWaitMS != nil {
				parts = append(parts, fmt.Sprintf("queue %s", fmtMS(int64(*r.QueueWaitMS))))
			}
			if r.PrefillMS != nil {
				parts = append(parts, fmt.Sprintf("prefill %s", fmtMS(int64(*r.PrefillMS))))
			}
			if r.DecodeMS != nil {
				parts = append(parts, fmt.Sprintf("decode %s", fmtMS(int64(*r.DecodeMS))))
			}
			if r.DecodeTPS != nil {
				parts = append(parts, fmt.Sprintf("%.1f tok/s", *r.DecodeTPS))
			}
			parts = append(parts, fmtMS(int64(r.WallMS)))
			label := fmt.Sprintf("req %d", r.Index)
			if r.Index == 0 {
				label = "summarize"
			}
			fmt.Fprintf(w, "%s  %s [seq %d] %s\n", indent, label, r.Seq, strings.Join(parts, " · "))
			for _, tc := range r.Tools {
				var tparts []string
				if tc.Outcome != "" {
					tparts = append(tparts, tc.Outcome)
				}
				if tc.PermWaitMS != nil {
					tparts = append(tparts, "perm "+fmtMS(*tc.PermWaitMS))
				}
				if tc.RunMS != nil {
					tparts = append(tparts, "run "+fmtMS(*tc.RunMS))
				}
				if tc.Tokens > 0 {
					tparts = append(tparts, fmt.Sprintf("%d tok", tc.Tokens))
				}
				if tc.Retrieval != nil {
					tparts = append(tparts, formatRetrieval(tc.Retrieval))
				}
				fmt.Fprintf(w, "%s    tool %s [seq %d] %s\n", indent, tc.Name, tc.Seq, strings.Join(tparts, " · "))
				if tc.Child != nil {
					formatTrace(w, *tc.Child, indent+"      ")
				}
			}
		}
	}
}

func formatRetrieval(rt *proto.RetrievalTrace) string {
	var stages []string
	add := func(name string, s *proto.RetrievalStage) {
		if s != nil {
			stages = append(stages, fmt.Sprintf("%s %.1fms (%d→%d)", name, s.WallMS, s.In, s.Out))
		}
	}
	add("lex", rt.Lexical)
	add("embed", rt.QueryEmbed)
	add("dense", rt.Dense)
	add("fuse", rt.Fusion)
	add("rerank", rt.Rerank)
	if len(stages) == 0 {
		return fmt.Sprintf("search[%s] %.1fms (%d hits)", rt.Mode, rt.TotalMS, len(rt.Hits))
	}
	return fmt.Sprintf("search[%s] %s", rt.Mode, strings.Join(stages, ", "))
}

func firstLine(blocks []proto.ContentBlock) string {
	for _, b := range blocks {
		if b.Type == "text" {
			line := strings.TrimSpace(strings.Split(b.Text, "\n")[0])
			if line != "" {
				if len(line) > 60 {
					return line[:60] + "…"
				}
				return line
			}
		}
	}
	return ""
}

func fmtMS(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.2fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
