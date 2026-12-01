// Command replayhistory replays sessions' logs through the history tool with no model: for every tool result and user
// message in each log, it asks history for it back: a masked result by the request its stub names, everything else by
// its own first line. A miss of any kind fails the log's cell.
//
//	go run ./tools/replayhistory SESSION_DIR/events.jsonl...
package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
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

// minLine is the shortest first line an item is searched for by: a shorter one ("ok", "PASS") would match nearly
// everything, so such items are counted as skipped and not searched for.
const minLine = 12

// stubRequest is the request number a masked stub names: "(request N, ...".
var stubRequest = regexp.MustCompile(`\(request (\d+),`)

// replay is one log's cell. Its checks take their expectations from the log itself, not from the history tool's own
// numbering:
//   - every masked result (a compaction's masked list) is fetched by the request number its stub names, paging as
//     the tool's hints say, and must show the result's first line;
//   - every item a summary covered (a compaction's summarized seqs) is fetched by its first line's words;
//   - every other user message and tool result is fetched by its first line's words. A history call's own result is
//     not an item, as the history tool itself skips it.
//
// A miss of any kind fails the cell. Items whose first line is under minLine bytes are skipped, and counted.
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
	results := map[string]string{} // call id: its result as recorded
	itemAt := map[int64]string{}   // a user message's or a result's seq: its text
	stubs := map[string]string{}   // a masked call id: its stub
	summarized := map[int64]bool{}
	ownCalls := map[string]bool{} // calls of history itself
	for _, ev := range evs {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.AssistantMessage:
			for _, b := range p.Content {
				if b.Type == "tool_use" && b.Name == "history" {
					ownCalls[b.ID] = true
				}
			}
		case proto.ToolFinished:
			results[p.ID] = p.Result // every result, for a masked call's lookup
			if !ownCalls[p.ID] {     // history's own results are not items, as the tool itself skips them
				itemAt[ev.Seq] = p.Result
			}
		case proto.UserMessage:
			var b strings.Builder
			for _, c := range p.Content {
				b.WriteString(c.Text)
			}
			itemAt[ev.Seq] = b.String()
		case proto.Compaction:
			for _, m := range p.Masked {
				stubs[m.ID] = m.Stub
			}
			for _, s := range p.Summarized {
				summarized[s] = true
			}
		}
	}
	var items, skipped, byWords, masked, maskedFound, summ, summFound int
	var missed []string
	for _, id := range sortedKeys(stubs) {
		first := firstLine(results[id])
		m := stubRequest.FindStringSubmatch(stubs[id])
		if m == nil || len(first) < minLine {
			missed = append(missed, fmt.Sprintf("masked %s: no request in its stub or no first line", id))
			continue
		}
		masked++
		n, _ := strconv.Atoi(m[1])
		if byRequest(call, n, first) {
			maskedFound++
		} else {
			missed = append(missed, fmt.Sprintf("masked %s by its stub's request %d: %.60q", id, n, first))
		}
	}
	for _, seq := range sortedKeys(itemAt) {
		first := firstLine(itemAt[seq])
		if len(first) < minLine {
			skipped++
			continue
		}
		items++
		found := strings.Contains(call(map[string]any{"words": first}), first)
		if found {
			byWords++
		} else {
			missed = append(missed, fmt.Sprintf("by words, seq %d: %.60q", seq, first))
		}
		if summarized[seq] {
			summ++
			if found {
				summFound++
			}
		}
	}
	cell.Fields = []gate.Field{gate.F("items", items), gate.F("skipped_short", skipped), gate.F("by_words", byWords),
		gate.F("masked", masked), gate.F("masked_by_stub_request", maskedFound), gate.F("summarized", summ),
		gate.F("summarized_by_words", summFound)}
	cell.Outcome = gate.OK
	if len(missed) > 0 {
		cell.Outcome = gate.Fail
		cell.Detail = "not found: " + strings.Join(missed[:min(len(missed), 5)], "; ")
	}
	return cell
}

// byRequest asks history for request n, paging on as its cut hints say, as the model would, until first shows.
func byRequest(call func(any) string, n int, first string) bool {
	for offset, pages := 1, 0; pages < 50; pages++ {
		got := call(map[string]any{"request": n, "offset": offset})
		if strings.Contains(got, first) {
			return true
		}
		var shown, total int
		i := strings.LastIndex(got, "[cut at line ")
		if i < 0 {
			return false
		}
		if _, err := fmt.Sscanf(got[i:], "[cut at line %d of %d", &shown, &total); err != nil || shown < offset {
			return false
		}
		offset = shown + 1
	}
	return false
}

func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K { return slices.Sorted(maps.Keys(m)) }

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
