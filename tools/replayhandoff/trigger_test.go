package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
)

func TestTriggerFire(t *testing.T) {
	r3 := trigger{name: "R3", kind: 'R', k: 3}
	g2 := trigger{name: "G2", kind: 'G', k: 2}
	type st = step
	cases := []struct {
		name    string
		tr      trigger
		steps   []step
		seen    []int
		explore bool
		want    int
	}{
		{"R3 met in request 2's results fires before 3", r3,
			[]st{{calls: 1, repeats: 1}, {calls: 1, repeats: 3}, {calls: 1}}, nil, true, 3},
		{"R3 below k never fires", r3,
			[]st{{calls: 1, repeats: 2}, {calls: 1, repeats: 2}}, nil, true, 0},
		{"an edit in the same results stops it in the explore phase", r3,
			[]st{{calls: 1}, {calls: 2, repeats: 3, edited: true}, {calls: 1}}, nil, true, 0},
		{"without the explore condition it fires after an edit", r3,
			[]st{{calls: 1, edited: true}, {calls: 1, repeats: 3}, {calls: 1}}, nil, false, 3},
		{"met in the last request with a tool call: the loop would go on", r3,
			[]st{{calls: 1}, {calls: 1, repeats: 4}}, nil, true, 3},
		{"met in the last request with no tool call: the turn ended", g2,
			[]st{{calls: 1}, {calls: 1}, {calls: 1}, {calls: 0}}, []int{0, 5, 5, 5}, true, 0},
		{"G2: gold in request 2, then 3 and 4 apply nothing: fires before 5", g2,
			[]st{{calls: 1}, {calls: 1}, {calls: 1}, {calls: 1}, {calls: 1}}, []int{0, 5, 5, 5, 5}, true, 5},
		{"G2 never sees gold", g2,
			[]st{{calls: 1}, {calls: 1}, {calls: 1}, {calls: 1}}, []int{0, 0, 0, 0}, true, 0},
		{"G2 explore: an edit before the streak ends it", g2,
			[]st{{calls: 1}, {calls: 1}, {calls: 1, edited: true}, {calls: 1}, {calls: 1}}, []int{0, 5, 5, 5, 5}, true, 0},
		{"G2 not explore: the edit restarts the streak", g2,
			[]st{{calls: 1}, {calls: 1}, {calls: 1, edited: true}, {calls: 1}, {calls: 1}, {calls: 1}}, []int{0, 5, 5, 5, 5, 5}, false, 6},
	}
	for _, c := range cases {
		if got := c.tr.fire(c.steps, c.seen, c.explore); got != c.want {
			t.Errorf("%s: fire = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestPickAndGates(t *testing.T) {
	mk := func(pass, passFired, fail, failFired, failGold, fireSum int) *trigTally {
		return &trigTally{pass: pass, passFired: passFired, fail: fail, failFired: failFired, failGold: failGold, fireSum: fireSum}
	}
	tallies := []*trigTally{
		mk(10, 3, 10, 9, 9, 90), // (a) 70%: fails
		mk(10, 2, 10, 6, 5, 60), // passes, (c) 60%, mean 10
		mk(10, 1, 10, 6, 6, 48), // passes, (c) 60%, mean 8: wins the tie
		mk(10, 0, 10, 4, 4, 40), // (c) 40%: fails
		mk(10, 0, 10, 8, 5, 80), // (b) 62.5%: fails
	}
	want := []bool{false, true, true, false, false}
	for i, tt := range tallies {
		if got := tt.passes(); got != want[i] {
			a, b, c := tt.shares()
			t.Errorf("tally %d: passes = %v, want %v (a %.2f b %.2f c %.2f)", i, got, want[i], a, b, c)
		}
	}
	if got := pick(tallies); got != 2 {
		t.Errorf("pick = %d, want 2", got)
	}
	if got := pick(tallies[3:]); got != -1 {
		t.Errorf("pick with none passing = %d, want -1", got)
	}
}

func TestParseTriggers(t *testing.T) {
	got, err := parseTriggers("R3, R5,G4,G6")
	if err != nil || len(got) != 4 || got[1].kind != 'R' || got[1].k != 5 || got[3].kind != 'G' || got[3].k != 6 {
		t.Errorf("parseTriggers = %+v, %v", got, err)
	}
	for _, bad := range []string{"", "X3", "R", "G0", "R-1"} {
		if _, err := parseTriggers(bad); err == nil {
			t.Errorf("parseTriggers(%q) = nil error", bad)
		}
	}
}

// TestReadStepsRepeats checks readSteps counts unchanged repeats as loop.RepeatGuard does: the same call (key order
// ignored) with the same result counts up, a changed result starts again, and a call in between does not reset it.
func TestReadStepsRepeats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	a := json.RawMessage(`{"path":"x.go","limit":5}`)
	b := json.RawMessage(`{"limit":5, "path":"x.go"}`)
	other := json.RawMessage(`{"pattern":"F"}`)
	writeEvents(t, path, []any{
		proto.UserMessage{},
		proto.RequestSent{Request: 1},
		proto.ToolCall{ID: "1", Name: "read", Input: a},
		proto.ToolFinished{ID: "1", Outcome: proto.OutcomeOK, Result: "A"},
		proto.RequestSent{Request: 2},
		proto.ToolCall{ID: "2", Name: "read", Input: b},
		proto.ToolFinished{ID: "2", Outcome: proto.OutcomeOK, Result: "A"},
		proto.ToolCall{ID: "3", Name: "grep", Input: other},
		proto.ToolFinished{ID: "3", Outcome: proto.OutcomeOK, Result: "g"},
		proto.RequestSent{Request: 3},
		proto.ToolCall{ID: "4", Name: "read", Input: a},
		proto.ToolFinished{ID: "4", Outcome: proto.OutcomeOK, Result: "A"},
		proto.RequestSent{Request: 4},
		proto.ToolCall{ID: "5", Name: "read", Input: a},
		proto.ToolFinished{ID: "5", Outcome: proto.OutcomeOK, Result: "B"},
		proto.RequestSent{Request: 5},
		proto.ToolCall{ID: "6", Name: "read", Input: a},
		proto.ToolFinished{ID: "6", Outcome: proto.OutcomeOK, Result: "B"},
	})
	got, err := readSteps(path, true)
	if err != nil {
		t.Fatal(err)
	}
	var reps []int
	for _, s := range got {
		reps = append(reps, s.repeats)
	}
	if want := []int{0, 1, 2, 0, 1}; !slices.Equal(reps, want) {
		t.Errorf("repeats by request = %v, want %v", reps, want)
	}
}
