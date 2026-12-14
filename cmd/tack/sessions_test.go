package main

import (
	"bytes"
	"encoding/json"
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
