package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/townsendmerino/tack/internal/proc"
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

// TestDesktopAutoSpawnCompleteAndWindowed2000BlockPerf exercises:
//  1. Detached auto-spawn of a real `tack daemon run` + session/new + workspace/complete (@path completion).
//  2. Off-screen Metal WAILS_SHOT against `tack daemon --fake`.
//  3. Windowed 2,000-block FluidUI scroll & Prepend paging performance against DESIGN.md §11.9 budgets (<1s launch,
//     <16ms CPU draw per frame).
func TestDesktopAutoSpawnCompleteAndWindowed2000BlockPerf(t *testing.T) {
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

	desktopBin := filepath.Join(tmp, "tack-desktop")
	buildDesktop := exec.Command("go", "build", "-tags", "purego", "-o", desktopBin, ".")
	buildDesktop.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
	if out, err := buildDesktop.CombinedOutput(); err != nil {
		t.Fatalf("build tack-desktop: %v\n%s", err, out)
	}

	// 1. Test real detached daemon auto-spawn + session/new + workspace/complete (@path).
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
	t.Logf("real daemon auto-spawn + session/new + @path completion ok: %+v", comp.Items)

	// 2. Test off-screen Metal WAILS_SHOT against tack daemon --fake.
	fakeState, err := os.MkdirTemp("/tmp", "tkfake-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(fakeState) })
	fixtures, _ := filepath.Abs("testdata/sessions")
	fakeCmd := exec.Command(tackBin, "daemon", "--fake", fixtures, "-state-dir", fakeState)
	if err := fakeCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = fakeCmd.Process.Signal(os.Interrupt)
		_ = fakeCmd.Wait()
	})
	for range 80 {
		if _, err := os.Stat(filepath.Join(fakeState, "client.token")); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	shotPath := filepath.Join(tmp, "desktop-shot.png")
	scmd := exec.Command(desktopBin, "-state-dir", fakeState, "-session", "s_01JFLUID000000000000000001")
	scmd.Env = append(os.Environ(),
		"WAILS_SHOT="+shotPath,
		"WAILS_SHOT_DARK=1",
		"WAILS_SHOT_WIDTH=1280",
		"WAILS_SHOT_HEIGHT=820",
	)
	if out, err := scmd.CombinedOutput(); err != nil {
		t.Fatalf("WAILS_SHOT failed: %v\n%s", err, out)
	}
	f, err := os.Open(shotPath)
	if err != nil {
		t.Fatal(err)
	}
	imgCfg, err := png.DecodeConfig(f)
	_ = f.Close()
	if err != nil || imgCfg.Width < 1280 {
		t.Fatalf("unexpected shot image: %+v err=%v", imgCfg, err)
	}
	if dst := os.Getenv("TACK_DESKTOP_SAVE_SHOT"); dst != "" {
		if raw, err := os.ReadFile(shotPath); err == nil {
			_ = os.WriteFile(dst, raw, 0o644)
		}
	}

	// 3. Measure 2,000-block session with windowed MessageScroller paging (-stress 2000 -mount-tail 42).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mcpAddr := ln.Addr().String()
	_ = ln.Close()

	tLaunch := time.Now()
	appCmd := exec.Command(desktopBin, "-stress", "2000", "-mount-tail", "42")
	appCmd.Env = append(os.Environ(), "WAILS_FLUIDUI_MCP="+mcpAddr)
	var appLog bytes.Buffer
	appCmd.Stdout = &appLog
	appCmd.Stderr = &appLog
	if err := appCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = appCmd.Process.Kill()
		_ = appCmd.Wait()
	}()

	var mcpSess *mcp.ClientSession
	var ctx context.Context
	var cancel func() = func() {}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(35 * time.Millisecond) {
		c, cf := context.WithTimeout(t.Context(), 20*time.Second)
		s, err := mcp.NewClient(&mcp.Implementation{Name: "desktop-perf-gate", Version: "0.1"}, nil).
			Connect(c, &mcp.StreamableClientTransport{Endpoint: "http://" + mcpAddr + "/mcp"}, nil)
		if err == nil {
			mcpSess, ctx, cancel = s, c, cf
			break
		}
		cf()
	}
	defer cancel()
	if mcpSess == nil {
		t.Fatalf("MCP never answered:\n%s", appLog.String())
	}
	defer mcpSess.Close()
	launchMS := time.Since(tLaunch).Milliseconds()

	call := func(name string, args map[string]any) string {
		t.Helper()
		res, err := mcpSess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("MCP %s: %v", name, err)
		}
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		if res.IsError {
			t.Fatalf("MCP %s error: %s", name, sb.String())
		}
		return sb.String()
	}

	_ = call("raise_window", map[string]any{})
	_ = call("frame_timing", map[string]any{"reset": true})

	scrollDown := []map[string]any{{"type": "move", "x": 620, "y": 420}}
	for range 25 {
		scrollDown = append(scrollDown, map[string]any{"type": "scroll", "x": 620, "y": 420, "delta_y": -320, "wheel": true})
	}
	_ = call("input", map[string]any{"events": scrollDown})

	scrollUp := []map[string]any{}
	for range 20 {
		scrollUp = append(scrollUp, map[string]any{"type": "scroll", "x": 620, "y": 420, "delta_y": 320})
	}
	_ = call("input", map[string]any{"events": scrollUp})

	// Click "Load 30 earlier" button to test live MessageScroller.Prepend paging!
	inspectBefore := call("inspect", map[string]any{})
	bx, by := mustFindCenter(t, inspectBefore, "load-earlier-btn")
	_ = call("input", map[string]any{
		"events": []map[string]any{{"type": "click", "x": bx, "y": by}},
	})
	propsAfterPage := call("list_properties", map[string]any{})
	if !strings.Contains(propsAfterPage, "Showing latest 72 of 2000 steps") {
		t.Fatalf("expected Prepend page to advance mounted count to 72 of 2000; props=%s", propsAfterPage)
	}

	timingRaw := call("frame_timing", map[string]any{})
	var timing struct {
		FPS       float64 `json:"fps"`
		DrawCPUMS struct {
			P50 float64 `json:"p50"`
			P95 float64 `json:"p95"`
			Max float64 `json:"max"`
		} `json:"draw_cpu_ms"`
		IntervalMS struct {
			P50 float64 `json:"p50"`
			P95 float64 `json:"p95"`
		} `json:"interval_ms"`
	}
	if err := json.Unmarshal([]byte(timingRaw), &timing); err != nil {
		t.Fatal(err)
	}

	var physMB float64
	if usage, err := proc.Footprint(appCmd.Process.Pid); err == nil {
		physMB = float64(usage.PhysFootprint) / (1024 * 1024)
	}
	_, _ = mcpSess.CallTool(ctx, &mcp.CallToolParams{Name: "close_window", Arguments: map[string]any{}})

	t.Logf("2,000-block windowed perf: launch=%dms fps=%.1f draw_cpu_ms(p50=%.2f p95=%.2f max=%.2f) interval_ms(p50=%.2f p95=%.2f) phys_footprint=%.1fMB",
		launchMS, timing.FPS, timing.DrawCPUMS.P50, timing.DrawCPUMS.P95, timing.DrawCPUMS.Max,
		timing.IntervalMS.P50, timing.IntervalMS.P95, physMB)

	if launchMS > 1500 {
		t.Errorf("2,000-block windowed launch = %dms, want <= 1500ms", launchMS)
	}
	if timing.DrawCPUMS.P95 > 16.0 {
		t.Errorf("2,000-block windowed draw_cpu_ms p95 = %.2fms, want <= 16.0ms (DESIGN §11.9)", timing.DrawCPUMS.P95)
	}
}

func mustFindCenter(t *testing.T, inspectJSON, id string) (float64, float64) {
	t.Helper()
	var doc any
	if err := json.Unmarshal([]byte(inspectJSON), &doc); err != nil {
		t.Fatal(err)
	}
	num := func(m map[string]any, keys ...string) float64 {
		for _, k := range keys {
			if v, ok := m[k].(float64); ok && v != 0 {
				return v
			}
		}
		return 0
	}
	var walk func(any) (float64, float64, bool)
	walk = func(v any) (float64, float64, bool) {
		switch n := v.(type) {
		case map[string]any:
			if n["id"] == id {
				if b, ok := n["bounds"].(map[string]any); ok {
					x, y := num(b, "x", "X"), num(b, "y", "Y")
					w, h := num(b, "width", "w", "W"), num(b, "height", "h", "H")
					return x + w/2, y + h/2, w > 0 && h > 0
				}
			}
			for _, ch := range n {
				if x, y, ok := walk(ch); ok {
					return x, y, true
				}
			}
		case []any:
			for _, ch := range n {
				if x, y, ok := walk(ch); ok {
					return x, y, true
				}
			}
		}
		return 0, 0, false
	}
	if x, y, ok := walk(doc); ok {
		return x, y
	}
	t.Fatalf("widget %q not found in inspect tree", id)
	return 0, 0
}
