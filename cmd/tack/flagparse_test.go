package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
)

// TestFlagPermutationHelpAndUnexpectedArgs verifies flag permutation after positional arguments, `-config` before or
// after group sub-verbs, `-h`/`--help`/`help` writing to stdout with exit 0 and no duplicate usage lines, and
// non-silent unexpected-argument errors across all owned subcommands.
func TestFlagPermutationHelpAndUnexpectedArgs(t *testing.T) {
	// 1. -h / --help / help on subcommands and groups exits 0 and writes to stdout (with empty stderr and no duplicate usage).
	helpCases := [][]string{
		{"run", "-h"},
		{"fix", "--help"},
		{"rewind", "-h"},
		{"trace", "-h"},
		{"usage", "-h"},
		{"halt", "-h"},
		{"resume", "-h"},
		{"serve", "-h"},
		{"daemon", "-h"},
		{"daemon", "help"},
		{"daemon", "logs", "-h"},
		{"daemon", "help", "logs"},
		{"sessions", "-h"},
		{"sessions", "help"},
		{"sessions", "list", "-h"},
		{"sessions", "help", "export"},
		{"eval", "-h"},
		{"eval", "models", "-h"},
		{"help", "run"},
		{"help", "rewind"},
		{"help", "daemon"},
		{"help", "sessions"},
	}
	for _, args := range helpCases {
		var stdout, stderr bytes.Buffer
		code := dispatch(args, &stdout, &stderr)
		if code != exitOK {
			t.Errorf("%v: exit %d, want 0 (stderr=%q)", args, code, stderr.String())
			continue
		}
		if stdout.Len() == 0 || stderr.Len() != 0 {
			t.Errorf("%v: stdout=%q stderr=%q; want help on stdout and empty stderr", args, stdout.String(), stderr.String())
		}
		if strings.Count(stdout.String(), "usage:")+strings.Count(stdout.String(), "Usage of ") > 1 {
			t.Errorf("%v: duplicate usage lines in:\n%s", args, stdout.String())
		}
	}

	// 2. Unexpected arguments never return a silent 0-byte exit 2.
	extraArgCases := []struct {
		args []string
		bad  string
	}{
		{[]string{"usage", "7d"}, "7d"},
		{[]string{"halt", "stop"}, "stop"},
		{[]string{"resume", "now"}, "now"},
		{[]string{"serve", "extra"}, "extra"},
		{[]string{"sessions", "list", "."}, "."},
		{[]string{"sessions", "show", "s_1", "extra"}, "extra"},
		{[]string{"sessions", "export", "s_1", "extra"}, "extra"},
		{[]string{"sessions", "fork", "s_1", "1", "extra"}, "extra"},
		{[]string{"trace", "s_1", "extra"}, "extra"},
		{[]string{"rewind", "s_1", "1", "extra"}, "extra"},
		{[]string{"daemon", "status", "extra"}, "extra"},
		{[]string{"daemon", "logs", "extra"}, "extra"},
		{[]string{"fix", "go test ./...", "extra"}, "extra"},
		{[]string{"run", "q1", "q2"}, "q2"},
	}
	for _, tc := range extraArgCases {
		var stdout, stderr bytes.Buffer
		code := dispatch(tc.args, &stdout, &stderr)
		if code != exitUsage {
			t.Errorf("%v: exit %d, want %d", tc.args, code, exitUsage)
			continue
		}
		if !strings.Contains(stderr.String(), "unexpected argument") || !strings.Contains(stderr.String(), tc.bad) {
			t.Errorf("%v: stderr=%q; want unexpected argument %q", tc.args, stderr.String(), tc.bad)
		}
	}

	// 3. Interspersed flags after positional args AND -config before group sub-verbs.
	dir, err := os.MkdirTemp("/tmp", "tack-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	stateDir := filepath.Join(dir, "s")
	cfg := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfg, []byte("state_dir = \""+stateDir+"\"\n[servers.local]\nkind = \"goinfer-remote\"\nurl = \"http://127.0.0.1:1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewSessionID(time.Now())
	l, err := st.Create(id)
	if err != nil {
		t.Fatal(err)
	}
	l.Append(proto.EvSessionCreated, 0, proto.SessionCreated{Workspace: "/repo", Model: "m", Mode: proto.ModePlan})
	l.Append(proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("hello")}})
	l.Append(proto.EvTurnEnd, 0, proto.TurnEnd{StopReason: proto.StopEndTurn})
	l.Close()

	var stdout, stderr bytes.Buffer
	// `tack trace <id> -json -config <cfg>` (flags AFTER positional <session>).
	if code := dispatch([]string{"trace", string(id), "-json", "-config", cfg}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), string(id)) {
		t.Errorf("trace interspersed flags: exit %d, out=%q, err=%q", code, stdout.String(), stderr.String())
	}

	// `tack sessions -config <cfg> list` (-config BEFORE sub-verb) and `tack sessions show <id> -config <cfg>` (AFTER positional).
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "-config", cfg, "list"}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), string(id)) {
		t.Errorf("sessions -config before sub-verb: exit %d, out=%q, err=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "show", string(id), "-config", cfg}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), string(id)) {
		t.Errorf("sessions show flags after positional: exit %d, out=%q, err=%q", code, stdout.String(), stderr.String())
	}

	// `tack daemon -config <cfg> status` (-config BEFORE sub-verb).
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"daemon", "-config", cfg, "status"}, &stdout, &stderr); code != exitNotRunning || !strings.Contains(stdout.String(), "not running") {
		t.Errorf("daemon -config before sub-verb: exit %d, out=%q, err=%q", code, stdout.String(), stderr.String())
	}
}

// TestTopLevelVersionAndTUIFlagsAndUsage checks -v / -version routing, top-level TUI flags routing to tuiMain, and
// updated top-level usage text.
func TestTopLevelVersionAndTUIFlagsAndUsage(t *testing.T) {
	for _, flag := range []string{"version", "--version", "-version", "-v"} {
		var stdout, stderr bytes.Buffer
		if code := dispatch([]string{flag}, &stdout, &stderr); code != exitOK || strings.TrimSpace(stdout.String()) != "tack "+version {
			t.Errorf("tack %s: code=%d out=%q err=%q", flag, code, stdout.String(), stderr.String())
		}
	}

	// Top-level -config and -workspace route to tuiMain (not "unknown command").
	for _, args := range [][]string{{"-config", "x.toml"}, {"--config=x.toml"}, {"-workspace", "."}, {"--workspace=."}} {
		var stdout, stderr bytes.Buffer
		_ = dispatch(args, &stdout, &stderr)
		if strings.Contains(stderr.String(), "unknown command") {
			t.Errorf("dispatch(%v) fell through to unknown command: %q", args, stderr.String())
		}
	}

	var helpOut bytes.Buffer
	dispatch([]string{"help"}, &helpOut, &helpOut)
	txt := helpOut.String()
	if strings.Contains(txt, "(read-only tools)") {
		t.Errorf("usage still describes tack run as (read-only tools):\n%s", txt)
	}
	for _, want := range []string{`tack run [--edit] [flags] "<prompt>"`, "[-dry-run]", "tack resume [-config FILE]"} {
		if !strings.Contains(txt, want) {
			t.Errorf("usage missing %q:\n%s", want, txt)
		}
	}
}
