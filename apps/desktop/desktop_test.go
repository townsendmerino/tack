package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

func mustEvent(t *testing.T, seq int64, typ proto.EventType, payload any) proto.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return proto.Event{
		Seq:     seq,
		Time:    time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC),
		Type:    typ,
		Payload: raw,
	}
}

// TestSessionFold_GroupsDiffsChangesTodosAndStreaming checks deterministic tier-0 event folding.
func TestSessionFold_GroupsDiffsChangesTodosAndStreaming(t *testing.T) {
	t.Parallel()
	fold := NewSessionFold("s_01JTEST", 16384)

	reused := 4200
	ms4 := 4
	evs := []proto.Event{
		mustEvent(t, 1, proto.EvSessionCreated, proto.SessionCreated{Workspace: "/repo", Model: "qwen3.6-35b", Mode: proto.ModeAsk}),
		mustEvent(t, 2, proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("Fix config loader")}}),
		mustEvent(t, 3, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "goinfer@nobara", Model: "qwen3.6-35b", Prompt: 4800}),
	}
	for _, ev := range evs {
		fold.Apply(ev, true)
	}
	if fold.Phase != "reading the prompt" {
		t.Fatalf("Phase = %q, want reading the prompt", fold.Phase)
	}

	// Stream thinking + text deltas before AssistantMessage closes them.
	fold.Apply(mustEvent(t, 0, proto.EvAssistantDelta, proto.AssistantDelta{Kind: "thinking", Text: "checking files"}), true)
	fold.Apply(mustEvent(t, 0, proto.EvAssistantDelta, proto.AssistantDelta{Kind: "text", Text: "partial reply"}), true)
	if fold.Phase != "writing" {
		t.Fatalf("Phase after delta = %q, want writing", fold.Phase)
	}
	streamItems := fold.Items()
	if len(streamItems) != 3 || !streamItems[1].Streaming || !streamItems[2].Streaming {
		t.Fatalf("expected 2 streaming items, got %+v", streamItems)
	}

	// AssistantMessage replaces streaming tails; consecutive search+read fold into one WorkGroup; edit becomes Diff;
	// succeeded todo updates Todos; failed todo leaves Todos intact; checkpoint + ok edit records Changes.
	more := []proto.Event{
		mustEvent(t, 4, proto.EvAssistantMessage, proto.AssistantMessage{
			Request: 1,
			Content: []proto.ModelBlock{
				{Type: "thinking", Thinking: "checking files"},
				{Type: "text", Text: "Done."},
			},
			StopReason: "tool_use",
		}),
		mustEvent(t, 5, proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "search", Input: json.RawMessage(`{"query":"Ctx"}`)}),
		mustEvent(t, 6, proto.EvToolFinished, proto.ToolFinished{ID: "c1", Outcome: proto.OutcomeOK, Result: "hit"}),
		mustEvent(t, 7, proto.EvToolCall, proto.ToolCall{ID: "c2", Name: "read", Input: json.RawMessage(`{"path":"config.go"}`)}),
		mustEvent(t, 8, proto.EvToolFinished, proto.ToolFinished{ID: "c2", Outcome: proto.OutcomeOK, Result: "code", RunMS: &ms4}),
		mustEvent(t, 9, proto.EvToolCall, proto.ToolCall{ID: "c3", Name: "edit", Input: json.RawMessage(`{"path":"config.go","old_string":"a\n","new_string":"b\n"}`)}),
		mustEvent(t, 10, proto.EvCheckpoint, proto.Checkpoint{ID: "c3", Files: []proto.FileImage{{Path: "config.go", Absent: false}}}),
		mustEvent(t, 11, proto.EvToolFinished, proto.ToolFinished{ID: "c3", Outcome: proto.OutcomeOK, Result: "edited"}),
		mustEvent(t, 12, proto.EvToolCall, proto.ToolCall{ID: "c4", Name: "todo", Input: json.RawMessage(`{"items":[{"text":"add test","status":"in_progress"}]}`)}),
		mustEvent(t, 13, proto.EvToolFinished, proto.ToolFinished{ID: "c4", Outcome: proto.OutcomeOK, Result: "ok"}),
		mustEvent(t, 14, proto.EvToolCall, proto.ToolCall{ID: "c5", Name: "todo", Input: json.RawMessage(`{"items":[{"text":"bogus","status":"done"}]}`)}),
		mustEvent(t, 15, proto.EvToolFinished, proto.ToolFinished{ID: "c5", Outcome: proto.OutcomeError, Result: "invalid"}),
		mustEvent(t, 16, proto.EvUsage, proto.Usage{Request: 1, Server: "goinfer@nobara", Prompt: 5000, Reused: &reused, Output: 42, WallMS: 800}),
		mustEvent(t, 17, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn}),
	}
	for _, ev := range more {
		fold.Apply(ev, false)
	}

	items := fold.Items()
	var sawWG, sawDiff bool
	for _, it := range items {
		if it.Streaming {
			t.Fatalf("unexpected lingering streaming item: %+v", it)
		}
		if it.Kind == BlockWorkGroup && len(it.Steps) == 2 {
			sawWG = true
		}
		if it.Kind == BlockDiff && it.Path == "config.go" {
			sawDiff = true
		}
	}
	if !sawWG || !sawDiff {
		t.Fatalf("sawWG=%v sawDiff=%v in items=%+v", sawWG, sawDiff, items)
	}
	if len(fold.Changes) != 1 || fold.Changes[0].Path != "config.go" || fold.Changes[0].Edits != 1 {
		t.Fatalf("Changes = %+v, want [config.go edits=1]", fold.Changes)
	}
	if len(fold.Todos) != 1 || fold.Todos[0].Text != "add test" {
		t.Fatalf("Todos = %+v, want [add test]", fold.Todos)
	}
}

func TestSessionFold_WriteAndEditApprovalDiffPreview(t *testing.T) {
	t.Parallel()
	fold := NewSessionFold("s_01JAPPR", 32768)
	fold.Apply(mustEvent(t, 1, proto.EvSessionCreated, proto.SessionCreated{Workspace: "/repo", Model: "qwen3.6-35b", Mode: proto.ModeAsk}), false)
	fold.Apply(mustEvent(t, 2, proto.EvToolCall, proto.ToolCall{
		ID:    "w1",
		Name:  "write",
		Input: json.RawMessage(`{"path":"internal/lz4/encode.go","content":"package lz4\n\nfunc Encode() {}\n"}`),
	}), true)
	fold.Apply(mustEvent(t, 3, proto.EvPermissionRequested, proto.PermissionRequested{
		ID:      "w1",
		Tool:    "write",
		Mode:    proto.ModeAsk,
		Reasons: []string{"file changes ask in ask mode"},
	}), true)

	// While pending approval, there is one BlockApproval carrying the concise path header + diff preview (not raw JSON),
	// and no duplicate un-run BlockDiff yet.
	pending := fold.Items()
	if len(pending) != 1 || pending[0].Kind != BlockApproval || pending[0].Approval == nil {
		t.Fatalf("pending items = %+v, want single BlockApproval", pending)
	}
	ap := pending[0].Approval
	if ap.Path != "internal/lz4/encode.go" || !ap.HasDiff || ap.Command != "write internal/lz4/encode.go (3 lines)" {
		t.Fatalf("unexpected pending approval preview: %+v", ap)
	}
	if ap.NewText != "package lz4\n\nfunc Encode() {}\n" {
		t.Fatalf("unexpected NewText: %q", ap.NewText)
	}

	// Once approved and finished, BlockApproval settles and BlockDiff renders the applied write.
	fold.Apply(mustEvent(t, 4, proto.EvPermissionResolved, proto.PermissionResolved{
		ID:       "w1",
		Decision: proto.DecisionAllow,
		Scope:    "once",
		By:       "user",
	}), true)
	fold.Apply(mustEvent(t, 5, proto.EvToolFinished, proto.ToolFinished{
		ID:      "w1",
		Outcome: proto.OutcomeOK,
		Result:  "created internal/lz4/encode.go (3 lines)",
	}), true)

	settled := fold.Items()
	if len(settled) != 2 || settled[0].Kind != BlockApproval || settled[1].Kind != BlockDiff {
		t.Fatalf("settled items = %+v, want [BlockApproval, BlockDiff]", settled)
	}
	if settled[1].Path != "internal/lz4/encode.go" || settled[1].Title != "write internal/lz4/encode.go (3 lines)" {
		t.Fatalf("settled BlockDiff = %+v", settled[1])
	}
}

// TestApprovalKeyGuard enforces ADR-009 (1s initial ignore) and ADR-014 (non-empty composer draft blocks a/s/d/e).
func TestApprovalKeyGuard(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 25, 19, 0, 0, 0, time.UTC)
	ap := &ApprovalState{
		CallID:  "call_1",
		Seq:     10,
		Tool:    "bash",
		Command: "go test ./...",
		AskedAt: t0,
		Rules:   []string{"allow bash: go test *"},
	}

	// 1. Inside 1-second guard (ADR-009): must ignore a/s/d/e.
	if _, _, _, ok := CanAnswerWithKey(ap, "", t0.Add(600*time.Millisecond), 'a'); ok {
		t.Fatal("accepted 'a' at 600ms (< 1s ADR-009 guard)")
	}
	// 2. Past 1 second, but composer has a draft (ADR-014): must ignore so typing prose never answers a prompt.
	if _, _, _, ok := CanAnswerWithKey(ap, "also check", t0.Add(2*time.Second), 'a'); ok {
		t.Fatal("accepted 'a' while composer held a non-empty draft (ADR-014)")
	}
	// 3. Past 1 second with empty composer: a, s, d, e each map cleanly.
	dec, scope, edit, ok := CanAnswerWithKey(ap, "", t0.Add(1100*time.Millisecond), 's')
	if !ok || dec != proto.DecisionAllow || scope != "session" || edit {
		t.Fatalf("got (%q, %q, %v, %v), want (allow, session, false, true)", dec, scope, edit, ok)
	}
	if _, _, edit, ok := CanAnswerWithKey(ap, "", t0.Add(1100*time.Millisecond), 'e'); !ok || !edit {
		t.Fatalf("'e' got edit=%v ok=%v, want true/true", edit, ok)
	}
}

func TestWindowBoundsAndAtQuery(t *testing.T) {
	t.Parallel()
	s, e := WindowBounds(2000, 60)
	if s != 1940 || e != 2000 {
		t.Fatalf("WindowBounds(2000, 60) = (%d, %d), want (1940, 2000)", s, e)
	}
	s2, e2 := WindowBounds(25, 60)
	if s2 != 0 || e2 != 25 {
		t.Fatalf("WindowBounds(25, 60) = (%d, %d), want (0, 25)", s2, e2)
	}

	if idx, q, ok := ExtractAtQuery("inspect @internal/co"); !ok || idx != 8 || q != "internal/co" {
		t.Fatalf("ExtractAtQuery = (%d, %q, %v), want (8, internal/co, true)", idx, q, ok)
	}
	if _, _, ok := ExtractAtQuery("email user@example.com"); ok {
		t.Fatal("mid-word email '@' falsely triggered @path completion")
	}
	if _, _, ok := ExtractAtQuery("inspect @internal/co done"); ok {
		t.Fatal("completed '@path ' token with trailing space stayed active")
	}
}

// TestDesktopDaemonAutoSpawnAndComplete exercises detached auto-spawn of a real `tack daemon run`, privileged
// attended initialize, session/new and workspace/complete (@path completion) without requiring a display server.
func TestDesktopDaemonAutoSpawnAndComplete(t *testing.T) {
	tmp := t.TempDir()
	tackBin := filepath.Join(tmp, "tack")
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	buildTack := exec.Command("go", "build", "-o", tackBin, "./cmd/tack")
	buildTack.Dir = repoRoot
	buildTack.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildTack.CombinedOutput(); err != nil {
		t.Fatalf("build tack: %v\n%s", err, out)
	}

	stateDir, err := os.MkdirTemp("/tmp", "tkdesk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(stateDir) })

	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "config_loader.go"), []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(tmp, "config.toml")
	cfgTOML := fmt.Sprintf("main = \"local\"\nstate_dir = %q\n\n[servers.local]\nkind = \"openai-remote\"\nurl = \"http://127.0.0.1:65530\"\nmodel = \"demo\"\nctx = 16384\n", stateDir)
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	dialOpts := DialOptions{ConfigPath: cfgPath, TackBinary: tackBin}
	env, err := ResolveEnv(dialOpts)
	if err != nil {
		t.Fatalf("ResolveEnv: %v", err)
	}
	conn, err := Dial(env, dialOpts, nil)
	if err != nil {
		t.Fatalf("Dial auto-spawn real daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Call(proto.MethodDaemonShutdown, proto.DaemonShutdownParams{}, nil)
		_ = conn.Close()
	})
	if !conn.Init.Privileged {
		t.Fatalf("expected privileged auto-spawned daemon connection: %+v", conn.Init)
	}

	var created proto.SessionNewResult
	if err := conn.Call(proto.MethodSessionNew, proto.SessionNewParams{
		Workspace: wsDir,
		Model:     "main",
		Mode:      proto.ModePlan,
	}, &created); err != nil {
		t.Fatalf("session/new on real daemon: %v", err)
	}
	var comp proto.WorkspaceCompleteResult
	if err := conn.Call(proto.MethodWorkspaceComplete, proto.WorkspaceCompleteParams{
		Session: created.Session,
		Query:   "conf",
	}, &comp); err != nil {
		t.Fatalf("workspace/complete: %v", err)
	}
	if len(comp.Items) != 1 || comp.Items[0].Path != "config_loader.go" {
		t.Fatalf("workspace/complete('conf') = %+v, want [config_loader.go]", comp.Items)
	}

	// Regression test (ADR-011 & workspace isolation): even when another workspace has sessions AND wsDir already has
	// an earlier session, launching NewDesktopApp without -session starts a fresh session in wsDir and lists only wsDir's
	// sessions (never cross-workspace sessions).
	otherWS := t.TempDir()
	var otherSess proto.SessionNewResult
	if err := conn.Call(proto.MethodSessionNew, proto.SessionNewParams{
		Workspace: otherWS,
		Model:     "main",
		Mode:      proto.ModePlan,
	}, &otherSess); err != nil {
		t.Fatalf("session/new otherWS: %v", err)
	}
	app, err := NewDesktopApp(AppConfig{
		Env:       env,
		DialOpts:  dialOpts,
		Workspace: wsDir,
	})
	if err != nil {
		t.Fatalf("NewDesktopApp: %v", err)
	}
	defer app.closeConn()
	if app.activeID == "" || app.activeID == created.Session || app.activeID == otherSess.Session {
		t.Fatalf("NewDesktopApp attached to old session %q (earlier=%q, other=%q); want fresh session (ADR-011)",
			app.activeID, created.Session, otherSess.Session)
	}
	for _, s := range app.sessions {
		if s.ID == otherSess.Session || s.Workspace != app.workspace {
			t.Fatalf("NewDesktopApp leaked cross-workspace session into sidebar: %+v (want workspace %q)", s, app.workspace)
		}
	}
	if len(app.sessions) < 2 {
		t.Fatalf("expected sidebar to list both earlier and new wsDir sessions, got %+v", app.sessions)
	}
}
