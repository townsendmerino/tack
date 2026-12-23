package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
)

func seedTestSession(t *testing.T, stateDir, ws, prompt, answer string) proto.SessionID {
	t.Helper()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewSessionID(time.Now())
	l, err := st.Create(id)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	appendEv := func(typ proto.EventType, p any) {
		t.Helper()
		if _, err := l.Append(typ, 0, p); err != nil {
			t.Fatal(err)
		}
	}
	appendEv(proto.EvSessionCreated, proto.SessionCreated{Workspace: ws, Model: "qwen3-8b", Mode: proto.ModePlan})
	appendEv(proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text(prompt)}})
	appendEv(proto.EvToolCall, proto.ToolCall{ID: "tc1", Name: "read", Input: json.RawMessage(`{"path":"main.go"}`)})
	appendEv(proto.EvToolFinished, proto.ToolFinished{ID: "tc1", Outcome: proto.OutcomeOK, Result: "package main\n"})
	appendEv(proto.EvAssistantMessage, proto.AssistantMessage{Request: 1, Content: []proto.ModelBlock{{Type: "text", Text: answer}}, StopReason: "end_turn"})
	appendEv(proto.EvUsage, proto.Usage{Request: 1, Server: "local", Prompt: 500, Output: 40, WallMS: 120})
	appendEv(proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn})
	return id
}

// TestSessionsCommands: exercises tack sessions list (all and filtered by workspace), show, fork (default latest seq
// and explicit seq, refusing inside a turn), and export as markdown.
func TestSessionsCommands(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	_, _, stateDir, err := daemonConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Empty state dir -> "no sessions".
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"sessions", "list", "-config", cfg}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), "no sessions") {
		t.Fatalf("empty list: exit %d, out=%q err=%q", code, stdout.String(), stderr.String())
	}

	ws1, ws2 := t.TempDir(), t.TempDir()
	id1 := seedTestSession(t, stateDir, ws1, "Explain main.go", "It prints hello.")
	id2 := seedTestSession(t, stateDir, ws2, "Check tests", "All green.")

	// list all.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "list", "-config", cfg}, &stdout, &stderr); code != exitOK {
		t.Fatalf("list: exit %d, err=%s", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, string(id1)) || !strings.Contains(out, string(id2)) || !strings.Contains(out, "Explain main.go") {
		t.Fatalf("list missing sessions:\n%s", out)
	}

	// list filtered by workspace.
	stdout.Reset()
	if code := dispatch([]string{"sessions", "list", "-config", cfg, "-workspace", ws1}, &stdout, &stderr); code != exitOK {
		t.Fatalf("list -workspace: exit %d, err=%s", code, stderr.String())
	}
	out = stdout.String()
	if !strings.Contains(out, string(id1)) || strings.Contains(out, string(id2)) {
		t.Fatalf("filtered list wrong:\n%s", out)
	}

	// show.
	stdout.Reset()
	if code := dispatch([]string{"sessions", "show", "-config", cfg, string(id1)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("show: exit %d, err=%s", code, stderr.String())
	}
	for _, want := range []string{string(id1), ws1, "qwen3-8b", "1 turns, 1 tool calls", "500 prompt, 40 output", "Explain main.go"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("show missing %q:\n%s", want, stdout.String())
		}
	}

	// fork (default to latest seq).
	stdout.Reset()
	if code := dispatch([]string{"sessions", "fork", "-config", cfg, string(id1)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("fork: exit %d, err=%s", code, stderr.String())
	}
	forkID := proto.SessionID(strings.TrimSpace(stdout.String()))
	if !store.ValidSessionID(forkID) || forkID == id1 {
		t.Fatalf("unexpected fork id %q", forkID)
	}

	// show on forked session names its origin.
	stdout.Reset()
	if code := dispatch([]string{"sessions", "show", "-config", cfg, string(forkID)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("show fork: exit %d, err=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "fork of:    "+string(id1)) {
		t.Fatalf("show fork missing origin:\n%s", stdout.String())
	}

	// fork inside a turn (seq 2 is user.message) -> error.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "fork", "-config", cfg, string(id1), "2"}, &stdout, &stderr); code != exitError {
		t.Fatalf("fork in turn: exit %d, want %d", code, exitError)
	}

	// export as markdown.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "export", "-config", cfg, string(id1)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("export: exit %d, err=%s", code, stderr.String())
	}
	md := stdout.String()
	for _, want := range []string{"# Session " + string(id1), "## User", "Explain main.go", "### Tool: `read`", "**Result (`read`, ok):**", "## Assistant", "It prints hello."} {
		if !strings.Contains(md, want) {
			t.Errorf("export missing %q:\n%s", want, md)
		}
	}

	// attach validates session id and requires a terminal.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "attach", "not-an-id"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("attach bad id: exit %d, want %d", code, exitUsage)
	}
	stderr.Reset()
	if code := dispatch([]string{"sessions", "attach", "-config", cfg, string(id1)}, &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "needs a terminal") {
		t.Fatalf("attach non-tty: exit %d, err=%q", code, stderr.String())
	}
}

// TestResolveSessionIDLastAndPrefix: "last", "latest" and unique ULID prefixes (with or without s_) resolve across
// sessions show, export, fork, rewind and trace, scoping "last" to the current workspace when it has sessions and
// falling back globally otherwise, while ambiguous or missing prefixes fail cleanly.
func TestResolveSessionIDLastAndPrefix(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	_, _, stateDir, err := daemonConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ws1, ws2 := t.TempDir(), t.TempDir()
	// Create two sessions with distinct known ULID prefixes so prefix resolution and ambiguity are deterministic.
	makeSess := func(id proto.SessionID, ws, prompt string, at time.Time) {
		l, err := st.Create(id)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		l.Append(proto.EvSessionCreated, 0, proto.SessionCreated{Workspace: ws, Model: "qwen3-8b", Mode: proto.ModePlan})
		l.Append(proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text(prompt)}})
		l.Append(proto.EvTurnEnd, 0, proto.TurnEnd{StopReason: proto.StopEndTurn})
		_ = at
	}
	idA1 := proto.SessionID("s_01MAJC00000000000000000001")
	idA2 := proto.SessionID("s_01MAJD00000000000000000002")
	idB1 := proto.SessionID("s_01MBZZ00000000000000000003")
	makeSess(idA1, ws1, "first in ws1", time.Now())
	time.Sleep(5 * time.Millisecond)
	makeSess(idA2, ws1, "second in ws1", time.Now())
	time.Sleep(5 * time.Millisecond)
	makeSess(idB1, ws2, "newest in ws2", time.Now())

	// Unique prefix with s_ and without s_ across show, trace and rewind.
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"sessions", "show", "-config", cfg, "s_01MAJC"}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), string(idA1)) {
		t.Fatalf("show s_01MAJC: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"trace", "-config", cfg, "01MAJD"}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), string(idA2)) {
		t.Fatalf("trace 01MAJD: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"rewind", "-config", cfg, "01MBZZ"}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), "no checkpoints") {
		t.Fatalf("rewind 01MBZZ: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}

	// Ambiguous prefix "01MAJ" names both candidates.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "show", "-config", cfg, "01MAJ"}, &stdout, &stderr); code != exitError ||
		!strings.Contains(stderr.String(), "ambiguous") || !strings.Contains(stderr.String(), string(idA1)) || !strings.Contains(stderr.String(), string(idA2)) {
		t.Fatalf("ambiguous prefix: code=%d err=%q", code, stderr.String())
	}

	// Missing prefix reports not found.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "export", "-config", cfg, "01NOPE"}, &stdout, &stderr); code != exitError || !strings.Contains(stderr.String(), `session "01NOPE" not found`) {
		t.Fatalf("missing prefix: code=%d err=%q", code, stderr.String())
	}

	// "last" / "latest": outside ws1 & ws2 -> global newest (idB1); inside ws1 -> ws1's newest (idA2).
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "show", "-config", cfg, "latest"}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), string(idB1)) {
		t.Fatalf("global latest: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}

	origWD, _ := os.Getwd()
	if err := os.Chdir(ws1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "show", "-config", cfg, "last"}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), string(idA2)) {
		t.Fatalf("workspace-scoped last: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
}

// TestSessionsListHereAndAll: -here scopes `tack sessions list` to the current workspace while -all (and default)
// shows all workspaces.
func TestSessionsListHereAndAll(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	_, _, stateDir, err := daemonConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ws1, ws2 := t.TempDir(), t.TempDir()
	id1 := seedTestSession(t, stateDir, ws1, "In ws1", "ok")
	id2 := seedTestSession(t, stateDir, ws2, "In ws2", "ok")

	origWD, _ := os.Getwd()
	if err := os.Chdir(ws1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"sessions", "list", "-config", cfg, "-here"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("list -here: %d %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), string(id1)) || strings.Contains(stdout.String(), string(id2)) {
		t.Fatalf("list -here wrong:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "list", "-config", cfg, "-all"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("list -all: %d %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), string(id1)) || !strings.Contains(stdout.String(), string(id2)) {
		t.Fatalf("list -all wrong:\n%s", stdout.String())
	}
}

// TestSessionsShowAndExportHeldThinkingErrorsCompaction: `sessions show` surfaces held status and commands, and
// `sessions export` renders thinking blocks, ErrorEvent (and notice), Compaction, and SessionHeld.
func TestSessionsShowAndExportHeldThinkingErrorsCompaction(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	_, _, stateDir, err := daemonConfig(cfg)
	if err != nil {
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
	l.Append(proto.EvSessionCreated, 0, proto.SessionCreated{Workspace: "/repo", Model: "qwen3-8b", Mode: proto.ModeAuto})
	l.Append(proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("Fix it")}})
	l.Append(proto.EvError, 0, proto.ErrorEvent{Class: "instructions", Message: "untrusted .tack/config.toml"})
	l.Append(proto.EvError, 0, proto.ErrorEvent{Class: "server", Message: "queue full", Retrying: true})
	l.Append(proto.EvAssistantMessage, 0, proto.AssistantMessage{
		Request: 1,
		Content: []proto.ModelBlock{
			{Type: "thinking", Thinking: "let me inspect the invariant"},
			{Type: "text", Text: "Here is my plan."},
		},
		StopReason: "end_turn",
	})
	l.Append(proto.EvCompaction, 0, proto.Compaction{
		Request: 2,
		Trigger: "window",
		Prompt:  12500,
		Window:  16384,
		Masked:  []proto.MaskedResult{{ID: "tc1", Stub: "[masked]"}},
		Before:  4000,
		After:   120,
		Summary: "## Goal\n\nFix it",
	})
	l.Append(proto.EvSessionHeld, 0, proto.SessionHeld{Commands: []string{"git config alias.x '!id'"}})
	l.Append(proto.EvTurnEnd, 0, proto.TurnEnd{StopReason: proto.StopHeld})
	l.Close()

	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"sessions", "show", "-config", cfg, string(id)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("show: %d %s", code, stderr.String())
	}
	for _, want := range []string{"held", `git config alias.x '!id'`} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("sessions show missing %q:\n%s", want, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"sessions", "export", "-config", cfg, string(id)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("export: %d %s", code, stderr.String())
	}
	md := stdout.String()
	for _, want := range []string{
		"let me inspect the invariant",
		"Here is my plan.",
		"untrusted .tack/config.toml",
		"queue full",
		"Compaction",
		"## Goal",
		"Session Held",
		`git config alias.x '!id'`,
	} {
		if !strings.Contains(md, want) {
			t.Errorf("sessions export missing %q:\n%s", want, md)
		}
	}
}
