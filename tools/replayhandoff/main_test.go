package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

func TestPlace(t *testing.T) {
	const budget = 8000
	cases := []struct {
		name  string
		steps []step
		want  handoff
	}{
		{"edits before the budget: never fires",
			[]step{{prompt: 1500}, {prompt: 6000, edited: true}, {prompt: 9000}}, handoff{FirstEdit: 2}},
		{"edit in the request that crosses the budget: fires first",
			[]step{{prompt: 1500}, {prompt: 8500, edited: true}}, handoff{Fire: 2, FirstEdit: 2}},
		{"the budget itself fires",
			[]step{{prompt: 1500}, {prompt: 8000}, {prompt: 9000, edited: true}}, handoff{Fire: 2, FirstEdit: 3}},
		{"never edits, never reaches the budget",
			[]step{{prompt: 1500}, {prompt: 7999}}, handoff{}},
		{"an unreported prompt counts as at the budget",
			[]step{{prompt: 1500}, {prompt: 0}}, handoff{Fire: 2, Unreported: true}},
		{"an unreported prompt after the first edit does not fire",
			[]step{{prompt: 1500, edited: true}, {prompt: 0}}, handoff{FirstEdit: 1}},
	}
	for _, c := range cases {
		if got := place(c.steps, budget); got != c.want {
			t.Errorf("%s: place = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestGoldBy(t *testing.T) {
	seen := []int{0, 0, 3, 3}
	cases := []struct {
		fire int
		want bool
	}{
		{0, true},  // never fires: by the run's end
		{3, false}, // fires before request 3: requests 1 and 2 saw no gold
		{4, true},  // request 3's results saw gold
		{1, false}, // fires before the first request
	}
	for _, c := range cases {
		if got := goldBy(seen, c.fire); got != c.want {
			t.Errorf("goldBy(%v, %d) = %v, want %v", seen, c.fire, got, c.want)
		}
	}
	if goldBy(nil, 0) {
		t.Error("goldBy(nil, 0) = true, want false")
	}
}

func TestTallyShares(t *testing.T) {
	var ta tally
	ta.add(true, handoff{FirstEdit: 2}, true)          // edited first
	ta.add(true, handoff{Fire: 3, FirstEdit: 5}, true) // interrupted
	ta.add(false, handoff{Fire: 4}, true)
	ta.add(false, handoff{Fire: 4}, false)
	ta.add(false, handoff{FirstEdit: 2}, true) // never fires; gold by the end
	want := tally{pass: 2, passEditedFirst: 1, passFired: 1, fail: 3, failGold: 2, failFired: 2, failFiredGold: 1}
	if ta != want {
		t.Errorf("tally = %+v, want %+v", ta, want)
	}
}

// TestReadSteps checks that steps line up with ScoreContext's (request 0 skipped), that prompts come from usage, and
// that only an ok edit or write marks its request edited.
func TestReadSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	in := json.RawMessage(`{}`)
	writeEvents(t, path, []any{
		proto.RequestSent{Request: 1},
		proto.Usage{Request: 1, Prompt: 1500},
		proto.ToolCall{ID: "a", Name: "edit", Input: in},
		proto.ToolFinished{ID: "a", Outcome: proto.OutcomeError},
		proto.ToolCall{ID: "b", Name: "bash", Input: in},
		proto.ToolFinished{ID: "b", Outcome: proto.OutcomeOK},
		proto.RequestSent{Request: 0},
		proto.Usage{Request: 0, Prompt: 99},
		proto.RequestSent{Request: 2},
		proto.Usage{Request: 2, Prompt: 6000},
		proto.ToolCall{ID: "c", Name: "write", Input: in},
		proto.ToolFinished{ID: "c", Outcome: proto.OutcomeOK},
		proto.RequestSent{Request: 3},
	})
	got, err := readSteps(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []step{{request: 1, prompt: 1500}, {request: 2, prompt: 6000, edited: true}, {request: 3}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readSteps = %+v, want %+v", got, want)
	}
}

func writeEvents(t *testing.T, path string, evs []any) {
	t.Helper()
	var b strings.Builder
	ts := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for i, p := range evs {
		var typ proto.EventType
		for k, spec := range proto.EventTypes {
			if spec.Payload == reflect.TypeOf(p) {
				typ = k
				break
			}
		}
		ev, err := proto.NewEvent(int64(i+1), ts.Add(time.Duration(i)*time.Second), typ, 0, p)
		if err != nil {
			t.Fatalf("NewEvent(%d): %v", i, err)
		}
		line, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
