package main

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// runAlternating is tack run over a model that greps for two names in turn, four times each, then answers, with the
// [run] lines given. It returns the exit code and stderr.
func runAlternating(t *testing.T, lines string) (int, string) {
	t.Helper()
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n"), 0o644)
	var replies []goinfertest.Reply
	for i := range 4 {
		replies = append(replies, goinfertest.Calls("", fmt.Sprintf("a%d", i), "grep", `{"pattern":"no such a"}`),
			goinfertest.Calls("", fmt.Sprintf("b%d", i), "grep", `{"pattern":"no such b"}`))
	}
	ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, append(replies, goinfertest.Says("gave up"))...))
	t.Cleanup(ts.Close)
	cfg := writeConfig(t, ts.URL)
	f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	fmt.Fprint(f, lines)
	f.Close()
	var stdout, stderr bytes.Buffer
	code := dispatch([]string{"run", "--config", cfg, "--workspace", ws, "find it"}, &stdout, &stderr)
	return code, stderr.String()
}

// TestRunStopCyclesAndBudgetWarning: [run] stop_cycles and budget_warning reach the loop through tack run. A turn the
// cycle rule ends exits with exitRepeatLoop, and a budget warning is said on stderr; off, neither happens.
func TestRunStopCyclesAndBudgetWarning(t *testing.T) {
	if code, errs := runAlternating(t, "stop_cycles = true\nmax_requests = 30\nmax_tool_calls = 30\n"); code != exitRepeatLoop {
		t.Errorf("stop_cycles = true: exit %d, want %d: %s", code, exitRepeatLoop, errs)
	}
	if code, errs := runAlternating(t, "stop_cycles = false\nmax_requests = 30\nmax_tool_calls = 30\n"); code != exitOK {
		t.Errorf("stop_cycles = false: exit %d, want 0: %s", code, errs)
	}
	_, errs := runAlternating(t, "budget_warning = true\nmax_requests = 30\nmax_tool_calls = 10\n")
	if !strings.Contains(errs, "budget nearly used: tool_calls (8 of 10)") {
		t.Errorf("budget_warning = true: no warning on stderr: %s", errs)
	}
	if _, errs := runAlternating(t, "budget_warning = false\nmax_requests = 30\nmax_tool_calls = 10\n"); strings.Contains(errs, "budget nearly used") {
		t.Errorf("budget_warning = false: %s", errs)
	}
}
