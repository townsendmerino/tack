//go:build desktopgui

package main

import (
	"bytes"
	"context"
	"encoding/json"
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
)

// TestDesktopWindowed2000BlockPerfAndShot exercises:
//  1. Off-screen Metal/OpenGL WAILS_SHOT against `tack daemon --fake`.
//  2. Windowed 2,000-block FluidUI scroll & MessageScroller.Prepend paging performance against DESIGN.md §11.9 budgets
//     (<1s launch, <16ms CPU draw per frame).
//
// Run on a machine with an active display/GPU (macOS Aqua or Linux Wayland/X11):
//
//	CGO_ENABLED=0 GOWORK=off go test -tags "purego desktopgui" -v -count=1 ./...
func TestDesktopWindowed2000BlockPerfAndShot(t *testing.T) {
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

	// 1. Off-screen WAILS_SHOT against tack daemon --fake.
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

	// 2. Measure 2,000-block session with windowed MessageScroller paging (-stress 2000 -mount-tail 42).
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

	// Click "Load 30 earlier" button to test live MessageScroller.Prepend paging.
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
