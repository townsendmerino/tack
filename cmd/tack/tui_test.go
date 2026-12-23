package main

import (
	"bytes"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
)

// TestTheScreenEndingExitsByWhy: a quit by the user exits 0 silently; a lost daemon connection, which makes the
// program's Run return nil, exits non-zero and says so; a program error exits non-zero with its text.
func TestTheScreenEndingExitsByWhy(t *testing.T) {
	var lost atomic.Bool
	var out bytes.Buffer
	if code := tuiExit(nil, &lost, &out); code != exitOK || out.Len() != 0 {
		t.Errorf("a quit: exit %d, stderr %q", code, out.String())
	}
	lost.Store(true)
	if code := tuiExit(nil, &lost, &out); code != exitError || !strings.Contains(out.String(), "connection to the daemon was lost") {
		t.Errorf("a lost connection: exit %d, stderr %q", code, out.String())
	}
	out.Reset()
	if code := tuiExit(errors.New("boom"), &lost, &out); code != exitError || !strings.Contains(out.String(), "boom") {
		t.Errorf("a program error: exit %d, stderr %q", code, out.String())
	}
}

// TestTUIMainFlags checks that tuiMain accepts -config and -workspace alongside -mode, rejecting bad -mode values
// before checking for a terminal.
func TestTUIMainFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-config", "/tmp/config.toml"},
		{"-workspace", "/tmp"},
		{"-mode", "ask", "-config", "/tmp/config.toml", "-workspace", "/tmp"},
	} {
		var out, errs bytes.Buffer
		code := tuiMain(args, &out, &errs)
		if code != exitUsage || !strings.Contains(errs.String(), "needs a terminal") {
			t.Errorf("tuiMain(%v): code=%d stderr=%q, want exitUsage mentioning terminal", args, code, errs.String())
		}
	}
	var out, errs bytes.Buffer
	if code := tuiMain([]string{"-mode", "invalid", "-config", "/tmp/config.toml"}, &out, &errs); code != exitUsage || !strings.Contains(errs.String(), "is not a mode") {
		t.Errorf("bad -mode with -config: code=%d stderr=%q", code, errs.String())
	}
}

// TestTUIInitialWindowFromMainServerConfig checks that configuredWindow extracts the main server's Ctx when positive.
func TestTUIInitialWindowFromMainServerConfig(t *testing.T) {
	cfg := &config.Config{
		Main: "local",
		Servers: map[string]config.Server{
			"local": {Ctx: 16384},
		},
	}
	if got := configuredWindow(cfg); got != 16384 {
		t.Fatalf("configuredWindow = %d, want 16384", got)
	}
	if got := configuredWindow(&config.Config{Main: "missing"}); got != 0 {
		t.Fatalf("configuredWindow(missing) = %d, want 0", got)
	}
}
