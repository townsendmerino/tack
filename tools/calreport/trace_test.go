package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/eval/pilot"
)

// TestReportTrace: -trace reads each run's events.jsonl via internal/trace and prints per-arm wall split, prefix
// losses, re-prefilled tokens, peak prompt, compactions, and window_full stops.
func TestReportTrace(t *testing.T) {
	r := rec(1, "A", false, "window_full")
	r.Rep = 1
	resPath := writeResults(t, []pilot.Record{r})
	runDir := filepath.Join(filepath.Dir(resPath), "task-01", "A-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evs := strings.Join([]string{
		`{"seq":1,"time":"2026-12-14T11:00:00Z","type":"session.created","payload":{"workspace":"/w","model":"m","mode":"auto"}}`,
		`{"seq":2,"time":"2026-12-14T11:00:00.01Z","type":"user.message","payload":{"content":[{"type":"text","text":"fix"}]}}`,
		`{"seq":3,"time":"2026-12-14T11:00:00.02Z","type":"request.sent","payload":{"request":1}}`,
		`{"seq":4,"time":"2026-12-14T11:00:00.32Z","type":"usage","payload":{"request":1,"server":"s","prompt":500,"reused":200,"prefilled":300,"output":20,"wall_ms":300}}`,
		`{"seq":5,"time":"2026-12-14T11:00:00.33Z","type":"request.sent","payload":{"request":2}}`,
		`{"seq":6,"time":"2026-12-14T11:00:00.83Z","type":"usage","payload":{"request":2,"server":"s","prompt":1200,"reused":0,"prefilled":1200,"output":30,"wall_ms":500}}`,
		`{"seq":7,"time":"2026-12-14T11:00:00.84Z","type":"turn.end","payload":{"stop_reason":"window_full"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), []byte(evs), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if code := run([]string{"-trace", resPath}, &out); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	got := out.String()
	for _, want := range []string{"Trace summary (per arm):", "PREFIX_LOSS", "REPREFILL_TOK", "PEAK_PROMPT", "800ms", "1200"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
