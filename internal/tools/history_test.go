package tools

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

// historyLog is a session's log: a user message, a request whose reply runs `go test` (a long failing output, the kind
// masking stubs), a second request reading a file, and a later user message. Every event as the store records it.
func historyLog(t *testing.T) []proto.Event {
	t.Helper()
	var evs []proto.Event
	seq := int64(0)
	add := func(typ proto.EventType, p any) {
		seq++
		e, err := proto.NewEvent(seq, time.Unix(0, 0), typ, 0, p)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	text := func(s string) []proto.ContentBlock { return []proto.ContentBlock{proto.Text(s)} }
	add(proto.EvUserMessage, proto.UserMessage{Content: text("The server listens on port 8091; fix the flaky test.")})
	add(proto.EvRequestSent, proto.RequestSent{Request: 1})
	add(proto.EvAssistantMessage, proto.AssistantMessage{Request: 1, Content: []proto.ModelBlock{
		{Type: "text", Text: "Running the tests."},
		{Type: "tool_use", ID: "t1", Name: "bash", Input: json.RawMessage(`{"command":"go test ./..."}`)}}})
	long := "--- FAIL: TestFlaky (0.31s)\n    flaky_test.go:42: got 3, want 4 (zebra)\n" + strings.Repeat("ok  \tsome/pkg\t0.1s\n", 400)
	add(proto.EvToolFinished, proto.ToolFinished{ID: "t1", Outcome: proto.OutcomeOK, Result: long})
	add(proto.EvRequestSent, proto.RequestSent{Request: 0}) // the summarizer's own request: not numbered
	add(proto.EvRequestSent, proto.RequestSent{Request: 2})
	add(proto.EvAssistantMessage, proto.AssistantMessage{Request: 2, Content: []proto.ModelBlock{
		{Type: "tool_use", ID: "t2", Name: "read", Input: json.RawMessage(`{"path":"flaky_test.go"}`)}}})
	add(proto.EvToolFinished, proto.ToolFinished{ID: "t2", Outcome: proto.OutcomeOK, Result: "func TestFlaky(t *testing.T) {}"})
	add(proto.EvUserMessage, proto.UserMessage{Content: text("Also keep the old flag.")})
	return evs
}

func historyRun(t *testing.T, evs []proto.Event, input string) Result {
	t.Helper()
	r, err := historyTool{read: func() ([]proto.Event, error) { return evs, nil }}.Run(context.Background(), nil, json.RawMessage(input))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestHistoryFindsWhatWasSetAside: words find a masked tool result (its first lines, with its request and call) and a
// user message a summary folded away; a request number gives that request's items whole, paged by offset and limit
// within the cap, with the hint to go on; nothing matching says so; no input is an error.
func TestHistoryFindsWhatWasSetAside(t *testing.T) {
	evs := historyLog(t)
	if r := historyRun(t, evs, `{"words":"zebra"}`); r.IsError || !strings.Contains(r.Text, `[request 1, bash {"command":"go test ./..."}]`) ||
		!strings.Contains(r.Text, "flaky_test.go:42: got 3, want 4 (zebra)") {
		t.Fatalf("a masked result by its words:\n%s", r.Text)
	}
	if r := historyRun(t, evs, `{"words":"port 8091"}`); !strings.Contains(r.Text, "[request 1, user message]") ||
		!strings.Contains(r.Text, "listens on port 8091") {
		t.Fatalf("a summarized user message:\n%s", r.Text)
	}
	if r := historyRun(t, evs, `{"words":"old flag"}`); !strings.Contains(r.Text, "[request 3, user message]") {
		t.Fatalf("a user message after request 2 belongs to request 3:\n%s", r.Text)
	}
	r := historyRun(t, evs, `{"request":1}`)
	if len(r.Text) > historyCap+200 || !strings.Contains(r.Text, "--- FAIL: TestFlaky") ||
		!strings.Contains(r.Text, "call history again with request 1 and offset") {
		t.Fatalf("request 1, capped with the hint (%d bytes):\n%s", len(r.Text), r.Text[:min(len(r.Text), 400)])
	}
	if r := historyRun(t, evs, `{"request":1,"offset":5,"limit":2}`); r.Text != "Running the tests.\n\n[cut at line 6 of 409: call history again with request 1 and offset 7]\n" {
		t.Fatalf("request 1 from line 5, two lines:\n%s", r.Text)
	}
	if r := historyRun(t, evs, `{"request":2}`); !strings.Contains(r.Text, "func TestFlaky") || strings.Contains(r.Text, "zebra") {
		t.Fatalf("request 2 alone:\n%s", r.Text)
	}
	if r := historyRun(t, evs, `{"words":"kangaroo"}`); r.IsError || !strings.HasPrefix(r.Text, "nothing in this session's log matches") {
		t.Fatalf("no match: %+v", r)
	}
	if r := historyRun(t, evs, `{}`); !r.IsError {
		t.Fatalf("no words and no request: %+v", r)
	}
}

// TestHistorySearchIsCapped: many matching items come back within the cap, the best few, with a hint.
func TestHistorySearchIsCapped(t *testing.T) {
	evs := historyLog(t)
	big := strings.Repeat("needle haystack ", 2000)
	for i := range 8 {
		e, err := proto.NewEvent(int64(100+i), time.Unix(0, 0), proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text(big)}})
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	r := historyRun(t, evs, `{"words":"needle"}`)
	if len(r.Text) > historyCap+len("[cut to fit: call history with one result's request number for all of it]\n") || strings.Count(r.Text, "[request ") != historyHits || !strings.Contains(r.Text, "[cut to fit") {
		t.Fatalf("%d bytes, %d items:\n%s", len(r.Text), strings.Count(r.Text, "[request "), r.Text[:min(len(r.Text), 300)])
	}
}

// TestHistoryPagesPastALongLine: a line longer than the cap is shown cut, and the hint moves on past it, so following
// the hints always makes progress.
func TestHistoryPagesPastALongLine(t *testing.T) {
	var evs []proto.Event
	for i, p := range []struct {
		typ proto.EventType
		v   any
	}{
		{proto.EvRequestSent, proto.RequestSent{Request: 1}},
		{proto.EvAssistantMessage, proto.AssistantMessage{Request: 1, Content: []proto.ModelBlock{{Type: "tool_use", ID: "t1", Name: "bash", Input: json.RawMessage(`{"command":"cat big.json"}`)}}}},
		{proto.EvToolFinished, proto.ToolFinished{ID: "t1", Outcome: proto.OutcomeOK, Result: strings.Repeat("x", 9000) + "\nafter"}},
	} {
		e, err := proto.NewEvent(int64(i+1), time.Unix(0, 0), p.typ, 0, p.v)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	seen := map[int]bool{}
	offset, found := 0, false
	for range 10 {
		r := historyRun(t, evs, `{"request":1,"offset":`+strconv.Itoa(offset)+`}`)
		if r.IsError || len(r.Text) > historyCap+200 || strings.TrimSpace(r.Text) == "" {
			t.Fatalf("offset %d: %d bytes, %+v", offset, len(r.Text), r.IsError)
		}
		found = found || strings.Contains(r.Text, "after")
		i := strings.LastIndex(r.Text, "and offset ")
		if i < 0 {
			break
		}
		next, _ := strconv.Atoi(strings.TrimRight(r.Text[i+len("and offset "):], "]\n"))
		if next <= offset || seen[next] {
			t.Fatalf("offset %d leads to %d: no progress", offset, next)
		}
		seen[next], offset = true, next
	}
	if !found {
		t.Error("never reached the line after the long one")
	}
}

// TestHistorySkipsItsOwnResults: an earlier history call's result is not an item, so a repeated search does not find its
// own previous output.
func TestHistorySkipsItsOwnResults(t *testing.T) {
	evs := historyLog(t)
	for i, p := range []struct {
		typ proto.EventType
		v   any
	}{
		{proto.EvRequestSent, proto.RequestSent{Request: 3}},
		{proto.EvAssistantMessage, proto.AssistantMessage{Request: 3, Content: []proto.ModelBlock{{Type: "tool_use", ID: "h1", Name: "history", Input: json.RawMessage(`{"words":"zebra"}`)}}}},
		{proto.EvToolFinished, proto.ToolFinished{ID: "h1", Outcome: proto.OutcomeOK, Result: "[request 1, bash]\n(zebra)"}},
	} {
		e, err := proto.NewEvent(int64(50+i), time.Unix(0, 0), p.typ, 0, p.v)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	if r := historyRun(t, evs, `{"words":"zebra"}`); strings.Contains(r.Text, "[request 3") {
		t.Errorf("found its own earlier result:\n%s", r.Text)
	}
}

// TestHistorySearchCountsLongHeaders: matches whose headers are long (a tool call with a long input) still come back
// within the cap: each header counts against its item's share.
func TestHistorySearchCountsLongHeaders(t *testing.T) {
	var evs []proto.Event
	seq := int64(0)
	add := func(typ proto.EventType, p any) {
		seq++
		e, err := proto.NewEvent(seq, time.Unix(0, 0), typ, 0, p)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	for i := 1; i <= 8; i++ {
		id := "c" + strconv.Itoa(i)
		cmd, _ := json.Marshal(map[string]string{"command": "go test -run '" + strings.Repeat("TestLongName", 20) + "' ./..."})
		add(proto.EvRequestSent, proto.RequestSent{Request: i})
		add(proto.EvAssistantMessage, proto.AssistantMessage{Request: i, Content: []proto.ModelBlock{{Type: "tool_use", ID: id, Name: "bash", Input: cmd}}})
		add(proto.EvToolFinished, proto.ToolFinished{ID: id, Outcome: proto.OutcomeOK, Result: strings.Repeat("needle haystack ", 400)})
	}
	r := historyRun(t, evs, `{"words":"needle"}`)
	if len(r.Text) > historyCap+len("[cut to fit: call history with one result's request number for all of it]\n") {
		t.Errorf("%d bytes over a %d-byte cap", len(r.Text), historyCap)
	}
}

// TestHistoryTakesAHugeLimit: a limit the model gives as large as an int holds is taken as "to the end", not added to
// the offset where it would overflow.
func TestHistoryTakesAHugeLimit(t *testing.T) {
	evs := historyLog(t)
	if r := historyRun(t, evs, `{"request":2,"offset":9223372036854775807,"limit":-9223372036854775808}`); !r.IsError {
		t.Errorf("an offset past the end: %+v", r)
	}
	r := historyRun(t, evs, `{"request":2,"offset":2,"limit":9223372036854775807}`)
	if r.IsError || !strings.Contains(r.Text, "func TestFlaky") {
		t.Errorf("%+v", r)
	}
}

// TestHistoryReadOutputHintFollowsBlobs: history mentions read_output for a stored blob only when read_output is enabled.
func TestHistoryReadOutputHintFollowsBlobs(t *testing.T) {
	var evs []proto.Event
	for i, p := range []struct {
		typ proto.EventType
		v   any
	}{
		{proto.EvRequestSent, proto.RequestSent{Request: 1}},
		{proto.EvAssistantMessage, proto.AssistantMessage{Request: 1, Content: []proto.ModelBlock{{Type: "tool_use", ID: "t1", Name: "bash", Input: json.RawMessage(`{"command":"go test"}`)}}}},
		{proto.EvToolFinished, proto.ToolFinished{ID: "t1", Outcome: proto.OutcomeOK, Result: "cut output", Blob: "sha256:deadbeef"}},
	} {
		e, err := proto.NewEvent(int64(i+1), time.Unix(0, 0), p.typ, 0, p.v)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	reader := func() ([]proto.Event, error) { return evs, nil }
	withoutBlobs, _ := New(Options{History: reader}).Get("history")
	rOff, err := withoutBlobs.Run(context.Background(), nil, json.RawMessage(`{"request":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rOff.Text, "read_output") {
		t.Errorf("without Blobs, history named read_output:\n%s", rOff.Text)
	}
	withBlobs, _ := New(Options{History: reader, Blobs: memBlobs{}}).Get("history")
	rOn, err := withBlobs.Run(context.Background(), nil, json.RawMessage(`{"request":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rOn.Text, "read_output sha256:deadbeef") {
		t.Errorf("with Blobs, history omitted read_output hint:\n%s", rOn.Text)
	}
}
