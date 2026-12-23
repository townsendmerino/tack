package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
)

// HistoryReader returns the current session's own events, in log order: the session's log is its only source, so the
// history tool can read nothing of another session and no path at all.
type HistoryReader func() ([]proto.Event, error)

// historyCap is the most text one history call returns, in bytes; a call that is cut says how to narrow it.
const historyCap = 4096

// historyHits is the most separate matches a word search returns.
const historyHits = 5

// historyTool looks back over the session's own log (DESIGN §7.6): what masking stubbed and summarizing folded away is
// still there whole, and this returns it, by words or by the request number a stub names.
type historyTool struct {
	read  HistoryReader
	blobs bool
}

func (historyTool) ReadOnly() bool { return true }
func (historyTool) Spec() server.Tool {
	return server.Tool{Name: "history",
		Description: "Look back at this session's earlier messages and tool output, including what was masked or summarized: " +
			"words finds the best matches; request returns that request's items (offset and limit page them).",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"words":{"type":"string"},"request":{"type":"integer"},"offset":{"type":"integer","description":"first line, from 1"},"limit":{"type":"integer"}}}`)}
}

// historyItem is one thing the session's log holds that the model saw: a user message, an assistant reply's
// text, or a tool call's result, with the request it belongs to.
type historyItem struct {
	request int    // the request that carried it (a user message: the next one) or that produced it (a reply, a call)
	what    string // "user message", "assistant reply", or the tool and its input
	text    string
}

func (t historyTool) Run(_ context.Context, _ *Workspace, input json.RawMessage) (Result, error) {
	var in struct {
		Words   string `json:"words"`
		Request int    `json:"request"`
		Offset  int    `json:"offset"`
		Limit   int    `json:"limit"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return errorf("bad input: %v", err), nil
	}
	if strings.TrimSpace(in.Words) == "" && in.Request <= 0 {
		return errorf("give words to search for, or the request number a masked result names"), nil
	}
	evs, err := t.read()
	if err != nil {
		return errorf("reading this session's log: %v", err), nil
	}
	items := historyItems(evs, t.blobs)
	if in.Request > 0 {
		return historyRequest(items, in.Request, in.Offset, in.Limit), nil
	}
	return historySearch(items, in.Words), nil
}

// historyItems is what the model saw in the session, from its events, each with its request number: request.sent
// numbers the requests (the summarizer's request 0 is not one of them); a reply and the results of its calls belong to
// the request that produced them, and a user message to the next request, which carried it.
func historyItems(evs []proto.Event, blobs bool) []historyItem {
	var out []historyItem
	cur := 0
	calls := map[string]string{} // call id: its tool and input, as the reply named them
	skip := map[string]bool{}    // calls of history itself: their results are this tool's own output, never an item
	for _, ev := range evs {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.RequestSent:
			if p.Request > 0 {
				cur = p.Request
			}
		case proto.UserMessage:
			out = append(out, historyItem{request: cur + 1, what: "user message", text: blocksText(p.Content)})
		case proto.AssistantMessage:
			var text strings.Builder
			for _, b := range p.Content {
				switch b.Type {
				case "text":
					text.WriteString(b.Text)
				case "tool_use":
					calls[b.ID] = b.Name + " " + runeCut(string(b.Input), 200)
					skip[b.ID] = b.Name == "history"
				}
			}
			if strings.TrimSpace(text.String()) != "" {
				out = append(out, historyItem{request: cur, what: "assistant reply", text: text.String()})
			}
		case proto.ToolFinished:
			if skip[p.ID] {
				continue
			}
			what := calls[p.ID]
			if what == "" {
				what = "tool call " + p.ID
			}
			text := p.Result
			if blobs && p.Blob != "" {
				text += "\n(the whole output is stored: read_output " + p.Blob + ")"
			}
			out = append(out, historyItem{request: cur, what: what, text: text})
		}
	}
	return out
}

func blocksText(c []proto.ContentBlock) string {
	var b strings.Builder
	for _, x := range c {
		b.WriteString(x.Text)
	}
	return b.String()
}

// historyRequest is every item of request n, as lines from offset (1-based) for limit lines, within historyCap.
func historyRequest(items []historyItem, n, offset, limit int) Result {
	var b strings.Builder
	for _, it := range items {
		if it.request == n {
			fmt.Fprintf(&b, "[request %d, %s]\n%s\n\n", it.request, it.what, it.text)
		}
	}
	if b.Len() == 0 {
		return errorf("request %d holds nothing in this session's log", n)
	}
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	from := max(offset, 1) - 1
	if from >= len(lines) {
		return errorf("request %d has %d lines; offset %d is past them", n, len(lines), offset)
	}
	to := len(lines)
	if limit > 0 && limit < to-from { // compared, never added: a model-given limit can be as large as an int holds
		to = from + limit
	}
	var out strings.Builder
	shown := from
	for _, l := range lines[from:to] {
		if out.Len()+len(l)+1 > historyCap {
			if shown == from { // a first line longer than the cap: show what fits of it and go past it, so paging moves on
				fmt.Fprintf(&out, "%s [line %d is %d bytes; cut]\n", runeCut(l, historyCap-80), shown+1, len(l))
				shown++
			}
			break
		}
		out.WriteString(l + "\n")
		shown++
	}
	if shown < len(lines) {
		fmt.Fprintf(&out, "[cut at line %d of %d: call history again with request %d and offset %d]\n", shown, len(lines), n, shown+1)
	}
	return Result{Text: out.String()}
}

// historySearch is the items that best match words: each scored by how many of the words it holds (case-insensitive),
// then by how often, the best historyHits in log order, within historyCap, each item cut to its share.
func historySearch(items []historyItem, words string) Result {
	terms := strings.Fields(strings.ToLower(words))
	type hit struct {
		i, have, count int
	}
	var hits []hit
	for i, it := range items {
		low := strings.ToLower(it.what + "\n" + it.text)
		h := hit{i: i}
		for _, w := range terms {
			if c := strings.Count(low, w); c > 0 {
				h.have++
				h.count += c
			}
		}
		if h.have > 0 {
			hits = append(hits, h)
		}
	}
	if len(hits) == 0 {
		return Result{Text: "nothing in this session's log matches " + strings.Join(terms, " ")}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.have != b.have {
			return b.have - a.have
		}
		return b.count - a.count
	})
	more := len(hits) > historyHits
	hits = hits[:min(len(hits), historyHits)]
	slices.SortFunc(hits, func(a, b hit) int { return a.i - b.i })
	share := historyCap / len(hits)
	var out strings.Builder
	cut := false
	for _, h := range hits {
		it := items[h.i]
		head := fmt.Sprintf("[request %d, %s]\n", it.request, it.what)
		text, room := it.text, max(share-len(head)-2-len("…"), 0) // the header, the cut's ellipsis and the blank line count against the share
		if len(text) > room {
			text, cut = runeCut(text, room), true
		}
		out.WriteString(head + text + "\n\n")
	}
	switch {
	case cut:
		out.WriteString("[cut to fit: call history with one result's request number for all of it]\n")
	case more:
		out.WriteString("[more matches: add words to narrow]\n")
	}
	return Result{Text: out.String()}
}

// runeCut is s cut to at most n bytes at a rune boundary, with an ellipsis when it was cut.
func runeCut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
