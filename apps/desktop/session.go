package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/townsendmerino/tack/internal/proto"
)

// Transcript windowing bounds: at most DefaultMountTail items are mounted initially in FluidUI's MessageScroller, so
// even a 2,000-block session renders at ~110 FPS (< 5 ms CPU draw) and < 340 MB Metal footprint, while older turns
// prepend on demand in PageStep chunks anchored to the reader's position.
const (
	DefaultMountTail  = 42
	PageStep          = 30
	ApprovalGuardWait = time.Second // ADR-009: ignore single-key a/s/d/e for the first second on screen
)

type BlockKind string

const (
	BlockUser      BlockKind = "user"
	BlockReasoning BlockKind = "reasoning"
	BlockWorkGroup BlockKind = "workgroup"
	BlockDiff      BlockKind = "diff"
	BlockApproval  BlockKind = "approval"
	BlockTool      BlockKind = "tool"
	BlockAssistant BlockKind = "assistant"
	BlockNotice    BlockKind = "notice"
)

type ToolStep struct {
	ID      string
	Name    string
	Summary string
	Input   string
	Output  string
	Outcome string // "", "ok", "error", "denied", "cancelled"
	RunMS   *int
}

type TranscriptItem struct {
	Key       string
	Kind      BlockKind
	Title     string
	Text      string
	Path      string
	OldText   string
	NewText   string
	Steps     []ToolStep
	Tool      ToolStep
	Approval  *ApprovalState
	Streaming bool
}

type ApprovalState struct {
	CallID   string
	Seq      int64
	Tool     string
	Command  string
	Path     string
	OldText  string
	NewText  string
	HasDiff  bool
	Reasons  []string
	Rules    []string
	AskedAt  time.Time
	Decision string // "", "allow", "deny"
	Scope    string
	By       string
}

type FileChange struct {
	Path  string
	Edits int
	New   bool
}

type TodoEntry struct {
	Text   string
	Status string // pending, in_progress, done
}

type QueuedFollowup struct {
	ID      string
	Text    string
	Waiting bool
}

// SessionFold is a pure, deterministic fold of a session's event stream (DESIGN principle 4: the log is the truth).
type SessionFold struct {
	ID        proto.SessionID
	Title     string
	Workspace string
	Model     string
	Server    string
	LoadNote  string
	Mode      proto.Mode

	WindowMax    int
	PromptTokens int
	ReusedTokens *int
	OutputTokens int
	WallMS       int
	Requests     int
	ToolCalls    int
	Compactions  int
	Ledger       map[string]int
	Interp       *proto.InterpSummary

	TurnReq    int
	Phase      string
	PhaseEst   int
	PhaseSince time.Time
	Running    bool
	Held       bool
	HeldReason string
	Halted     bool
	OldConfig  bool
	StopReason string

	StreamThinking strings.Builder
	StreamText     strings.Builder

	Followups []QueuedFollowup
	Changes   []FileChange
	Todos     []TodoEntry

	events      []proto.Event
	changeTools map[string]string
	changeFiles map[string][]proto.FileImage
	changeBy    map[string]*FileChange
	changeOrder []string
	pendingTodo map[string][]TodoEntry
	runningIDs  []string
	toolNames   map[string]string
	askedTimes  map[int64]time.Time
}

func NewSessionFold(id proto.SessionID, defaultWindow int) *SessionFold {
	if defaultWindow <= 0 {
		defaultWindow = 16384
	}
	return &SessionFold{
		ID:          id,
		Title:       "New session",
		Mode:        proto.ModePlan,
		WindowMax:   defaultWindow,
		changeTools: map[string]string{},
		changeFiles: map[string][]proto.FileImage{},
		changeBy:    map[string]*FileChange{},
		pendingTodo: map[string][]TodoEntry{},
		toolNames:   map[string]string{},
		askedTimes:  map[int64]time.Time{},
	}
}

func (f *SessionFold) setPhase(p string, now time.Time) {
	if phaseKind(p) != phaseKind(f.Phase) {
		f.PhaseSince = now
	}
	f.Phase = p
}

func phaseKind(p string) string {
	if strings.HasPrefix(p, "running ") {
		return "running"
	}
	return p
}

func (f *SessionFold) runningPhase() string {
	switch len(f.runningIDs) {
	case 0:
		return ""
	case 1:
		if name := f.toolNames[f.runningIDs[0]]; name != "" {
			return "running " + name
		}
		return "running a tool"
	default:
		return fmt.Sprintf("running %d tools", len(f.runningIDs))
	}
}

// Apply folds one live or replayed event into SessionFold. live indicates an event arriving after initial subscribe
// replay, so permission.requested stamps time.Now() for ADR-009's 1-second keyboard guard.
func (f *SessionFold) Apply(ev proto.Event, live bool) {
	if ev.Seq > 0 {
		f.events = append(f.events, ev)
	}
	now := time.Now()
	v, err := ev.Decode()
	if err != nil {
		return
	}

	switch e := v.(type) {
	case proto.SessionCreated:
		f.Workspace = e.Workspace
		if e.Model != "" {
			f.Model = e.Model
		}
		if e.Mode != "" {
			f.Mode = e.Mode
		}
	case proto.ModeChanged:
		f.Mode = e.Mode
	case proto.ModelStatus:
		f.Server = e.Server
		if e.State == "ready" {
			f.LoadNote = ""
		} else {
			f.LoadNote = e.Message
		}
	case proto.UserMessage:
		f.Running = true
		f.StopReason = ""
		f.TurnReq = 0
		f.StreamThinking.Reset()
		f.StreamText.Reset()
		f.setPhase("", now)
		txt := joinContentBlocks(e.Content)
		if f.Title == "New session" && txt != "" {
			first, _, _ := strings.Cut(txt, "\n")
			f.Title = first
		}
	case proto.FollowupQueued:
		q := QueuedFollowup{ID: e.ID, Text: joinContentBlocks(e.Content), Waiting: e.Waiting}
		if e.At != nil && *e.At >= 0 && *e.At <= len(f.Followups) {
			f.Followups = slices.Insert(f.Followups, *e.At, q)
		} else {
			f.Followups = append(f.Followups, q)
		}
	case proto.FollowupResolved:
		f.Followups = slices.DeleteFunc(f.Followups, func(q QueuedFollowup) bool { return q.ID == e.ID })
	case proto.ContextAssembled:
		f.Ledger = e.Tokens
		if e.Total > 0 {
			f.PromptTokens = e.Total
		}
	case proto.RequestSent:
		if e.Request == 0 {
			f.PhaseEst = 0
			f.setPhase("summarizing", now)
			break
		}
		if e.Model != "" {
			f.Model = e.Model
		}
		if e.Server != "" {
			f.Server = e.Server
		}
		f.LoadNote = ""
		f.TurnReq++
		f.PhaseEst = e.Prompt
		f.StreamThinking.Reset()
		f.StreamText.Reset()
		f.setPhase("reading the prompt", now)
	case proto.AssistantDelta:
		if f.Phase == "reading the prompt" {
			f.setPhase("writing", now)
		}
		switch e.Kind {
		case "thinking":
			f.StreamThinking.WriteString(e.Text)
		case "text":
			f.StreamText.WriteString(e.Text)
		}
	case proto.AssistantMessage:
		f.StreamThinking.Reset()
		f.StreamText.Reset()
		if f.Phase == "reading the prompt" || f.Phase == "writing" {
			f.setPhase("", now)
		}
	case proto.ToolCall:
		f.ToolCalls++
		f.toolNames[e.ID] = e.Name
		if e.Name == "edit" || e.Name == "write" {
			f.changeTools[e.ID] = e.Name
		}
		if e.Name == "todo" {
			var in struct {
				Items []struct {
					Text   string `json:"text"`
					Status string `json:"status"`
				} `json:"items"`
			}
			if json.Unmarshal(e.Input, &in) == nil {
				items := make([]TodoEntry, 0, len(in.Items))
				for _, it := range in.Items {
					items = append(items, TodoEntry{Text: it.Text, Status: it.Status})
				}
				f.pendingTodo[e.ID] = items
			}
		}
	case proto.Checkpoint:
		if _, ok := f.changeTools[e.ID]; ok && len(e.Files) > 0 {
			f.changeFiles[e.ID] = e.Files
		}
	case proto.PermissionRequested:
		if live {
			f.askedTimes[ev.Seq] = now
		} else {
			f.askedTimes[ev.Seq] = ev.Time
		}
	case proto.ToolStarted:
		f.runningIDs = append(f.runningIDs, e.ID)
		f.setPhase(f.runningPhase(), now)
	case proto.ToolFinished:
		f.runningIDs = slices.DeleteFunc(f.runningIDs, func(id string) bool { return id == e.ID })
		if phaseKind(f.Phase) == "running" {
			f.setPhase(f.runningPhase(), now)
		}
		if _, ok := f.changeTools[e.ID]; ok {
			files := f.changeFiles[e.ID]
			delete(f.changeTools, e.ID)
			delete(f.changeFiles, e.ID)
			if e.Outcome == proto.OutcomeOK {
				for _, fi := range files {
					c := f.changeBy[fi.Path]
					if c == nil {
						c = &FileChange{Path: fi.Path, New: fi.Absent}
						f.changeBy[fi.Path] = c
						f.changeOrder = append(f.changeOrder, fi.Path)
					}
					c.Edits++
				}
				f.Changes = f.Changes[:0]
				for _, p := range f.changeOrder {
					f.Changes = append(f.Changes, *f.changeBy[p])
				}
			}
		}
		if items, ok := f.pendingTodo[e.ID]; ok {
			delete(f.pendingTodo, e.ID)
			if e.Outcome == proto.OutcomeOK {
				f.Todos = items
			}
		}
	case proto.Usage:
		if e.Request == 0 {
			if f.Phase == "summarizing" {
				f.setPhase("", now)
			}
			break
		}
		f.Requests++
		f.OutputTokens += e.Output
		f.WallMS += e.WallMS
		f.Server = e.Server
		f.PromptTokens = e.Prompt
		if e.Prompt > f.WindowMax {
			for f.WindowMax < e.Prompt && f.WindowMax < 262144 {
				f.WindowMax *= 2
			}
		}
		f.ReusedTokens = e.Reused
		f.Interp = e.Interp
	case proto.Compaction:
		f.Compactions++
		if e.Window > 0 {
			f.WindowMax = e.Window
		}
		if f.Phase == "summarizing" {
			f.setPhase("", now)
		}
	case proto.SessionHeld:
		f.Held = true
		f.Running = false
		f.setPhase("", now)
	case proto.SessionReleased:
		f.Held = false
		f.HeldReason = ""
	case proto.DaemonHalted:
		f.Halted = true
		f.Running = false
		f.setPhase("", now)
	case proto.ErrorEvent:
		if !e.Retrying && e.Class != proto.ErrorClassStore {
			f.setPhase("", now)
		}
	case proto.TurnEnd:
		f.Running = false
		f.StopReason = e.StopReason
		f.StreamThinking.Reset()
		f.StreamText.Reset()
		f.runningIDs = nil
		f.setPhase("", now)
	}
}

// Items builds the logical list of transcript blocks from the persisted events plus any live in-flight streaming tail.
func (f *SessionFold) Items() []TranscriptItem {
	type callRec struct {
		seq      int64
		id       string
		name     string
		input    json.RawMessage
		outcome  string
		result   string
		runMS    *int
		ask      *proto.PermissionRequested
		askSeq   int64
		decision string
		scope    string
		by       string
	}

	byID := map[string]*callRec{}
	for _, ev := range f.events {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.ToolCall:
			byID[p.ID] = &callRec{seq: ev.Seq, id: p.ID, name: p.Name, input: p.Input}
		case proto.PermissionRequested:
			if c := byID[p.ID]; c != nil {
				cp := p
				c.ask = &cp
				c.askSeq = ev.Seq
			}
		case proto.PermissionResolved:
			if c := byID[p.ID]; c != nil {
				c.decision = p.Decision
				c.scope = p.Scope
				c.by = p.By
			}
		case proto.ToolFinished:
			if c := byID[p.ID]; c != nil {
				c.outcome = p.Outcome
				c.result = p.Result
				c.runMS = p.RunMS
			}
		}
	}

	var items []TranscriptItem
	var explore []*callRec

	flushExplore := func() {
		if len(explore) == 0 {
			return
		}
		steps := make([]ToolStep, 0, len(explore))
		for _, c := range explore {
			steps = append(steps, ToolStep{
				ID:      c.id,
				Name:    c.name,
				Summary: summarizeInput(c.name, c.input, c.runMS),
				Input:   indentJSON(c.input),
				Output:  c.result,
				Outcome: c.outcome,
				RunMS:   c.runMS,
			})
		}
		if len(steps) == 1 {
			items = append(items, TranscriptItem{
				Key:  fmt.Sprintf("tool-%s", steps[0].ID),
				Kind: BlockTool,
				Tool: steps[0],
			})
			explore = nil
			return
		}
		items = append(items, TranscriptItem{
			Key:   fmt.Sprintf("wg-%d", explore[0].seq),
			Kind:  BlockWorkGroup,
			Title: fmt.Sprintf("Explored %d steps (%s)", len(steps), summarizeStepNames(steps)),
			Steps: steps,
		})
		explore = nil
	}

	for _, ev := range f.events {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.UserMessage:
			flushExplore()
			items = append(items, TranscriptItem{
				Key:  fmt.Sprintf("user-%d", ev.Seq),
				Kind: BlockUser,
				Text: joinContentBlocks(p.Content),
			})
		case proto.UserSteer:
			flushExplore()
			items = append(items, TranscriptItem{
				Key:   fmt.Sprintf("steer-%d", ev.Seq),
				Kind:  BlockUser,
				Title: "steer",
				Text:  joinContentBlocks(p.Content),
			})
		case proto.AssistantMessage:
			for bi, b := range p.Content {
				switch b.Type {
				case "thinking":
					flushExplore()
					if strings.TrimSpace(b.Thinking) != "" {
						items = append(items, TranscriptItem{
							Key:  fmt.Sprintf("think-%d-%d", ev.Seq, bi),
							Kind: BlockReasoning,
							Text: b.Thinking,
						})
					}
				case "text":
					flushExplore()
					if strings.TrimSpace(b.Text) != "" {
						items = append(items, TranscriptItem{
							Key:  fmt.Sprintf("asst-%d-%d", ev.Seq, bi),
							Kind: BlockAssistant,
							Text: b.Text,
						})
					}
				}
			}
		case proto.ToolCall:
			c := byID[p.ID]
			if c == nil {
				continue
			}
			if isExploreToolName(c.name) && c.ask == nil {
				explore = append(explore, c)
				continue
			}
			flushExplore()
			fcPath, fcSum, fcOld, fcNew, fcOK := extractFileChangePreview(c.name, c.input)
			if c.ask != nil {
				cmd := c.ask.Command
				if cmd == "" && fcOK {
					cmd = fcSum
				} else if cmd == "" {
					cmd = indentJSON(c.input)
				}
				items = append(items, TranscriptItem{
					Key:  fmt.Sprintf("appr-%d", c.askSeq),
					Kind: BlockApproval,
					Approval: &ApprovalState{
						CallID:   c.id,
						Seq:      c.askSeq,
						Tool:     c.name,
						Command:  cmd,
						Path:     fcPath,
						OldText:  fcOld,
						NewText:  fcNew,
						HasDiff:  fcOK,
						Reasons:  c.ask.Reasons,
						Rules:    c.ask.Rules,
						AskedAt:  f.askedTimes[c.askSeq],
						Decision: c.decision,
						Scope:    c.scope,
						By:       c.by,
					},
				})
				if c.outcome == "" {
					continue
				}
			}
			if fcOK && (c.outcome == "" || c.outcome == proto.OutcomeOK) {
				hdr := fcSum
				if c.runMS != nil {
					hdr = fmt.Sprintf("%s · %d ms", fcSum, *c.runMS)
				}
				items = append(items, TranscriptItem{
					Key:     fmt.Sprintf("diff-%s", c.id),
					Kind:    BlockDiff,
					Title:   hdr,
					Path:    fcPath,
					OldText: fcOld,
					NewText: fcNew,
				})
				continue
			}
			items = append(items, TranscriptItem{
				Key:  fmt.Sprintf("tool-%s", c.id),
				Kind: BlockTool,
				Tool: ToolStep{
					ID:      c.id,
					Name:    c.name,
					Summary: summarizeInput(c.name, c.input, c.runMS),
					Input:   indentJSON(c.input),
					Output:  c.result,
					Outcome: c.outcome,
					RunMS:   c.runMS,
				},
			})
		case proto.Compaction:
			flushExplore()
			items = append(items, TranscriptItem{
				Key:   fmt.Sprintf("compact-%d", ev.Seq),
				Kind:  BlockNotice,
				Title: "Context compacted",
				Text:  fmt.Sprintf("Window compacted (%d compactions in session)", f.Compactions),
			})
		case proto.ErrorEvent:
			flushExplore()
			items = append(items, TranscriptItem{
				Key:   fmt.Sprintf("err-%d", ev.Seq),
				Kind:  BlockNotice,
				Title: "Error (" + p.Class + ")",
				Text:  p.Message,
			})
		}
	}
	flushExplore()

	if f.StreamThinking.Len() > 0 {
		items = append(items, TranscriptItem{
			Key:       "stream-thinking",
			Kind:      BlockReasoning,
			Text:      f.StreamThinking.String(),
			Streaming: true,
		})
	}
	if f.StreamText.Len() > 0 {
		items = append(items, TranscriptItem{
			Key:       "stream-text",
			Kind:      BlockAssistant,
			Text:      f.StreamText.String(),
			Streaming: true,
		})
	}
	return items
}

func extractFileChangePreview(name string, input json.RawMessage) (path, summary, oldText, newText string, ok bool) {
	switch name {
	case "edit":
		var args struct {
			Path string `json:"path"`
			Old  string `json:"old_string"`
			New  string `json:"new_string"`
		}
		if json.Unmarshal(input, &args) == nil && args.Path != "" && (args.Old != "" || args.New != "") {
			return args.Path, "edit " + args.Path, args.Old, args.New, true
		}
	case "write":
		var args struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if json.Unmarshal(input, &args) == nil && args.Path != "" {
			lines := strings.Count(args.Content, "\n")
			if args.Content != "" && !strings.HasSuffix(args.Content, "\n") {
				lines++
			}
			return args.Path, fmt.Sprintf("write %s (%d lines)", args.Path, lines), "", args.Content, true
		}
	}
	return "", "", "", "", false
}

// PendingApproval returns the active unanswered permission question, if one is open.
func (f *SessionFold) PendingApproval(items []TranscriptItem) (*ApprovalState, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind == BlockApproval && items[i].Approval != nil && items[i].Approval.Decision == "" {
			return items[i].Approval, true
		}
	}
	return nil, false
}

// CanAnswerWithKey enforces ADR-009 (1-second wait after question arrives) and ADR-014 (empty composer draft) for
// single-letter approval shortcuts (a, s, d, e).
func CanAnswerWithKey(ap *ApprovalState, composerText string, now time.Time, r rune) (decision, scope string, editRule, ok bool) {
	if ap == nil || ap.Decision != "" {
		return "", "", false, false
	}
	if strings.TrimSpace(composerText) != "" || composerText != "" {
		return "", "", false, false
	}
	if !ap.AskedAt.IsZero() && now.Sub(ap.AskedAt) < ApprovalGuardWait {
		return "", "", false, false
	}
	switch unicode.ToLower(r) {
	case 'a':
		return proto.DecisionAllow, "once", false, true
	case 's':
		return proto.DecisionAllow, "session", false, true
	case 'd':
		return proto.DecisionDeny, "once", false, true
	case 'e':
		return "", "", true, true
	default:
		return "", "", false, false
	}
}

// WindowBounds computes the slice [start:total] of items to mount in MessageScroller given an optional expanded count.
func WindowBounds(total, mountedLimit int) (start, end int) {
	if mountedLimit <= 0 {
		mountedLimit = DefaultMountTail
	}
	if total <= mountedLimit {
		return 0, total
	}
	return total - mountedLimit, total
}

// ExtractAtQuery checks if the composer draft ends with an active @path token (e.g. "check @internal/co") and returns
// the token's byte start offset and query after '@'.
func ExtractAtQuery(draft string) (start int, query string, active bool) {
	if draft == "" {
		return 0, "", false
	}
	idx := strings.LastIndexByte(draft, '@')
	if idx < 0 {
		return 0, "", false
	}
	// '@' must be at start of draft or preceded by whitespace/punctuation.
	if idx > 0 {
		prev := draft[idx-1]
		if prev != ' ' && prev != '\n' && prev != '\t' && prev != '(' && prev != '[' {
			return 0, "", false
		}
	}
	tail := draft[idx+1:]
	if strings.ContainsAny(tail, " \t\n") {
		return 0, "", false
	}
	return idx, tail, true
}

// StatusLine formats the status bar text matching DESIGN §10 ("What is in flight").
func (f *SessionFold) StatusLine(now time.Time) string {
	var parts []string
	if f.LoadNote != "" {
		parts = append(parts, f.LoadNote)
	}
	if f.OldConfig {
		parts = append(parts, "daemon running with older config (restart daemon to apply changes)")
	}
	if f.Halted {
		parts = append(parts, "HALTED")
	}
	if f.Held {
		parts = append(parts, "held by guard (review & release)")
	}
	if f.Phase != "" {
		busy := f.Phase
		if f.Phase == "reading the prompt" || f.Phase == "writing" {
			busy = fmt.Sprintf("request %d · %s", f.TurnReq, f.Phase)
			if f.PhaseEst > 0 {
				busy += fmt.Sprintf(" · ~%.1fk prompt", float64(f.PhaseEst)/1000)
			}
		}
		if !f.PhaseSince.IsZero() {
			if el := now.Sub(f.PhaseSince); el >= time.Second {
				sec := int(el / time.Second)
				if sec < 60 {
					busy += fmt.Sprintf(" · %ds", sec)
				} else {
					busy += fmt.Sprintf(" · %dm%02ds", sec/60, sec%60)
				}
			}
		}
		parts = append(parts, busy)
	} else if f.StopReason == proto.StopWindowFull {
		parts = append(parts, fmt.Sprintf("window full (%d req, %d tools) — click + New session (⌘N) to continue", f.Requests, f.ToolCalls))
	} else if f.StopReason != "" {
		parts = append(parts, fmt.Sprintf("idle · last turn: %s · %d req, %d tools", f.StopReason, f.Requests, f.ToolCalls))
	} else {
		parts = append(parts, "ready")
	}
	return strings.Join(parts, " · ")
}

// SortedLedgerKeys returns ledger categories sorted largest token share first (matching internal/tui/inspector.go).
func SortedLedgerKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

func isExploreToolName(name string) bool {
	switch name {
	case "read", "glob", "grep", "search", "symbol", "find_related", "recently_changed", "read_output":
		return true
	}
	return false
}

func summarizeStepNames(steps []ToolStep) string {
	counts := map[string]int{}
	var order []string
	for _, st := range steps {
		if counts[st.Name] == 0 {
			order = append(order, st.Name)
		}
		counts[st.Name]++
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		if counts[name] > 1 {
			parts = append(parts, fmt.Sprintf("%s ×%d", name, counts[name]))
		} else {
			parts = append(parts, name)
		}
	}
	return strings.Join(parts, ", ")
}

func summarizeInput(name string, raw json.RawMessage, runMS *int) string {
	var m map[string]any
	s := ""
	if json.Unmarshal(raw, &m) == nil {
		for _, k := range []string{"path", "query", "command", "pattern", "symbol"} {
			if v, ok := m[k].(string); ok && v != "" {
				s = v
				break
			}
		}
	}
	if s == "" {
		s = strings.TrimSpace(string(raw))
	}
	if len(s) > 64 {
		s = s[:61] + "..."
	}
	if runMS != nil {
		s = fmt.Sprintf("%s · %d ms", s, *runMS)
	}
	return s
}

func indentJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func joinContentBlocks(blocks []proto.ContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// SynthesizeStressItems generates N realistic mixed transcript blocks (DESIGN §11.9 2,000-block stress test).
func SynthesizeStressItems(blocks int) []TranscriptItem {
	before := "func loadConfig(path string) (Config, error) {\n\tif path == \"\" {\n\t\treturn Config{}, errNoPath\n\t}\n\tcfg, err := parseFile(path)\n\treturn cfg, err\n}\n"
	after := "func loadConfig(path string) (Config, error) {\n\tif path == \"\" {\n\t\treturn Config{}, errNoPath\n\t}\n\tcfg := defaultConfig()\n\terr := parseFileInto(path, &cfg)\n\treturn cfg, err\n}\n"
	ms2 := 2
	ms184 := 184

	out := make([]TranscriptItem, 0, blocks)
	for i := range blocks {
		switch i % 6 {
		case 0:
			out = append(out, TranscriptItem{
				Key:  fmt.Sprintf("st-u-%d", i),
				Kind: BlockUser,
				Text: fmt.Sprintf("Turn %d: check why config defaults are overwritten when `ctx` is omitted in `[servers.local]`.", i/6+1),
			})
		case 1:
			out = append(out, TranscriptItem{
				Key:  fmt.Sprintf("st-r-%d", i),
				Kind: BlockReasoning,
				Text: fmt.Sprintf("Step %d: inspecting `internal/config/config.go:LoadSession` and checking how `[servers]` merges defaults.", i),
			})
		case 2:
			out = append(out, TranscriptItem{
				Key:   fmt.Sprintf("st-w-%d", i),
				Kind:  BlockWorkGroup,
				Title: fmt.Sprintf("Explored 2 steps around step %d (search, read)", i),
				Steps: []ToolStep{
					{ID: fmt.Sprintf("c1-%d", i), Name: "search", Summary: "Server.Ctx fallback window", Outcome: proto.OutcomeOK, Output: "internal/config/config.go:148: Ctx int `toml:\"ctx\"`"},
					{ID: fmt.Sprintf("c2-%d", i), Name: "read", Summary: "internal/config/config.go:130-185 · 2 ms", Outcome: proto.OutcomeOK, Output: before, RunMS: &ms2},
				},
			})
		case 3:
			out = append(out, TranscriptItem{
				Key:     fmt.Sprintf("st-d-%d", i),
				Kind:    BlockDiff,
				Title:   fmt.Sprintf("edit internal/config/config.go (hunk %d) · +2 -1", i),
				Path:    "internal/config/config.go",
				OldText: before,
				NewText: after,
			})
		case 4:
			out = append(out, TranscriptItem{
				Key:  fmt.Sprintf("st-t-%d", i),
				Kind: BlockTool,
				Tool: ToolStep{
					ID:      fmt.Sprintf("c4-%d", i),
					Name:    "bash",
					Summary: fmt.Sprintf("go test -count=1 ./internal/config (step %d) · 184 ms", i),
					Input:   `{"command": "go test -count=1 ./internal/config"}`,
					Output:  "ok  \tgithub.com/townsendmerino/tack/internal/config\t0.184s",
					Outcome: proto.OutcomeOK,
					RunMS:   &ms184,
				},
			})
		case 5:
			out = append(out, TranscriptItem{
				Key:  fmt.Sprintf("st-a-%d", i),
				Kind: BlockAssistant,
				Text: fmt.Sprintf("Completed check **#%d**: `defaultConfig()` seeds `Server.Ctx` before `parseFileInto` runs.\n\n```go\ncfg := defaultConfig()\nerr := parseFileInto(path, &cfg)\n```", i/6+1),
			})
		}
	}
	return out
}
