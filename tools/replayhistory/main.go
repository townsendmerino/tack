// Command replayhistory replays sessions' logs through the history tool with no model: for every tool result and user
// message in each log, which interactive-v1's masking or summarizing could set aside, it asks history for it back by
// its request number and by its own first line, and counts what came back whole, cut or not at all.
//
//	go run ./tools/replayhistory SESSION_DIR/events.jsonl...
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/tools"
	"github.com/townsendmerino/tack/tools/gate"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: replayhistory events.jsonl...")
		os.Exit(2)
	}
	var cells []gate.Cell
	for _, path := range os.Args[1:] {
		cells = append(cells, replay(path))
	}
	os.Exit(gate.Print(os.Stdout, "replayhistory", cells).Exit)
}

// replay is one log's cell: the items, and how many history returned by request and by words.
func replay(path string) gate.Cell {
	cell := gate.Cell{Name: path}
	evs, err := readLog(path)
	if err != nil {
		cell.Outcome, cell.Detail = gate.Inconclusive, err.Error()
		return cell
	}
	h, ok := tools.New(tools.Options{History: func() ([]proto.Event, error) { return evs, nil }}).Get("history")
	if !ok {
		cell.Outcome, cell.Detail = gate.Fail, "no history tool"
		return cell
	}
	call := func(in any) string {
		b, _ := json.Marshal(in)
		r, err := h.Run(context.Background(), nil, b)
		if err != nil {
			return "error: " + err.Error()
		}
		return r.Text
	}
	var items, byRequest, byWords, cut, results, users int
	var missed []string
	for _, it := range logItems(evs) {
		first := firstLine(it.text)
		if len(first) < 12 { // too short to search for by itself
			continue
		}
		items++
		if it.user {
			users++
		} else {
			results++
		}
		// By request: page on as the cut hint says, as the model would, until the item's first line shows.
		found, pages := false, 0
		for offset := 1; pages < 50; pages++ {
			got := call(map[string]any{"request": it.request, "offset": offset})
			if strings.Contains(got, first) {
				found = true
				break
			}
			var shown, total int
			i := strings.LastIndex(got, "[cut at line ")
			if i < 0 {
				break
			}
			if _, err := fmt.Sscanf(got[i:], "[cut at line %d of %d", &shown, &total); err != nil || shown < offset {
				break
			}
			offset = shown + 1
		}
		if found {
			byRequest++
		} else {
			missed = append(missed, fmt.Sprintf("by request %d: %.60q", it.request, first))
		}
		if pages > 0 {
			cut++
		}
		if strings.Contains(call(map[string]any{"words": first}), first) {
			byWords++
		} else {
			missed = append(missed, fmt.Sprintf("by words, request %d: %.60q", it.request, first))
		}
	}
	cell.Fields = []gate.Field{gate.F("items", items), gate.F("results", results), gate.F("user", users),
		gate.F("by_request", byRequest), gate.F("by_words", byWords), gate.F("needed_paging", cut)}
	cell.Outcome = gate.OK
	if byRequest < items {
		cell.Outcome = gate.Fail
	}
	if len(missed) > 0 {
		cell.Detail = "not found: " + strings.Join(missed[:min(len(missed), 5)], "; ")
	}
	return cell
}

type logItem struct {
	request int
	user    bool
	text    string
}

// logItems is each tool result and user message with its request number, numbered as the history tool numbers them.
func logItems(evs []proto.Event) []logItem {
	var out []logItem
	cur := 0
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
			var b strings.Builder
			for _, c := range p.Content {
				b.WriteString(c.Text)
			}
			out = append(out, logItem{request: cur + 1, user: true, text: b.String()})
		case proto.ToolFinished:
			out = append(out, logItem{request: cur, text: p.Result})
		}
	}
	return out
}

func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

func readLog(path string) ([]proto.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var evs []proto.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var ev proto.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		evs = append(evs, ev)
	}
	return evs, sc.Err()
}
