package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/eval/pilot"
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
// which finished calls mark their request edited: an ok edit or write always; a bash call that writes a file only under
// shellEdits, whether it ended ok or in error; never a failed edit or a bash call that only reads.
func TestReadSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	in := json.RawMessage(`{}`)
	cmd := func(c string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": c})
		return b
	}
	writeEvents(t, path, []any{
		proto.RequestSent{Request: 1},
		proto.Usage{Request: 1, Prompt: 1500},
		proto.ToolCall{ID: "a", Name: "edit", Input: in},
		proto.ToolFinished{ID: "a", Outcome: proto.OutcomeError},
		proto.ToolCall{ID: "b", Name: "bash", Input: cmd("grep -n foo a.go > /dev/null")},
		proto.ToolFinished{ID: "b", Outcome: proto.OutcomeOK},
		proto.RequestSent{Request: 0},
		proto.Usage{Request: 0, Prompt: 99},
		proto.RequestSent{Request: 2},
		proto.Usage{Request: 2, Prompt: 6000},
		proto.ToolCall{ID: "c", Name: "bash", Input: cmd("sed -i 's/a/b/' a.go && go test ./...")},
		proto.ToolFinished{ID: "c", Outcome: proto.OutcomeError},
		proto.RequestSent{Request: 3},
		proto.Usage{Request: 3, Prompt: 7000},
		proto.ToolCall{ID: "d", Name: "write", Input: in},
		proto.ToolFinished{ID: "d", Outcome: proto.OutcomeOK},
		proto.RequestSent{Request: 4},
	})
	for _, c := range []struct {
		shell bool
		want  []step
	}{
		{true, []step{{request: 1, prompt: 1500, calls: 2, shells: 1}, {request: 2, prompt: 6000, edited: true, calls: 1, shells: 1, shellWrites: 1}, {request: 3, prompt: 7000, edited: true, calls: 1}, {request: 4}}},
		{false, []step{{request: 1, prompt: 1500, calls: 2, shells: 1}, {request: 2, prompt: 6000, calls: 1, shells: 1, shellWrites: 1}, {request: 3, prompt: 7000, edited: true, calls: 1}, {request: 4}}},
	} {
		got, err := readSteps(path, c.shell)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("readSteps(shellEdits=%v) = %+v, want %+v", c.shell, got, c.want)
		}
	}
}

func TestShellWrites(t *testing.T) {
	cases := map[string]bool{
		"cat a.go":                              false,
		"grep -rn foo . > /dev/null 2>&1":       false,
		"go test ./... > /tmp/out.txt":          false,
		"go test ./... 2>&1 | tee /tmp/log":     false,
		"sed -n '1,20p' a.go":                   false,
		"perl -Mstrict -ne 'print' a.go":        false,
		"go build ./... >&2":                    false,
		"git diff":                              false,
		"go test ./...":                         false,
		"echo x > a.go":                         true,
		"printf '%s' x >> notes.txt":            true,
		"cat > a.go <<'EOF'\npackage a\nEOF":    true,
		"sed -i 's/a/b/' a.go":                  true,
		"sed -Ei.bak 's/a/b/' a.go":             true,
		"perl -pi -e 's/a/b/' a.go":             true,
		"echo x | tee a.go":                     true,
		"patch -p1 < fix.diff":                  true,
		"git apply fix.diff":                    true,
		"git -C . checkout -- a.go":             true,
		"cp a.go b.go":                          true,
		"gofmt -w a.go":                         true,
		"go mod tidy":                           true,
		"dd if=/dev/zero of=a.bin count=1":      true,
		"echo x > \"$F\"":                       true, // a target the replay cannot read counts
		"cd sub && go vet ./... && echo ok > r": true,
	}
	for cmd, want := range cases {
		if got := shellWrites(cmd); got != want {
			t.Errorf("shellWrites(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// TestGoldByIndexMatchesScoreContext pins goldBy's meaning on the same event file both readers scan: a handoff that
// fires before request k sees only the results of requests 1 to k-1, and a summarizer's request 0 shifts neither.
func TestGoldByIndexMatchesScoreContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	read := func(off, lim int) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"path": "a.go", "offset": off, "limit": lim})
		return b
	}
	writeEvents(t, path, []any{
		proto.RequestSent{Request: 1},
		proto.Usage{Request: 1, Prompt: 1000},
		proto.ToolCall{ID: "r1", Name: "read", Input: read(1, 2)},
		proto.ToolFinished{ID: "r1", Outcome: proto.OutcomeOK, Result: "1\tpackage a\n2\t"},
		proto.RequestSent{Request: 0},
		proto.Usage{Request: 0, Prompt: 50},
		proto.RequestSent{Request: 2},
		proto.Usage{Request: 2, Prompt: 3000},
		proto.ToolCall{ID: "r2", Name: "read", Input: read(5, 2)},
		proto.ToolFinished{ID: "r2", Outcome: proto.OutcomeOK, Result: "5\tfunc F() {\n6\t}"},
		proto.RequestSent{Request: 3},
		proto.Usage{Request: 3, Prompt: 9000},
	})
	base := map[string]string{"a.go": "package a\n\n// x\n\nfunc F() {\n}\n\n// y\n"}
	gold := []pilot.LineSpan{{File: "a.go", Start: 5, End: 6}}
	m, err := pilot.ScoreContext(path, base, gold, false)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := readSteps(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != len(m.GoldSeenByReq) {
		t.Fatalf("readSteps found %d steps, ScoreContext %d", len(steps), len(m.GoldSeenByReq))
	}
	h := place(steps, 8000)
	if h.Fire != 3 {
		t.Fatalf("place fired at %d, want 3", h.Fire)
	}
	if !goldBy(m.GoldSeenByReq, h.Fire) {
		t.Errorf("goldBy(%v, 3) = false: request 2's read of gold should count before a fire at request 3", m.GoldSeenByReq)
	}
	if goldBy(m.GoldSeenByReq, 2) {
		t.Errorf("goldBy(%v, 2) = true: a fire before request 2 must not see request 2's read", m.GoldSeenByReq)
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

// TestGoldSeenByReqIsCumulative pins, on ScoreContext's own output, that GoldSeenByReq counts every earlier request's
// results: a run whose handoff never fires and whose last request reads no gold still saw gold by its end.
func TestGoldSeenByReqIsCumulative(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	read := func(off, lim int) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"path": "a.go", "offset": off, "limit": lim})
		return b
	}
	writeEvents(t, path, []any{
		proto.RequestSent{Request: 1},
		proto.Usage{Request: 1, Prompt: 1000},
		proto.ToolCall{ID: "r1", Name: "read", Input: read(5, 2)},
		proto.ToolFinished{ID: "r1", Outcome: proto.OutcomeOK, Result: "5\tfunc F() {\n6\t}"},
		proto.RequestSent{Request: 2},
		proto.Usage{Request: 2, Prompt: 2000},
		proto.ToolCall{ID: "r2", Name: "read", Input: read(1, 2)},
		proto.ToolFinished{ID: "r2", Outcome: proto.OutcomeOK, Result: "1\tpackage a\n2\t"},
	})
	base := map[string]string{"a.go": "package a\n\n// x\n\nfunc F() {\n}\n\n// y\n"}
	m, err := pilot.ScoreContext(path, base, []pilot.LineSpan{{File: "a.go", Start: 5, End: 6}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.GoldSeenByReq, []int{2, 2}) {
		t.Fatalf("GoldSeenByReq = %v, want [2 2]: cumulative, not per request", m.GoldSeenByReq)
	}
	steps, err := readSteps(path, true)
	if err != nil {
		t.Fatal(err)
	}
	h := place(steps, 8000)
	if h.Fire != 0 || !goldBy(m.GoldSeenByReq, h.Fire) {
		t.Errorf("fire %d, goldBy %v: a run that never fires and saw gold early has gold by its end", h.Fire, goldBy(m.GoldSeenByReq, h.Fire))
	}
}

func TestPercentiles(t *testing.T) {
	if got := percentiles([]int{50, 10, 40, 20, 30}); got != "n=5 p25=10 p50=20 p75=30 p80=40 p90=40 max=50" {
		t.Errorf("percentiles = %q", got)
	}
	if percentiles(nil) != "none" {
		t.Error("percentiles(nil)")
	}
}
