package loop

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

const tokenBudgetRead = `{"path":"mcp/token_budget.go"}`

// handoffFindings is a findings call naming the harness's one symbol.
const handoffFindings = `{"symbols":[{"path":"mcp/token_budget.go","name":"applyTokenBudget"}],"problem":"the budget is not applied",` +
	`"plan":["apply it in applyTokenBudget"],"ruled_out":"the caller"}`

// handoffHarness runs a turn whose model reads one file the same way again and again, with the handoff on, the findings
// tool in the set and budgetSymbols for the re-read. Four reads make three unchanged repeats: the handoff is due before
// request 5.
func handoffHarness(t *testing.T, replies ...goinfertest.Reply) *harness {
	t.Helper()
	h := newHarness(t, Budget{}, replies...)
	h.sess.cfg.Handoff = true
	h.sess.cfg.Tools = tools.New(tools.Options{Findings: true})
	h.sess.cfg.Symbols = budgetSymbols{}
	h.sess = New(h.sess.cfg)
	return h
}

func fourReads() []goinfertest.Reply {
	return []goinfertest.Reply{
		goinfertest.Calls("", "t1", "read", tokenBudgetRead), goinfertest.Calls("", "t2", "read", tokenBudgetRead),
		goinfertest.Calls("", "t3", "read", tokenBudgetRead), goinfertest.Calls("", "t4", "read", tokenBudgetRead),
	}
}

func handoffs(h *harness) []proto.Compaction {
	var out []proto.Compaction
	for _, p := range h.payloads(proto.EvCompaction) {
		if c := p.(proto.Compaction); c.Trigger == HandoffTrigger {
			out = append(out, c)
		}
	}
	return out
}

// requestBody is one request the scripted server received, decoded.
type requestBody struct {
	System     json.RawMessage   `json:"system"`
	Tools      json.RawMessage   `json:"tools"`
	ToolChoice json.RawMessage   `json:"tool_choice"`
	MaxTokens  int               `json:"max_tokens"`
	Messages   []json.RawMessage `json:"messages"`
}

func decodeRequest(t *testing.T, raw json.RawMessage) requestBody {
	t.Helper()
	var b requestBody
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// TestTheHandoffFiresAtTheThirdRepeat: after the third unchanged repeat, one request forces findings with the history
// and the ask at its end; the next request carries one message, the task word for word, the findings and the current
// code of the named symbol, with the system prompt and tools byte for byte those of the first request; it is recorded
// as a handoff compaction that rebuilds the same request, and a resumed session holds the live one's state.
func TestTheHandoffFiresAtTheThirdRepeat(t *testing.T) {
	const task = "apply the token budget"
	h := handoffHarness(t, append(fourReads(),
		goinfertest.Calls("", "f1", tools.FindingsTool, handoffFindings), // the findings request
		goinfertest.Says("done"))...)
	if _, err := h.sess.Turn(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if n := len(h.script.Requests); n != 6 {
		t.Fatalf("%d requests, want 4 reads, the findings request and one after the handoff", n)
	}
	first, ask, after := decodeRequest(t, h.script.Requests[0]), decodeRequest(t, h.script.Requests[4]), decodeRequest(t, h.script.Requests[5])
	if string(ask.ToolChoice) != `{"type":"tool","name":"findings"}` || ask.MaxTokens > findingsMaxTokens ||
		!strings.Contains(string(ask.Messages[len(ask.Messages)-1]), "stop exploring. Call findings now") || len(ask.Messages) != 9 {
		t.Errorf("the findings request: tool_choice %s, max_tokens %d, %d messages", ask.ToolChoice, ask.MaxTokens, len(ask.Messages))
	}
	if string(first.System) != string(after.System) || string(first.Tools) != string(after.Tools) {
		t.Error("the system prompt or the tool list changed across the handoff")
	}
	if len(after.Messages) != 1 {
		t.Fatalf("%d messages after the handoff, want 1", len(after.Messages))
	}
	var msg struct {
		Content []struct{ Text string } `json:"content"`
	}
	json.Unmarshal(after.Messages[0], &msg)
	text := msg.Content[0].Text
	for _, want := range []string{"Repository: ", handoffFrame + "## Task\n\n" + task, "## Findings\n\nProblem: the budget is not applied",
		"Symbols: mcp/token_budget.go applyTokenBudget", "1. apply it in applyTokenBudget", "Ruled out: the caller",
		"## Current code\n\nmcp/token_budget.go:3-3 applyTokenBudget\n     3\tfunc applyTokenBudget() {}"} {
		if !strings.Contains(text, want) {
			t.Errorf("the handoff message lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "## Anchors") || strings.Contains(text, "stop exploring") {
		t.Errorf("the handoff message carries the anchors or the ask:\n%s", text)
	}
	cs := handoffs(h)
	if len(cs) != 1 || cs[0].Request != 5 || cs[0].Summary == "" || cs[0].After != len(cs[0].Summary) {
		t.Fatalf("handoff compactions %+v", cs)
	}
	var zero int
	for _, p := range h.payloads(proto.EvRequestSent) {
		if p.(proto.RequestSent).Request == 0 {
			zero++
		}
	}
	if zero != 1 {
		t.Errorf("%d requests numbered 0, want the findings request alone", zero)
	}
	h.checkRebuild(t)
	evs, _ := h.st.Events("s_test", 0)
	live := h.sess.Conversation()
	re, err := Rebuild(evs, h.ws.Root(), *live)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(live.Request())
	b, _ := json.Marshal(re.Request())
	if string(a) != string(b) {
		t.Error("the rebuilt request's bytes differ from the live one's")
	}
	r, err := Resume(h.sess.cfg, evs)
	if err != nil {
		t.Fatal(err)
	}
	if r.summarizedTo != h.sess.summarizedTo || r.body != h.sess.body || !reflect.DeepEqual(r.cuts, h.sess.cuts) {
		t.Errorf("resumed: to %d, cuts %+v; live: to %d, cuts %+v", r.summarizedTo, r.cuts, h.sess.summarizedTo, h.sess.cuts)
	}
}

// TestTheHandoffFallsBackToTheAnchors: a findings request answered without findings leaves the anchor list in their
// place, after the task.
func TestTheHandoffFallsBackToTheAnchors(t *testing.T) {
	h := handoffHarness(t, append(fourReads(), goinfertest.Says("no findings"), goinfertest.Says("done"))...)
	if _, err := h.sess.Turn(context.Background(), "apply the token budget"); err != nil {
		t.Fatal(err)
	}
	cs := handoffs(h)
	if len(cs) != 1 {
		t.Fatalf("%d handoffs, want 1", len(cs))
	}
	if s := cs[0].Summary; !strings.Contains(s, "## Task\n\napply the token budget") ||
		!strings.Contains(s, "## Anchors (exact)\n\nPaths: mcp/token_budget.go") || strings.Contains(s, "## Findings") {
		t.Errorf("the fallback message:\n%s", s)
	}
	h.checkRebuild(t)
}

// TestTheHandoffNamesNoSymbolItCannotResolve: findings whose symbols do not resolve keep the findings and put the anchors
// where the code would be.
func TestTheHandoffNamesNoSymbolItCannotResolve(t *testing.T) {
	h := handoffHarness(t, append(fourReads(),
		goinfertest.Calls("", "f1", tools.FindingsTool, `{"symbols":[{"path":"x.go","name":"Missing"}],"problem":"p","plan":["q"]}`),
		goinfertest.Says("done"))...)
	if _, err := h.sess.Turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	cs := handoffs(h)
	if len(cs) != 1 || !strings.Contains(cs[0].Summary, "## Findings") || !strings.Contains(cs[0].Summary, "## Anchors (exact)") ||
		strings.Contains(cs[0].Summary, "## Current code") {
		t.Fatalf("handoffs %+v", cs)
	}
}

// TestTheHandoffAsksNothingWithoutRoom: with too little of the window left for a findings reply, no findings request
// goes out and the anchors stand in.
func TestTheHandoffAsksNothingWithoutRoom(t *testing.T) {
	h := handoffHarness(t, append(fourReads(), goinfertest.Says("done"))...)
	h.script.Window = 300 // the scripted prompt is 100 tokens: the room after the margin is under findingsMinTokens
	if _, err := h.sess.Turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if n := len(h.script.Requests); n != 5 {
		t.Fatalf("%d requests, want 5: no findings request", n)
	}
	if cs := handoffs(h); len(cs) != 1 || !strings.Contains(cs[0].Summary, "## Anchors (exact)") {
		t.Fatalf("handoffs %+v", cs)
	}
}

// TestTheHandoffRunsOnceATurn: repeats after a handoff do not hand off again in the same turn.
func TestTheHandoffRunsOnceATurn(t *testing.T) {
	replies := append(fourReads(), goinfertest.Calls("", "f1", tools.FindingsTool, handoffFindings))
	replies = append(replies, goinfertest.Calls("", "t5", "read", tokenBudgetRead), goinfertest.Calls("", "t6", "read", tokenBudgetRead),
		goinfertest.Calls("", "t7", "read", tokenBudgetRead), goinfertest.Calls("", "t8", "read", tokenBudgetRead),
		goinfertest.Calls("", "t9", "read", tokenBudgetRead), goinfertest.Says("done"))
	h := handoffHarness(t, replies...)
	h.sess.cfg.Budget.MaxRequests, h.sess.cfg.Budget.MaxToolCalls = 20, 20 // the test budget's 8 would end the turn first
	h.sess = New(h.sess.cfg)
	if _, err := h.sess.Turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if n := len(handoffs(h)); n != 1 {
		t.Errorf("%d handoffs in one turn, want 1", n)
	}
	if h.script.Left() != 0 {
		t.Errorf("%d replies left: a second findings request was not expected, but every reply was", h.script.Left())
	}
	h.checkRebuild(t)
}

// TestHandoffOffChangesNothing: with Handoff off, the same turn makes no findings request and no compaction, and the
// tool list has no findings tool.
func TestHandoffOffChangesNothing(t *testing.T) {
	h := newHarness(t, Budget{}, append(fourReads(), goinfertest.Says("done"))...)
	if _, err := h.sess.Turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if n := len(h.payloads(proto.EvCompaction)); n != 0 || len(h.script.Requests) != 5 {
		t.Errorf("%d compactions, %d requests", n, len(h.script.Requests))
	}
	if strings.Contains(string(decodeRequest(t, h.script.Requests[0]).Tools), `"findings"`) {
		t.Error("the findings tool is listed with Handoff off")
	}
}

// TestHandoffStateWaitsForAChange: a turn that changed a file never hands off; a repeat count under HandoffRepeats is
// not due; and ready fires once.
func TestHandoffStateWaitsForAChange(t *testing.T) {
	var h handoffState
	h.repeat(HandoffRepeats - 1)
	if h.ready() {
		t.Error("due under HandoffRepeats")
	}
	h.repeat(HandoffRepeats)
	if !h.ready() || h.ready() {
		t.Error("ready did not fire exactly once")
	}
	h.repeat(HandoffRepeats + 1)
	if h.ready() {
		t.Error("a second handoff in the turn")
	}
	cases := []struct {
		name  string
		input string
		ran   tools.Result
		want  bool
	}{
		{"edit", `{}`, tools.Result{}, true},
		{"edit", `{}`, tools.Result{IsError: true}, false},
		{"write", `{}`, tools.Result{}, true},
		{"bash", `{"command":"sed -i 's/a/b/' x.go"}`, tools.Result{IsError: true}, true},
		{"bash", `{"command":"go test ./..."}`, tools.Result{}, false},
		{"read", `{"path":"x.go"}`, tools.Result{}, false},
	}
	for _, c := range cases {
		var s handoffState
		s.observe(c.name, json.RawMessage(c.input), c.ran)
		s.repeat(HandoffRepeats)
		if s.changed != c.want || s.ready() == c.want {
			t.Errorf("%s %s (error %v): changed %v, want %v", c.name, c.input, c.ran.IsError, s.changed, c.want)
		}
	}
}

// TestAnEditBeforeTheRepeatsKeepsTheHandoffOff: through the loop, a turn that changed a file does not hand off when it
// later repeats a call: the handoff is for the explore phase.
func TestAnEditBeforeTheRepeatsKeepsTheHandoffOff(t *testing.T) {
	h := handoffHarness(t, append([]goinfertest.Reply{
		goinfertest.Calls("", "r1", "read", tokenBudgetRead),
		goinfertest.Calls("", "e1", "edit", `{"path":"mcp/token_budget.go","old_string":"func applyTokenBudget() {}","new_string":"func applyTokenBudget() {}\n"}`),
	}, append(fourReads(), goinfertest.Says("done"))...)...)
	h.sess.cfg.Tools = tools.New(tools.Options{Write: true, Findings: true})
	h.sess.cfg.Mode = proto.ModeAuto
	h.sess.cfg.Perms = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH"), Sandboxed: true}
	h.sess.cfg.Budget.MaxRequests, h.sess.cfg.Budget.MaxToolCalls = 20, 20
	h.sess = New(h.sess.cfg)
	if _, err := h.sess.Turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if f := h.finished("e1"); f.Outcome != proto.OutcomeOK {
		t.Fatalf("the edit did not apply: %+v", f)
	}
	if n := len(handoffs(h)); n != 0 || h.script.Left() != 0 {
		t.Errorf("%d handoffs, %d replies left: the edit should keep the handoff off", n, h.script.Left())
	}
}
