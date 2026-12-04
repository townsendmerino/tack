package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// oldBody is a body with a line or more under most headings. Its lines are numbered 1 to 8 in order.
const oldBody = `## Goal
- Fix the rename bug

## Constraints
- Keep the fix inside renameFile

## Done
- Read edit.go
  * renameFile drops the mode

## In progress
- Writing the fix

## Decisions
- Copy the mode with os.Chmod

## Files
- internal/tools/edit.go

## Next steps
1. Run the tests`

const stretchText = "User: you may change helpers too, not just renameFile.\n\nTool result (ok): ok  \tinternal/tools\t0.2s\nthe mode is now set in OpenFile"

// TestStatementsEditTheBody: each kind of statement does what it says, and every line none of them names is in the result
// byte for byte, its own indent and list mark included.
func TestStatementsEditTheBody(t *testing.T) {
	var n StatementCounts
	got := apply(t, `{"add":[{"heading":"Done","text":"  Ran the\n tests: they pass "},{"heading":"Files","text":"* internal/tools/edit_test.go"}],
		"change":[{"line":5,"quote":"","text":"Reviewing the fix"},{"line":6,"quote":"the mode is  now set in OpenFile","text":"Set the mode in OpenFile"}],
		"end":[{"line":8,"quote":""}]}`, oldBody, stretchText, &n)
	want := strings.NewReplacer("- Writing the fix", "- Reviewing the fix", "- Copy the mode with os.Chmod", "- Set the mode in OpenFile",
		"  * renameFile drops the mode", "  * renameFile drops the mode\n- Ran the tests: they pass",
		"- internal/tools/edit.go", "- internal/tools/edit.go\n- internal/tools/edit_test.go", "1. Run the tests", "(none)").Replace(oldBody)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if (n != StatementCounts{Added: 2, Changed: 2, Ended: 1, Unseen: 1}) { // edit_test.go is in neither the turns nor the body
		t.Errorf("counts %+v", n)
	}
	if !HasSummaryHeadings(got) {
		t.Error("the body lacks a heading")
	}
}

// TestAShownLineNumberIsNotKept: a reply that writes a line as it was shown one, its number first, does not put the number in
// the body, nor make a line the body has look new.
func TestAShownLineNumberIsNotKept(t *testing.T) {
	var n StatementCounts
	got := apply(t, `{"add":[{"heading":"Done","text":"6: Ran the tests"},{"heading":"Done","text":"- 12: Read edit.go:80: the flag"},
		{"heading":"Next steps","text":"4: renameFile drops the mode"}],"change":[{"line":5,"quote":"","text":"5: Reviewing the fix"}],"end":[]}`,
		oldBody, stretchText, &n)
	for _, l := range []string{"\n- Ran the tests\n", "\n- Read edit.go:80: the flag\n", "\n- Reviewing the fix\n"} {
		if !strings.Contains(got, l) {
			t.Errorf("the body lacks %q:\n%s", l, got)
		}
	}
	if n.Added != 2 || n.Changed != 1 || n.Dropped != 1 {
		t.Errorf("counts %+v", n)
	}
}

// TestABadStatementIsDroppedAndCounted: each bad statement, alone, leaves the body the same bytes and is counted once.
func TestABadStatementIsDroppedAndCounted(t *testing.T) {
	for name, in := range map[string]string{
		"no such line to change":             `{"change":[{"line":9,"text":"x","quote":""}]}`,
		"line 0":                             `{"end":[{"line":0,"quote":""}]}`,
		"a negative line":                    `{"end":[{"line":-1,"quote":""}]}`,
		"no such heading":                    `{"add":[{"heading":"Notes","text":"x"}]}`,
		"no text to add":                     `{"add":[{"heading":"Done","text":" - "}]}`,
		"(none) to add":                      `{"add":[{"heading":"Done","text":"(none)"}]}`,
		"no text to change to":               `{"change":[{"line":5,"text":"","quote":""}]}`,
		"a line the body has":                `{"add":[{"heading":"Next steps","text":"renameFile drops the mode"}]}`,
		"the goal ended":                     `{"end":[{"line":1,"quote":"you may change helpers too"}]}`,
		"a constraint ended with no quote":   `{"end":[{"line":2,"quote":""}]}`,
		"a decision changed, a wrong quote":  `{"change":[{"line":6,"text":"x","quote":"the mode is not set anywhere"}]}`,
		"a decision ended, a too short one":  `{"end":[{"line":6,"quote":"the mode"}]}`,
		"a constraint's quote from the body": `{"end":[{"line":2,"quote":"Keep the fix inside renameFile"}]}`,
	} {
		var n StatementCounts
		if got := apply(t, in, oldBody, stretchText, &n); got != oldBody {
			t.Errorf("%s: the body changed:\n%s", name, got)
		}
		if (n != StatementCounts{Dropped: 1}) {
			t.Errorf("%s: counts %+v", name, n)
		}
	}
}

// TestLineNumbersAreTheOnesShown: a statement's number means the line the model was shown, whatever the other statements
// of the call do, and only the first statement on a line is made.
func TestLineNumbersAreTheOnesShown(t *testing.T) {
	var n StatementCounts
	got := apply(t, `{"change":[{"line":8,"text":"Commit","quote":""},{"line":8,"text":"Push","quote":""}],"end":[{"line":3,"quote":""},{"line":4,"quote":""},{"line":8,"quote":""}]}`,
		oldBody, stretchText, &n)
	want := strings.NewReplacer("- Read edit.go\n  * renameFile drops the mode", "(none)", "1. Run the tests", "- Commit").Replace(oldBody)
	if got != want || (n != StatementCounts{Changed: 1, Ended: 2, Dropped: 2}) {
		t.Errorf("counts %+v, body:\n%s", n, got)
	}
	shown := parseBody(oldBody).numbered()
	for _, l := range []string{"1: - Fix the rename bug", "4:   * renameFile drops the mode", "8: 1. Run the tests"} {
		if !strings.Contains(shown, "\n"+l) {
			t.Errorf("the model is not shown %q:\n%s", l, shown)
		}
	}
	// A step that is done moves: ended under one heading, added under another, in one call.
	if moved := apply(t, `{"add":[{"heading":"Done","text":"Run the tests"}],"end":[{"line":8,"quote":""}]}`,
		strings.Replace(oldBody, "1. Run", "- Run", 1), "", &n); !strings.Contains(moved, "- Run the tests\n\n## In progress") {
		t.Errorf("a finished step did not move:\n%s", moved)
	}
}

// TestTheBodyLimitDropsTheOldestDoneLinesThenFiles: over summaryBodyMax the oldest Done lines go, then the oldest Files
// lines, only as many as it takes, and no line under another heading, even if the body stays over.
func TestTheBodyLimitDropsTheOldestDoneLinesThenFiles(t *testing.T) {
	var p bodyLines
	for _, h := range SummaryHeadings {
		for i := range 10 {
			p = append(p, bodyLine{h, fmt.Sprintf("- %s %d %s", h, i, strings.Repeat("x", 40))})
		}
	}
	count := func(p bodyLines, h string) (n int) {
		for _, l := range p {
			if l.heading == h {
				n++
			}
		}
		return n
	}
	size := len(p.String())
	got, dropped := slices.Clone(p).fit(size - 60) // a little over one line
	if dropped != 2 || count(got, "Done") != 8 || len(got.String()) > size-60 || strings.Contains(got.String(), "- Done 1 ") || !strings.Contains(got.String(), "- Done 2 ") {
		t.Errorf("dropped %d:\n%s", dropped, got)
	}
	got, dropped = slices.Clone(p).fit(size - 650)
	if count(got, "Done") != 0 || count(got, "Files") == 0 || count(got, "Files") == 10 || dropped != 20-count(got, "Files") || len(got.String()) > size-650 {
		t.Errorf("Files goes after Done: dropped %d:\n%s", dropped, got)
	}
	got, dropped = slices.Clone(p).fit(100)
	if dropped != 20 || len(got) != 50 {
		t.Errorf("the other headings lost lines: dropped %d, %d left", dropped, len(got))
	}

	// Through apply, with the limit it uses.
	var n StatementCounts
	long := strings.Replace(oldBody, "- Read edit.go", "- Read edit.go"+strings.Repeat("\n- an old finding", 400), 1)
	body := apply(t, `{"add":[{"heading":"Done","text":"the newest finding"}]}`, long, "", &n)
	if len(body) > summaryBodyMax || n.Evicted == 0 || !strings.Contains(body, "- the newest finding") || strings.Contains(body, "- Read edit.go") {
		t.Errorf("%d bytes, counts %+v", len(body), n)
	}
}

// statementReplies answers each call with its next update_summary input, or with the error in its place.
type statementReplies struct {
	replies []any // a string (the input), an error or a *server.Response
	sent    []server.Request
}

func (s *statementReplies) send(_ context.Context, req server.Request) (*server.Response, error) {
	r := s.replies[len(s.sent)]
	s.sent = append(s.sent, req)
	switch r := r.(type) {
	case error:
		return nil, r
	case *server.Response:
		return r, nil
	}
	return &server.Response{StopReason: "tool_use", Content: []proto.ModelBlock{{Type: "tool_use", ID: "t", Name: statementsTool, Input: json.RawMessage(r.(string))}}}, nil
}

// TestEachChunksStatementsEditTheLastOnesBody: over a stretch of several chunks, each call forces the one tool, shows the
// body the call before left, numbered, and the result is every call's statements.
func TestEachChunksStatementsEditTheLastOnesBody(t *testing.T) {
	s := &statementReplies{replies: []any{
		`{"add":[{"heading":"Goal","text":"find the bug"},{"heading":"Next steps","text":"read a.go"}],"change":[],"end":[]}`,
		`{"add":[{"heading":"Done","text":"read a.go: no bug"}],"change":[],"end":[{"line":2,"quote":""}]}`}}
	sum := SummarizeStatements(context.Background(), s.send, "m-fast", nil, twoChunks(t), "")
	want := "## Goal\n- find the bug\n\n## Constraints\n(none)\n\n## Done\n- read a.go: no bug\n\n## In progress\n(none)\n\n## Decisions\n(none)\n\n## Files\n(none)\n\n## Next steps\n(none)"
	if sum.Body != want || sum.FellBack || !strings.Contains(sum.Text, want) || (sum.Statements != StatementCounts{Added: 3, Ended: 1, Unseen: 1}) {
		t.Fatalf("summary %+v", sum)
	}
	if len(s.sent) != 2 || !strings.Contains(s.sent[1].Messages[0].Content[0].Text, "## Next steps\n2: - read a.go") {
		t.Errorf("%d calls; the second was not shown the first's body numbered", len(s.sent))
	}
	for _, r := range s.sent {
		if r.ToolChoice != "any" || len(r.Tools) != 1 || r.Tools[0].Name != statementsTool || !json.Valid(r.Tools[0].InputSchema) ||
			r.System != statementsSystem || r.Model != "m-fast" || r.MaxTokens != summaryMaxTokens || r.Thinking {
			t.Errorf("request %+v", r)
		}
	}
}

// TestAFailedStatementsCallKeepsWhatTheOnesBeforeDid: whichever way the second call fails, the first one's lines stay and
// the summary says why it stopped.
func TestAFailedStatementsCallKeepsWhatTheOnesBeforeDid(t *testing.T) {
	first := `{"add":[{"heading":"Done","text":"from chunk one"}],"change":[],"end":[]}`
	for name, c := range map[string]struct {
		second any
		reason string
	}{
		"an error":    {errors.New("connection refused"), "chunk 2: connection refused"},
		"no call":     {&server.Response{StopReason: "end_turn", Content: []proto.ModelBlock{{Type: "text", Text: "all good"}}}, "has no update_summary call"},
		"cut off":     {&server.Response{StopReason: "max_tokens"}, "cut off"},
		"not its own": {`{"add":"everything"}`, "statements"},
	} {
		s := &statementReplies{replies: []any{first, c.second}}
		sum := SummarizeStatements(context.Background(), s.send, "m-fast", nil, twoChunks(t), oldBody)
		if !sum.FellBack || !strings.Contains(sum.Reason, c.reason) || !strings.Contains(sum.Body, "- from chunk one") ||
			!strings.Contains(sum.Body, "- Copy the mode with os.Chmod") || !strings.Contains(sum.Text, sum.Body) {
			t.Errorf("%s: %+v", name, sum)
		}
	}
	if sum := SummarizeStatements(context.Background(), nil, "", nil, session(t), oldBody); !sum.FellBack || sum.Reason != noSummaryModel || sum.Body != oldBody {
		t.Errorf("no model: %+v", sum)
	}
}

// TestALiveSummaryByStatements: with Config.SummaryStatements the live loop's summarizer call is the forced tool call, the
// compaction event records the edited body, and the log rebuilds the same request.
func TestALiveSummaryByStatements(t *testing.T) {
	h := maskHarness(t, false, 120,
		goinfertest.Calls("", "t1", "read", bigRead), goinfertest.Calls("", "t2", "read", bigRead),
		goinfertest.Calls("", "t3", "read", bigRead), goinfertest.Calls("", "t4", "read", bigRead),
		goinfertest.Calls("", "s1", statementsTool, `{"add":[{"heading":"Done","text":"read big.txt once"}],"change":[],"end":[]}`),
		goinfertest.Calls("", "t5", "read", bigRead), goinfertest.Says("done"))
	h.sess.cfg.Summarize, h.sess.cfg.SummaryStatements = true, true
	h.sess = New(h.sess.cfg)
	if _, err := h.sess.Turn(context.Background(), "read big.txt five times"); err != nil {
		t.Fatal(err)
	}
	comps := h.payloads(proto.EvCompaction)
	if len(comps) != 1 {
		t.Fatalf("%d compactions", len(comps))
	}
	if c := comps[0].(proto.Compaction); !strings.Contains(c.Body, "## Done\n- read big.txt once\n") || !strings.Contains(c.Summary, c.Body) || h.sess.body != c.Body {
		t.Errorf("compaction %+v", c)
	}
	forced := 0
	for _, r := range h.script.Requests {
		if strings.Contains(string(r), `"name":"`+statementsTool+`"`) && strings.Contains(string(r), `"tool_choice":{"type":"any"}`) {
			forced++
		}
	}
	if forced != 1 {
		t.Errorf("%d forced %s requests, want 1", forced, statementsTool)
	}
	h.checkRebuild(t)
}

func apply(t *testing.T, input, body, chunk string, n *StatementCounts) string {
	t.Helper()
	var st statements
	if err := json.Unmarshal([]byte(input), &st); err != nil {
		t.Fatal(err)
	}
	return st.apply(body, chunk, n)
}

// twoChunks is a stretch the summarizer reads in two calls.
func twoChunks(t *testing.T) []proto.Event {
	var pairs []any
	for range 6 {
		pairs = append(pairs, proto.EvToolFinished, finished("c", proto.OutcomeOK, strings.Repeat("output line\n", summaryItemBytes/12)))
	}
	return summaryLog(t, pairs...)
}
