package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/tools"
)

// The explore-then-edit handoff (Config.Handoff; docs/design/proposal-design-review-2026-11-09.md §2.1, with the trigger
// gate 0b picked: docs/measurements/e1-handoff-gate0-2026-11-30.md). While a turn has changed no file, the third
// unchanged repeat of one call (RepeatGuard's count reaching HandoffRepeats) makes it hand off before its next
// request: one request asks for a findings call, then every message so far is replaced by one, holding the task word
// for word, the findings and the current text of the symbols they name, or the anchor list when there are no findings
// or none of their symbols resolves. The system prompt and tool list do not change. At most once a turn.

const (
	// HandoffRepeats is the unchanged-repeat count (RepeatGuard) that triggers the handoff: gate 0b's R3.
	HandoffRepeats = 3
	// handoffShare is the share of the window, in percent, the re-read symbols may take.
	handoffShare = 30
	// findingsMaxTokens bounds the findings reply; findingsMinTokens is the least room worth asking with. With less, the
	// handoff uses the anchors.
	findingsMaxTokens = 1024
	findingsMinTokens = 128
	// findingsMargin is the room kept free below the window for the ask's own tokens and the count's error.
	findingsMargin = 128
)

// findingsAsk ends the findings request, appended to its last message only: the conversation keeps none of it.
const findingsAsk = "[tack: stop exploring. Call findings now with what you found: the symbols to change (path and " +
	"name), the problem, the edit as short steps, and what you ruled out. The history will be replaced by your findings " +
	"and the current code of those symbols.]"

// handoffFrame opens the handoff message.
const handoffFrame = "[Handoff: you explored, and tack replaced the history with what you found and the current code. " +
	"Make the change now.]\n\n"

// handoffState is a turn's handoff: due once the trigger is met, done once it has been tried, and changed once the
// turn has changed a file, after which it never fires.
type handoffState struct {
	due, done, changed bool
}

// observe notes a call the tool ran: an edit or write that succeeded, or a shell command that writes a file
// (ShellWrites), changes the workspace.
func (h *handoffState) observe(name string, input json.RawMessage, ran tools.Result) {
	switch name {
	case "edit", "write":
		h.changed = h.changed || !ran.IsError
	case "bash":
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &in) == nil && ShellWrites(in.Command) {
			h.changed = true
		}
	}
}

// repeat notes an unchanged-repeat count from the turn's RepeatGuard.
func (h *handoffState) repeat(n int) {
	if n >= HandoffRepeats && !h.changed && !h.done {
		h.due = true
	}
}

// ready reports whether the handoff runs before the next request, and marks it tried: at most once a turn.
func (h *handoffState) ready() bool {
	fire := h.due && !h.done && !h.changed
	h.due = false
	if fire {
		h.done = true
	}
	return fire
}

// handoff replaces every message with the handoff message before request next, and records it as a compaction with
// trigger "handoff", which Rebuild replays. It returns the tokens its findings request cost. A findings request that
// fails, or does not answer with findings, leaves the anchors in their place; a log write that fails ends the turn.
func (s *Session) handoff(ctx context.Context, srv server.Server, next int, cause int64) (int, error) {
	evs, err := s.cfg.Log.Events()
	if err != nil {
		return 0, fmt.Errorf("loop: handoff: %w", err)
	}
	f, spent, err := s.askFindings(ctx, srv, cause)
	if err != nil || ctx.Err() != nil {
		return spent, err
	}
	code := ""
	if f != nil {
		code = s.reread(ctx, f.Symbols)
	}
	text := UserText(true, s.cfg.WS.Root(), handoffFrame+handoffText(evs, f, code))
	msgs := s.conv.Messages()
	before := 0
	var ids []string
	for _, m := range msgs {
		for _, b := range m.Content {
			before += len(b.Text) + len(b.Thinking) + len(b.Input) + len(b.Result)
			if b.Type == "tool_result" {
				ids = append(ids, b.ToolUseID)
			}
		}
	}
	if err := s.conv.Restart(text); err != nil {
		return spent, fmt.Errorf("loop: handoff: %w", err)
	}
	s.cuts.summarized(len(msgs))
	for i := range s.obs {
		s.obs[i].masked = true
	}
	if s.cfg.Sections != nil && len(ids) > 0 {
		s.cfg.Sections.Masked(ids)
	}
	covered := make([]int64, 0, len(evs))
	for _, ev := range evs {
		covered = append(covered, ev.Seq)
	}
	if len(covered) > 0 {
		s.summarizedTo = covered[len(covered)-1]
	}
	s.body, s.sumFloor, s.compacted, s.maskFloor = "", 0, true, 0
	_, err = s.record(proto.EvCompaction, cause, proto.Compaction{Request: next, Trigger: HandoffTrigger, Prompt: s.lastPrompt,
		Window: s.cfg.Source.Window(), Masked: []proto.MaskedResult{}, Before: before, After: len(text), Summary: text,
		Summarized: covered})
	return spent, err
}

// HandoffTrigger is a handoff's Compaction.Trigger.
const HandoffTrigger = "handoff"

// askFindings sends the conversation so far with findingsAsk at its end and the findings tool forced, numbered 0 as a
// summarizer's request is, and returns the findings, or nil when the window has too little room, the request fails, or
// the reply holds no findings call. Only a log write that fails is an error.
func (s *Session) askFindings(ctx context.Context, srv server.Server, cause int64) (*tools.Findings, int, error) {
	if _, ok := s.cfg.Tools.Get(tools.FindingsTool); !ok {
		return nil, 0, nil
	}
	req := s.conv.Request()
	last := &req.Messages[len(req.Messages)-1]
	last.Content = append(slices.Clone(last.Content), server.TextBlock(findingsAsk))
	room := findingsMaxTokens
	if w := s.cfg.Source.Window(); w > 0 {
		room = min(room, w-s.promptEstimate(req)-findingsMargin)
	}
	if room < findingsMinTokens {
		return nil, 0, nil
	}
	req.ToolChoice, req.ToolName, req.MaxTokens = "tool", tools.FindingsTool, room
	reqEv, err := s.record(proto.EvRequestSent, cause, proto.RequestSent{Request: 0, Server: srv.Name(), Model: req.Model})
	if err != nil {
		return nil, 0, err
	}
	cctx, cancel := context.WithTimeout(ctx, summaryCallTimeout)
	defer cancel()
	resp, err := srv.Stream(cctx, req, func(server.Delta) {})
	if err != nil {
		return nil, 0, nil
	}
	u := usageOf(0, srv.Name(), resp)
	if _, err := s.record(proto.EvUsage, reqEv.Seq, u); err != nil {
		return nil, 0, err
	}
	spent := computedTokens(u)
	s.tokens += spent
	for _, b := range resp.Content {
		if b.Type != "tool_use" || b.Name != tools.FindingsTool {
			continue
		}
		var f tools.Findings
		if json.Unmarshal(b.Input, &f) == nil && (len(f.Symbols) > 0 || f.Problem != "") {
			return &f, spent, nil
		}
	}
	return nil, spent, nil
}

// reread returns the current text of the named symbols, through Config.Symbols, within handoffShare of the window: each
// as a heading with its file and lines, then its lines. A symbol is the definition in its named file, or the only
// definition of its name. "" when none resolves.
func (s *Session) reread(ctx context.Context, syms []tools.FindingSymbol) string {
	if s.cfg.Symbols == nil || s.cfg.WS == nil {
		return ""
	}
	budget := handoffShare * s.cfg.Source.Window() * summaryBytesPerToken / 100
	if budget <= 0 {
		budget = handoffShare * DesignWindow * summaryBytesPerToken / 100
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, sym := range syms {
		defs, err := s.cfg.Symbols.Definition(ctx, sym.Name)
		if err != nil || len(defs) == 0 {
			continue
		}
		want := filepath.ToSlash(filepath.Clean(strings.TrimPrefix(sym.Path, "./")))
		i := slices.IndexFunc(defs, func(d tools.Def) bool { return filepath.ToSlash(d.File) == want })
		if i < 0 && len(defs) == 1 {
			i = 0
		}
		if i < 0 {
			continue
		}
		d := defs[i]
		key := fmt.Sprintf("%s:%d", d.File, d.StartLine)
		if seen[key] {
			continue
		}
		abs, err := s.cfg.WS.Resolve(d.File)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		if d.StartLine < 1 || d.EndLine < d.StartLine || d.StartLine > len(lines) {
			continue
		}
		end := min(d.EndLine, len(lines))
		var part strings.Builder
		fmt.Fprintf(&part, "%s:%d-%d %s\n", d.File, d.StartLine, end, d.Name)
		for n := d.StartLine; n <= end; n++ {
			fmt.Fprintf(&part, "%6d\t%s\n", n, lines[n-1])
		}
		if b.Len()+part.Len() > budget {
			continue
		}
		seen[key] = true
		b.WriteString(part.String())
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return ""
	}
	return "## Current code\n\n" + strings.TrimRight(b.String(), "\n")
}

// handoffText is the handoff message after its frame: every user message word for word, the task first, then the
// findings and the re-read code, or, when there are no findings or no symbol resolved, the anchor list in their place.
func handoffText(evs []proto.Event, f *tools.Findings, code string) string {
	if f == nil || code == "" {
		return summaryText(evs, findingsText(f))
	}
	var msgs []string
	for _, ev := range evs {
		if ev.Type != proto.EvUserMessage {
			continue
		}
		if v, err := ev.Decode(); err == nil {
			msgs = append(msgs, blocksText(v.(proto.UserMessage).Content))
		}
	}
	var parts []string
	if len(msgs) > 0 {
		parts = append(parts, "## Task\n\n"+msgs[0])
	}
	if len(msgs) > 1 {
		parts = append(parts, "## Later messages\n\n"+strings.Join(msgs[1:], "\n\n"))
	}
	return strings.Join(append(parts, findingsText(f), code), "\n\n")
}

// findingsText is the findings as the handoff message shows them; "" for none.
func findingsText(f *tools.Findings) string {
	if f == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Findings\n\n")
	if f.Problem != "" {
		b.WriteString("Problem: " + f.Problem + "\n")
	}
	if len(f.Symbols) > 0 {
		var names []string
		for _, s := range f.Symbols {
			names = append(names, s.Path+" "+s.Name)
		}
		b.WriteString("Symbols: " + strings.Join(names, ", ") + "\n")
	}
	if len(f.Plan) > 0 {
		b.WriteString("Plan:\n")
		for i, p := range f.Plan {
			fmt.Fprintf(&b, "%d. %s\n", i+1, p)
		}
	}
	if f.RuledOut != "" {
		b.WriteString("Ruled out: " + f.RuledOut + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// promptEstimate is req's prompt in tokens, at most: the last measured prompt, and its bytes past that prompt's at
// fitMinRate, as overWindow estimates. Without a measured prompt it is every byte at fitMinRate.
func (s *Session) promptEstimate(req server.Request) int {
	b, err := json.Marshal(req)
	if err != nil {
		return 1 << 30
	}
	if s.winPrompt > 0 && s.winBytes > 0 {
		return s.winPrompt + int(float64(max(0, len(b)-s.winBytes))/fitMinRate)
	}
	return int(float64(len(b)) / fitMinRate)
}
