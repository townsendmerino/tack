package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

var longBudget = Budget{MaxRequests: 40, MaxToolCalls: 40, MaxWall: time.Minute, MaxTokens: 256, TurnTokens: 1 << 20,
	MaxErrors: 40, SessionTokens: 1 << 20, SessionToolCalls: 100}

// cycleRun runs one turn of calls, one a response, with stop_cycles as given, and returns how it stopped and how many
// calls ran. A call is "read X" or "grep X" (the same result each time) or "change" (a write of token_budget.go, the same
// call each time, which must succeed: read it first); calls joined by " + " come in one response.
func cycleRun(t *testing.T, on bool, calls ...string) (string, int) {
	t.Helper()
	var replies []goinfertest.Reply
	var changes []string // the ids of the "change" calls
	for i, response := range calls {
		var triples []string
		for j, c := range strings.Split(response, " + ") {
			name, arg, _ := strings.Cut(c, " ")
			var input map[string]string
			switch name {
			case "read":
				input = map[string]string{"path": "mcp/" + arg + ".go"}
			case "grep":
				input = map[string]string{"pattern": arg}
			case "change":
				name, input = "write", map[string]string{"path": "mcp/token_budget.go", "content": "package mcp\n"}
				changes = append(changes, fmt.Sprintf("c%d_%d", i, j))
			}
			in, _ := json.Marshal(input)
			triples = append(triples, fmt.Sprintf("c%d_%d", i, j), name, string(in))
		}
		replies = append(replies, goinfertest.Calls("", triples...))
	}
	h := newHarness(t, longBudget, append(replies, goinfertest.Says("ok"))...)
	for _, f := range []string{"a", "b", "c", "d", "e"} {
		os.WriteFile(h.ws.Root()+"/mcp/"+f+".go", []byte("package mcp // "+f+"\n"), 0o644)
	}
	cfg := h.sess.cfg
	cfg.Tools = tools.New(tools.Options{Write: true})
	cfg.Perms, cfg.Mode = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH")}, proto.ModeAsk
	cfg.Approve = &approver{answer: Approval{Allow: true}}
	cfg.StopCycles = on
	h.sess = New(cfg)
	stop, err := h.sess.Turn(context.Background(), "go")
	if err != nil {
		t.Fatal(err)
	}
	h.checkRebuild(t)
	for _, id := range changes {
		if fin := h.finished(id); fin.ID != "" && fin.Outcome != proto.OutcomeOK { // one the turn never reached has no ID
			t.Fatalf("the change did not happen: %s", fin.Result)
		}
	}
	return stop, len(h.payloads(proto.EvToolFinished))
}

// repeated is seq n times over.
func repeated(n int, seq ...string) []string {
	var out []string
	for range n {
		out = append(out, seq...)
	}
	return out
}

// TestStopCycles: a sequence of 2 to 4 calls answered the same every time ends the turn when it has run CycleRounds
// times; a changing result, a change to a file, a period of 5 and the setting off let it run.
func TestStopCycles(t *testing.T) {
	for _, c := range []struct {
		name  string
		on    bool
		calls []string
		stop  string
		ran   int
	}{
		{"A-B", true, repeated(5, "read a", "read b"), proto.StopCycleLoop, 6},
		{"A-B-C", true, repeated(5, "read a", "read b", "grep zzz"), proto.StopCycleLoop, 9},
		{"A-B-C-D", true, repeated(4, "read a", "read b", "read c", "read d"), proto.StopCycleLoop, 12},
		{"A-A-B", true, repeated(5, "read a", "read a", "read b"), proto.StopCycleLoop, 9},
		{"a cycle after other work", true, append([]string{"read c", "read d", "read e"}, repeated(5, "read a", "read b")...), proto.StopCycleLoop, 9},
		{"period 5", true, repeated(3, "read a", "read b", "read c", "read d", "read e"), proto.StopEndTurn, 15},
		{"a write inside", true, append([]string{"read token_budget"}, repeated(4, "read a", "change", "read b")...), proto.StopEndTurn, 13},
		{"one call repeated is stop_repeats'", true, repeated(8, "read a"), proto.StopEndTurn, 8},
		{"two rounds", true, repeated(2, "read a", "read b"), proto.StopEndTurn, 4},
		{"a change in the response that completes a cycle", true, append([]string{"read token_budget", "read a", "read b", "read a", "read b", "read a"}, "read b + change"), proto.StopEndTurn, 8},
		{"off", false, repeated(5, "read a", "read b"), proto.StopEndTurn, 10},
	} {
		if stop, ran := cycleRun(t, c.on, c.calls...); stop != c.stop || ran != c.ran {
			t.Errorf("%s: stopped %q after %d calls, want %q after %d", c.name, stop, ran, c.stop, c.ran)
		}
	}
}

// TestCycleGuard: what the guard counts, at the values a turn cannot easily script.
func TestCycleGuard(t *testing.T) {
	// feed returns the call (from 1) at which the guard saw a cycle, and its period; 0, 0 for never.
	feed := func(calls ...string) (int, int) {
		var g cycleGuard
		for i, c := range calls {
			key, result, _ := strings.Cut(c, "=")
			if p := g.observe(key, result); p > 0 {
				return i + 1, p
			}
		}
		return 0, 0
	}
	for _, c := range []struct {
		name       string
		calls      []string
		at, period int
	}{
		{"one result changes each round", []string{"a=1", "b=1", "a=1", "b=2", "a=1", "b=3", "a=1", "b=4"}, 0, 0},
		{"the results settle", []string{"a=1", "b=1", "a=1", "b=2", "a=1", "b=2", "a=1", "b=2"}, 8, 2},
		{"one call, two results in turn", []string{"a=1", "a=2", "a=1", "a=2", "a=1", "a=2"}, 0, 0},
		{"one call, one result", repeated(20, "a=1"), 0, 0},
		{"period 4", repeated(3, "a=1", "b=1", "a=1", "c=1"), 12, 4},
		{"period 5", repeated(4, "a=1", "b=1", "c=1", "d=1", "e=1"), 0, 0},
	} {
		if at, period := feed(c.calls...); at != c.at || period != c.period {
			t.Errorf("%s: at call %d with period %d, want %d and %d", c.name, at, period, c.at, c.period)
		}
	}
	if !slices.Equal([]int{minCyclePeriod, maxCyclePeriod, CycleRounds}, []int{2, 4, 3}) {
		t.Error("the periods or rounds changed: change this test's cases with them")
	}
}

// TestChangedAFile: which calls empty the cycle guard.
func TestChangedAFile(t *testing.T) {
	for _, c := range []struct {
		name, tool string
		ran        tools.Result
		want       bool
	}{
		{"an edit that succeeded", "edit", tools.Result{State: "s"}, true},
		{"a write that succeeded", "write", tools.Result{State: "s"}, true},
		{"an edit that failed", "edit", tools.Result{State: "s", IsError: true}, false},
		{"a command with a redirection", "bash", tools.Result{Wrote: []string{"/w/out"}}, true},
		{"a failed command with a redirection", "bash", tools.Result{Wrote: []string{"/w/out"}, IsError: true}, true},
		{"a command without one", "bash", tools.Result{}, false},
		{"a read", "read", tools.Result{State: "s"}, false},
	} {
		if got := changedAFile(c.tool, c.ran); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
