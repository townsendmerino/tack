package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/trust"
)

func TestTrustBootstrapAndFlags(t *testing.T) {
	asTheOwner(t)
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)

	// Help goes to stdout with exit 0 and nothing on stderr.
	for _, flagName := range []string{"-h", "--help"} {
		code, out, errs := trustRun(t, flagName)
		if code != exitOK || errs != "" || !strings.Contains(out, "tack trust") {
			t.Fatalf("trust %s: code=%d out=%q err=%q", flagName, code, out, errs)
		}
	}

	// Works without ~/.config/tack/config.toml existing, falling back to config.StateDir(), and accepts interspersed
	// positional path before -yes.
	ws := repoWithConfig(t, "[session]\nmax_mode = \"ask\"\n")
	code, out, errs := trustRun(t, ws)
	if code != exitOK || !strings.Contains(out, `ask`) || strings.Contains(out, "environment variables []") {
		t.Fatalf("show max_mode without config.toml: code=%d\nout=%s\nerr=%s", code, out, errs)
	}
	shown := shownDigest(t, out)
	code, out, errs = trustRun(t, ws, "-yes", shown)
	if code != exitOK || !strings.Contains(out, "trusted "+ws) {
		t.Fatalf("interspersed -yes without config.toml: code=%d\nout=%s\nerr=%s", code, out, errs)
	}
	stateDir, err := config.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	if !trust.Open(stateDir).Trusted(ws) {
		t.Fatalf("grant was not written to fallback state dir %s", stateDir)
	}

	// Rejects invalid max_mode in .tack/config.toml without writing trust.json.
	badWS := repoWithConfig(t, "[session]\nmax_mode = \"bogus_mode\"\n")
	code, _, errs = trustRun(t, badWS, "-yes", "0123456789abcdef")
	if code == exitOK || !strings.Contains(errs, "not a mode") {
		t.Fatalf("invalid max_mode accepted: code=%d err=%q", code, errs)
	}
	if trust.Open(stateDir).Trusted(badWS) {
		t.Fatal("invalid max_mode was recorded in trust store")
	}

	// Preserves -config in printed follow-up commands when -config was passed.
	cfg := writeConfig(t, "http://127.0.0.1:1")
	bothWS := repoWithConfig(t, "[commands]\nenv = [\"CI\"]\n[session]\nmax_mode = \"edits\"\n")
	code, out, errs = trustRun(t, "-config", cfg, bothWS)
	if code != exitOK || !strings.Contains(out, "-config "+cfg) || !strings.Contains(out, "CI") || !strings.Contains(out, "edits") {
		t.Fatalf("show with -config and both fields: code=%d\nout=%s\nerr=%s", code, out, errs)
	}
}

func TestDoctorDiagnosticsAndFlags(t *testing.T) {
	// -h and --help write to stdout with exit 0; unexpected positional args explain -workspace.
	for _, h := range []string{"-h", "--help"} {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"doctor", h}, &stdout, &stderr)
		if code != exitOK || stderr.Len() != 0 || !strings.Contains(stdout.String(), "tack doctor") {
			t.Fatalf("doctor %s: code=%d out=%q err=%q", h, code, stdout.String(), stderr.String())
		}
	}
	{
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"doctor", "."}, &stdout, &stderr)
		if code != exitUsage || !strings.Contains(stderr.String(), "unexpected argument") {
			t.Fatalf("doctor .: code=%d err=%q", code, stderr.String())
		}
	}

	// fromFirstError skips Go's non-fatal Seatbelt upload-token warning line.
	noisy := "# example.com/w\nerror acquiring upload token: open /Users/u/Library/Application Support/go/telemetry/upload.token: operation not permitted\n./w.go:4:2: undefined: missingSym\n"
	if got := fromFirstError(noisy); !strings.HasPrefix(got, "./w.go:4:2: undefined: missingSym") {
		t.Fatalf("fromFirstError kept upload-token warning: %q", got)
	}

	// Missing config.toml prints bootstrap hint and still runs workspace checks (trust, instructions, sandbox, build check).
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("Keep changes small.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	missing := filepath.Join(t.TempDir(), "no-such-config.toml")
	code := dispatch([]string{"doctor", "-config", missing, "-workspace", ws}, &stdout, &stderr)
	out := stdout.String()
	if code != exitError || strings.Contains(out, "nothing else was checked") {
		t.Fatalf("missing config: code=%d\n%s", code, out)
	}
	for _, want := range []string{"FAIL  config:", "tack servers add", "README.md", "ok    trust:", "ok    instructions: CLAUDE.md:", "build check:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing config output lacks %q:\n%s", want, out)
		}
	}

	// Server reporting window unknown (ContextWindow == 0 and s.Ctx == 0) warns that window fitting and compaction are
	// inactive until ctx is set; ken model_dir failure mentions mode = "bm25"; [[verify]] near-miss is noted.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"qwen3:8b"}]}`)
	}))
	defer ts.Close()

	parentDir, _ := filepath.EvalSymlinks(t.TempDir())
	subWS := filepath.Join(parentDir, "sub")
	if err := os.MkdirAll(subWS, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(parentDir, "config.toml")
	cfgBody := fmt.Sprintf(`state_dir = %q

[servers.ollama]
kind = "openai-remote"
url = %q
model = "qwen3:8b"

[ken]
mode = "hybrid"
model_dir = %q

[[verify]]
workspace = %q
build = "make build"
`, filepath.Join(parentDir, "state"), ts.URL, filepath.Join(parentDir, "missing-ken-weights"), parentDir)
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	dispatch([]string{"doctor", "-config", cfgPath, "-workspace", subWS}, &stdout, &stderr)
	out = stdout.String()
	for _, want := range []string{
		"ok    server ollama:",
		"window fitting and compaction are inactive until ctx is set on [servers.ollama]",
		"FAIL  ken:",
		`mode = "bm25"`,
		"[[verify]]",
		parentDir,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor diagnostics missing %q in:\n%s", want, out)
		}
	}

	// Untrusted linked git worktree fails trust check naming tack trust -yes none <mainRepo>; invalid .tack/config.toml
	// fails trust check; parent go.work surfaces [sandbox] read note.
	mainRepo, wt := makeRepoWithWorktree(t)
	stdout.Reset()
	stderr.Reset()
	dispatch([]string{"doctor", "-config", cfgPath, "-workspace", wt}, &stdout, &stderr)
	if got := stdout.String(); !strings.Contains(got, "FAIL  trust:") || !strings.Contains(got, "tack trust -yes none "+realPath(mainRepo)) {
		t.Errorf("untrusted worktree doctor output:\n%s", got)
	}

	badRepo := repoWithConfig(t, "[session]\nmax_mode = \"bogus\"\n")
	stdout.Reset()
	dispatch([]string{"doctor", "-config", cfgPath, "-workspace", badRepo}, &stdout, &stderr)
	if got := stdout.String(); !strings.Contains(got, "FAIL  trust:") || !strings.Contains(got, "not a mode") {
		t.Errorf("invalid .tack/config.toml doctor output:\n%s", got)
	}

	gwTop, _ := filepath.EvalSymlinks(t.TempDir())
	gwWS := filepath.Join(gwTop, "mod")
	if err := os.MkdirAll(gwWS, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gwTop, "go.work"), []byte("go 1.27\nuse ./mod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	dispatch([]string{"doctor", "-config", cfgPath, "-workspace", gwWS}, &stdout, &stderr)
	if got := stdout.String(); !strings.Contains(got, "ok    trust:") || !strings.Contains(got, "[sandbox] read") {
		t.Errorf("parent go.work doctor output:\n%s", got)
	}
}

func TestServersAddRemoveSetMainAndFlags(t *testing.T) {
	// Help on servers and subcommands writes to stdout and exits 0.
	for _, argv := range [][]string{
		{"servers", "-h"},
		{"servers", "--help"},
		{"servers", "list", "-h"},
		{"servers", "add", "--help"},
		{"servers", "remove", "-h"},
		{"servers", "set-main", "-h"},
	} {
		var stdout, stderr bytes.Buffer
		if code := dispatch(argv, &stdout, &stderr); code != exitOK || stderr.Len() != 0 || stdout.Len() == 0 {
			t.Fatalf("%v: code=%d out=%q err=%q", argv, code, stdout.String(), stderr.String())
		}
	}

	// Extra positional args print an explicit unexpected-argument error.
	for _, argv := range [][]string{
		{"servers", "list", "extra"},
		{"servers", "add", "a", "b", "-url", "http://127.0.0.1:11434"},
		{"servers", "remove", "a", "b"},
		{"servers", "set-main", "a", "b"},
	} {
		var stdout, stderr bytes.Buffer
		if code := dispatch(argv, &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "unexpected argument") {
			t.Fatalf("%v: code=%d err=%q", argv, code, stderr.String())
		}
	}

	dir, err := os.MkdirTemp("/tmp", "tksrv") // short for daemon lock/socket checks
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfgPath := filepath.Join(dir, "config.toml")
	modelPath := filepath.Join(dir, "qwen.gguf")
	if err := os.WriteFile(modelPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Validation error names cfgPath, never a temporary .config-*.toml file.
	{
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"servers", "add", "broken", "-config", cfgPath, "-kind", "openai-remote"}, &stdout, &stderr)
		if code != exitError || strings.Contains(stderr.String(), ".config-") || !strings.Contains(stderr.String(), cfgPath) {
			t.Fatalf("validation error path leak: code=%d err=%q", code, stderr.String())
		}
	}

	// Add with <name> BEFORE flags, plus -ctx on openai-remote.
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"servers", "add", "ollama", "-config", cfgPath, "-kind", "openai-remote",
		"-url", "http://127.0.0.1:11434", "-model", "qwen3:8b", "-ctx", "16384"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("add ollama (<name> first): code=%d err=%s", code, stderr.String())
	}

	// Hold daemon lock in default state dir (set state_dir in file first so daemon warning triggers in isolated dir).
	stateDir := filepath.Join(dir, "s")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append([]byte(fmt.Sprintf("state_dir = %q\n", stateDir)), raw...), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := daemon.Acquire(stateDir, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	// Add goinfer-child with -args, -allow-devel, and -main, and verify running-daemon restart warning.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"servers", "add", "mac", "-config", cfgPath, "-kind", "goinfer-child",
		"-binary", "goinfer-serve", "-model-path", modelPath, "-ctx", "16384",
		"-args", "-backend", "-args", "metal", "-allow-devel", "-main"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("add mac child: code=%d err=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "daemon") {
		t.Errorf("expected running-daemon restart warning on stderr, got %q", stderr.String())
	}
	cfg, err := config.LoadSession(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mac := cfg.Servers["mac"]
	if cfg.Main != "mac" || !mac.AllowDevel || !slices.Equal(mac.Args, []string{"-backend", "metal"}) {
		t.Fatalf("loaded after add mac: main=%q mac=%+v", cfg.Main, mac)
	}

	// set-main switches main back to ollama.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"servers", "set-main", "ollama", "-config", cfgPath}, &stdout, &stderr); code != exitOK {
		t.Fatalf("set-main ollama: code=%d err=%s", code, stderr.String())
	}
	if cfg, err = config.LoadSession(cfgPath); err != nil || cfg.Main != "ollama" {
		t.Fatalf("after set-main: main=%q err=%v", cfg.Main, err)
	}

	// remove mac leaves ollama intact; removing the sole remaining server is refused cleanly.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"servers", "remove", "mac", "-config", cfgPath}, &stdout, &stderr); code != exitOK {
		t.Fatalf("remove mac: code=%d err=%s", code, stderr.String())
	}
	if cfg, err = config.LoadSession(cfgPath); err != nil || len(cfg.Servers) != 1 || cfg.Main != "ollama" {
		t.Fatalf("after remove mac: %+v err=%v", cfg, err)
	}
	stderr.Reset()
	if code := dispatch([]string{"servers", "remove", "ollama", "-config", cfgPath}, &stdout, &stderr); code != exitError {
		t.Fatalf("removing sole server: code=%d, want %d", code, exitError)
	}
}

func TestModelsExitCodeAndHelp(t *testing.T) {
	for _, argv := range [][]string{{"models", "-h"}, {"models", "--help"}, {"models", "list", "-h"}} {
		var stdout, stderr bytes.Buffer
		if code := dispatch(argv, &stdout, &stderr); code != exitOK || stderr.Len() != 0 || !strings.Contains(stdout.String(), "tack models") {
			t.Fatalf("%v: code=%d out=%q err=%q", argv, code, stdout.String(), stderr.String())
		}
	}
	{
		var stdout, stderr bytes.Buffer
		if code := dispatch([]string{"models", "list", "extra"}, &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "unexpected argument") {
			t.Fatalf("models list extra: code=%d err=%q", code, stderr.String())
		}
	}

	// Unreachable remote server returns exitError (1) even when -server is omitted.
	cfg := writeConfig(t, "http://127.0.0.1:1")
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"models", "list", "-config", cfg}, &stdout, &stderr); code != exitError {
		t.Fatalf("models list unreachable without -server: code=%d, want %d\nout=%s", code, exitError, stdout.String())
	}
}

func TestCoreOptionsFormatsOpenAIServerCapabilities(t *testing.T) {
	cfg := &config.Config{
		Main: "ollama",
		Servers: map[string]config.Server{
			"ollama": {Kind: config.KindOpenAI, URL: "http://127.0.0.1:11434", Model: "qwen3:8b"},
			"local":  {Kind: config.KindRemote, URL: "http://127.0.0.1:8080", Model: "qwen3-8b"},
			"mac":    {Kind: config.KindChild, Binary: "goinfer-serve", ModelPath: "/m/q.gguf", Ctx: 16384},
		},
		Run: config.Run{Snapshots: new(true)},
	}
	opts := coreOptions(cfg, "ollama", t.TempDir(), nil, nil, io.Discard)
	want := []string{"goinfer@local", "goinfer@mac", "openai@ollama"}
	if !slices.Equal(opts.Servers, want) {
		t.Fatalf("opts.Servers = %q, want %q", opts.Servers, want)
	}
}
