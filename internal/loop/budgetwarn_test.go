package loop

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// globCalls is n responses that each make a different call, then an answer.
func globCalls(n int) []goinfertest.Reply {
	var out []goinfertest.Reply
	for i := range n {
		out = append(out, goinfertest.Calls("", fmt.Sprintf("g%d", i), "glob", fmt.Sprintf(`{"pattern":"*.%d"}`, i)))
	}
	return append(out, goinfertest.Says("ok"))
}

func warnings(h *harness) []proto.BudgetWarning {
	var out []proto.BudgetWarning
	for _, p := range h.payloads(proto.EvBudgetWarning) {
		out = append(out, p.(proto.BudgetWarning))
	}
	return out
}

// warnRun runs one turn of n calls under b, with budget_warning as given; later are the replies for turns after it.
func warnRun(t *testing.T, b Budget, n int, on bool, set func(*Config), later ...goinfertest.Reply) *harness {
	t.Helper()
	h := newHarness(t, b, append(globCalls(n), later...)...)
	h.sess.cfg.BudgetWarning = on
	if set != nil {
		set(&h.sess.cfg)
	}
	if stop, err := h.sess.Turn(context.Background(), "go"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("turn: %q, %v", stop, err)
	}
	h.checkRebuild(t)
	return h
}

// TestBudgetWarningNamesTheBudget: once a turn, when the first per-turn budget passes budgetWarnPercent, the request that
// follows carries the warning after the tool results, naming that budget and what is left.
func TestBudgetWarningNamesTheBudget(t *testing.T) {
	base := Budget{MaxRequests: 100, MaxToolCalls: 100, MaxWall: time.Hour, MaxTokens: 256, TurnTokens: 1 << 20,
		MaxErrors: 40, SessionTokens: 1 << 20, SessionToolCalls: 100}
	requests, calls, tokens := base, base, base
	requests.MaxRequests = 10
	calls.MaxToolCalls = 10
	tokens.TurnTokens = 1200 // the scripted server computes 120 a request
	for _, c := range []struct {
		name, budget, says string
		b                  Budget
		at                 int // the request (from 1) that carries the warning
		value, limit       float64
		set                func(*Config)
	}{
		{"requests", "requests", "2 of its 10 model requests are left, counting this one", requests, 9, 8, 10, nil},
		{"tool calls", "tool_calls", "2 of its 10 tool calls are left", calls, 9, 8, 10, nil},
		{"tokens", "tokens", "240 of its 1200 tokens are left", tokens, 9, 960, 1200, nil},
		{"wall time", "wall_ms", "of its 1h0m0s of time are left", base, 2, float64((55 * time.Minute).Milliseconds()),
			float64(time.Hour.Milliseconds()), func(cfg *Config) {
				start, asked := time.Unix(1000, 0), 0
				cfg.Now = func() time.Time {
					if asked++; asked == 1 {
						return start
					}
					return start.Add(55 * time.Minute)
				}
			}},
	} {
		h := warnRun(t, c.b, 9, true, c.set)
		got := warnings(h)
		if len(got) != 1 {
			t.Errorf("%s: %d warnings: %+v", c.name, len(got), got)
			continue
		}
		w := got[0]
		if w.Budget != c.budget || w.Value != c.value || w.Limit != c.limit || !strings.Contains(w.Text, c.says) {
			t.Errorf("%s: %+v", c.name, w)
		}
		for i, req := range h.script.Requests {
			if has := bytes.Contains(req, []byte(c.says)); has != (i+1 >= c.at) {
				t.Errorf("%s: request %d carries the warning: %v, want from request %d", c.name, i+1, has, c.at)
			}
		}
		msgs := h.sess.Conversation().Messages()
		for _, m := range msgs {
			for i, block := range m.Content {
				if block.Text == w.Text && (i == 0 || m.Content[0].Type != "tool_result") {
					t.Errorf("%s: the warning does not follow a tool result: %+v", c.name, m.Content)
				}
			}
		}
	}
}

// TestBudgetWarningOffChangesNoRequest: off, a turn that passes the fraction sends the bytes it sends with no budget near;
// on, the requests before the warning are those bytes too.
func TestBudgetWarningOffChangesNoRequest(t *testing.T) {
	b := testBudget
	b.MaxRequests, b.MaxToolCalls = 10, 20
	sent := func(b Budget, on bool) []string {
		h := warnRun(t, b, 9, on, nil)
		var out []string
		for _, r := range h.script.Requests {
			out = append(out, strings.ReplaceAll(string(r), h.ws.Root(), "ROOT"))
		}
		return out
	}
	far := b
	far.MaxRequests = 20
	want := sent(far, false)
	if off := sent(b, false); !reflect.DeepEqual(off, want) {
		t.Error("with budget_warning off, a budget passing its fraction changed a request")
	}
	on := sent(b, true)
	if !reflect.DeepEqual(on[:8], want[:8]) || reflect.DeepEqual(on[8], want[8]) {
		t.Error("with budget_warning on, the first difference is not the request that carries the warning")
	}
}

// TestBudgetWarningSurvivesResume: a session reopened from its log holds the warning once, where the live one has it,
// and its next turn, far from its budgets, adds none.
func TestBudgetWarningSurvivesResume(t *testing.T) {
	b := testBudget
	b.MaxRequests, b.MaxToolCalls = 10, 20
	h := warnRun(t, b, 9, true, nil, goinfertest.Calls("", "n1", "glob", `{"pattern":"*.z"}`), goinfertest.Says("done"))
	evs, err := h.st.Events("s_test", 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Resume(h.sess.cfg, evs)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Conversation().Messages(), h.sess.Conversation().Messages()) {
		t.Fatal("the resumed conversation is not the live one")
	}
	if stop, err := r.Turn(context.Background(), "again"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("resumed turn: %q, %v", stop, err)
	}
	last := h.script.Requests[len(h.script.Requests)-1]
	if n := bytes.Count(last, []byte("model requests are left")); n != 1 || len(warnings(h)) != 1 {
		t.Fatalf("after the resume: %d copies in the request, %d events", n, len(warnings(h)))
	}
}
