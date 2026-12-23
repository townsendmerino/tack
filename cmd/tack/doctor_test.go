package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/shell"
)

// TestRunDoctorPrintsOneLineEach: each check prints one line, ok, FAIL or n/a with what it found (a multi-line error
// folded), then the count; any FAIL makes the exit code 1 and n/a does not.
func TestRunDoctorPrintsOneLineEach(t *testing.T) {
	ok := doctorCheck{"a", func(context.Context) (string, error) { return "fine", nil }}
	na := doctorCheck{"b", func(context.Context) (string, error) { return "", fmt.Errorf("does not apply: %w", errNA) }}
	bad := doctorCheck{"c", func(context.Context) (string, error) { return "", errors.New("broken\non two lines") }}
	var out bytes.Buffer
	if code := runDoctor(context.Background(), []doctorCheck{ok, na}, &out); code != exitOK {
		t.Fatalf("ok and n/a: exit %d\n%s", code, out.String())
	}
	out.Reset()
	code := runDoctor(context.Background(), []doctorCheck{ok, na, bad}, &out)
	want := "ok    a: fine\nn/a   b: does not apply\nFAIL  c: broken on two lines\ntack doctor: 1 passed, 1 failed, 1 n/a\n"
	if code != exitError || out.String() != want {
		t.Fatalf("exit %d\n%s\nwant\n%s", code, out.String(), want)
	}
}

// scriptedShell answers every command with one result.
type scriptedShell struct {
	res  shell.Result
	ran  []string
	errs error
}

func (s *scriptedShell) Run(_ context.Context, command string, _ time.Duration) (shell.Result, error) {
	s.ran = append(s.ran, command)
	return s.res, s.errs
}

// TestDoctorBuild: the build check runs Go's build where there is a go.mod and nothing where tack knows no check (n/a);
// a failure says whether it is the environment's or the code's, and an edit kit that cannot be made (no sandbox) fails.
func TestDoctorBuild(t *testing.T) {
	goWS := t.TempDir()
	if err := os.WriteFile(filepath.Join(goWS, "go.mod"), []byte("module m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	kit := func(sh *scriptedShell) func(string, sandbox.Target) (core.EditKit, error) {
		return func(string, sandbox.Target) (core.EditKit, error) { return core.EditKit{Shell: sh}, nil }
	}
	cases := []struct {
		name, ws string
		res      shell.Result
		edit     func(string, sandbox.Target) (core.EditKit, error)
		want     string
		na, fail bool
	}{
		{"passes", goWS, shell.Result{}, nil, "go build -o /dev/null ./... passed in the sandbox", false, false},
		{"code", goWS, shell.Result{Exit: 1, Output: "./x.go:3: undefined: c"}, nil, "the workspace does not build (exit 1): ./x.go:3: undefined: c", false, true},
		{"toolchain", goWS, shell.Result{Exit: 127, Output: `"go": executable file not found in $PATH`}, nil, "the environment: a program it needs is not installed", false, true},
		{"denied", goWS, shell.Result{Exit: 1, Output: "go: creating work dir: mkdir /x: operation not permitted"}, nil, "the environment: the sandbox refused", false, true},
		{"a test's own denial", goWS, shell.Result{Exit: 1, Output: "    x_test.go:9: open /x: operation not permitted"}, nil, "the workspace does not build", false, true},
		{"hang", goWS, shell.Result{Exit: -1, Stopped: "the command ran past its timeout (1m0s) and was killed"}, nil, "did not finish within 1m0s", false, true},
		{"first error kept", goWS, shell.Result{Exit: 1, Output: "# example.com/w\n./x.go:3:30: undefined: c"}, nil, "(exit 1): ./x.go:3:30: undefined: c", false, true},
		{"no sandbox", goWS, shell.Result{}, func(string, sandbox.Target) (core.EditKit, error) {
			return core.EditKit{}, errors.New("edit mode needs tack's sandbox, which is macOS-only")
		}, "macOS-only", false, true},
		{"no check known", t.TempDir(), shell.Result{}, nil, "tack knows no build check", true, false},
	}
	for _, c := range cases {
		sh := &scriptedShell{res: c.res}
		edit := c.edit
		if edit == nil {
			edit = kit(sh)
		}
		line, err := doctorBuild(context.Background(), edit, c.ws, "", time.Minute)
		got := line
		if err != nil {
			got = err.Error()
		}
		if errors.Is(err, errNA) != c.na || (err != nil && !errors.Is(err, errNA)) != c.fail || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, %v; want n/a=%v fail=%v and %q", c.name, line, err, c.na, c.fail, c.want)
		}
		if c.edit == nil && !c.na && (len(sh.ran) != 1 || sh.ran[0] != "go build -o /dev/null ./...") {
			t.Errorf("%s: ran %q", c.name, sh.ran)
		}
		if c.na && len(sh.ran) != 0 {
			t.Errorf("%s: ran %q where no check applies", c.name, sh.ran)
		}
	}
}

// TestDoctorInstructions: reports n/a when disabled or absent, ok with token count against the window budget (and head
// vs section mode when over budget), and FAIL when invisible characters are present.
func TestDoctorInstructions(t *testing.T) {
	baseCfg := &config.Config{Main: "local", Servers: map[string]config.Server{"local": {Ctx: 16384}}}

	// Missing instruction file -> n/a.
	if _, err := doctorInstructions(t.TempDir(), baseCfg); !errors.Is(err, errNA) {
		t.Fatalf("missing: %v, want n/a", err)
	}

	// Disabled by config -> n/a even when a file exists.
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("Be brief.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	disabled := *baseCfg
	disabled.Run.NoInstructions = true
	if _, err := doctorInstructions(ws, &disabled); !errors.Is(err, errNA) || !strings.Contains(err.Error(), "no_instructions") {
		t.Fatalf("disabled: %v, want n/a mentioning no_instructions", err)
	}

	// Fits budget -> ok.
	line, err := doctorInstructions(ws, baseCfg)
	if err != nil || !strings.Contains(line, "CLAUDE.md:") || !strings.Contains(line, "fits 15% budget of ~2457 for 16384 window") {
		t.Fatalf("fits: %q, %v", line, err)
	}

	// Over budget -> ok with mode; AGENTS.md takes precedence over CLAUDE.md.
	big := strings.Repeat("Rule line for testing token budgets.\n", 300)
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	line, err = doctorInstructions(ws, baseCfg)
	if err != nil || !strings.Contains(line, "AGENTS.md:") || !strings.Contains(line, "over 15% budget") || !strings.Contains(line, "section mode") {
		t.Fatalf("over section: %q, %v", line, err)
	}
	headCfg := *baseCfg
	headCfg.Run.InstructionsHead = true
	line, err = doctorInstructions(ws, &headCfg)
	if err != nil || !strings.Contains(line, "head mode") {
		t.Fatalf("over head: %q, %v", line, err)
	}

	// Invisible / bidi characters -> FAIL.
	badWS := t.TempDir()
	if err := os.WriteFile(filepath.Join(badWS, "CLAUDE.md"), []byte("ok\u202ehidden\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := doctorInstructions(badWS, baseCfg); err == nil || errors.Is(err, errNA) || !strings.Contains(err.Error(), "U+202E") {
		t.Fatalf("invisible: %v, want FAIL naming U+202E", err)
	}
}

// TestDoctorKenWithoutKenIsNA: with no [ken], the ken line is n/a, not a failure: the tools are off by choice.
func TestDoctorKenWithoutKenIsNA(t *testing.T) {
	if _, err := doctorKen(context.Background(), nil, t.TempDir(), time.Minute); !errors.Is(err, errNA) {
		t.Fatalf("%v, want n/a", err)
	}
}

// TestDoctorCommand: tack doctor through dispatch with a config whose one server does not answer: every line prints,
// the server's is FAIL, and the exit code is 1. The sandbox line is per system: ok on macOS, and FAIL elsewhere, where
// tack has no sandbox; the count line shows the server's failure counted on either.
func TestDoctorCommand(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	ws := t.TempDir()
	sandboxLine, count := "ok    sandbox: a command runs in it", "tack doctor: 5 passed, 1 failed, 3 n/a"
	if runtime.GOOS != "darwin" {
		sandboxLine, count = "FAIL  sandbox: edit mode needs tack's sandbox, which is macOS-only", "tack doctor: 4 passed, 2 failed, 3 n/a"
	}
	var stdout, stderr bytes.Buffer
	code := dispatch([]string{"doctor", "-config", cfg, "-workspace", ws}, &stdout, &stderr)
	out := stdout.String()
	for _, want := range []string{"ok    config: ", "ok    halt: not halted", "ok    daemon: not running", "FAIL  server local: ",
		"n/a   ken: no [ken]", "ok    trust: ", "n/a   instructions: no AGENTS.md, CLAUDE.md or CONTEXT.md", sandboxLine, "n/a   build check: tack knows no build check", count} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if code != exitError {
		t.Errorf("exit %d with a server down", code)
	}
	if strings.Count(out, "\n") != 10 {
		t.Errorf("%d lines, want 10 (9 checks and the count):\n%s", strings.Count(out, "\n"), out)
	}
}

// TestDoctorLoadRefusesBesideADaemon: with -load, a goinfer-child server is not started while a daemon holds tack's lock,
// since the daemon's own child may hold the model; the server's line says so and nothing is run.
func TestDoctorLoadRefusesBesideADaemon(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "tkdoc") // short: the daemon's socket path must fit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	model := filepath.Join(dir, "m.gguf")
	cfgPath := filepath.Join(dir, "config.toml")
	body := fmt.Sprintf("state_dir = %q\n[servers.mac]\nkind = \"goinfer-child\"\nbinary = \"/nonexistent/goinfer-serve\"\nmodel_path = %q\nctx = 4096\n",
		filepath.Join(dir, "s"), model)
	if err := errors.Join(os.WriteFile(model, []byte("x"), 0o600), os.WriteFile(cfgPath, []byte(body), 0o600)); err != nil {
		t.Fatal(err)
	}
	lock, err := daemon.Acquire(filepath.Join(dir, "s"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	var stdout, stderr bytes.Buffer
	dispatch([]string{"doctor", "-load", "-config", cfgPath, "-workspace", t.TempDir()}, &stdout, &stderr)
	if out := stdout.String(); !strings.Contains(out, "FAIL  server mac: -load starts no model beside a daemon's") {
		t.Fatalf("no refusal in\n%s", out)
	}
}

// TestOneLineCutsAtARune: a long line is cut at a rune boundary, never inside a multi-byte character.
func TestOneLineCutsAtARune(t *testing.T) {
	s := oneLine(strings.Repeat("a", 299) + "é and more")
	if !utf8.ValidString(s) || !strings.HasSuffix(s, "…") || len(s) > 300+len("…") {
		t.Fatalf("%q", s)
	}
}

// TestDoctorBuildRunsTheDeclaredCheck: the build check is the [[verify]] build declared for the workspace; a workspace
// with neither a declared build nor a go.mod is n/a with the hint to declare one. Through tack doctor, a workspace whose
// [[verify]] declares only a test suite gets no build check from it: the suite never runs.
func TestDoctorBuildRunsTheDeclaredCheck(t *testing.T) {
	ws := t.TempDir()
	sh := &scriptedShell{}
	edit := func(string, sandbox.Target) (core.EditKit, error) { return core.EditKit{Shell: sh}, nil }
	line, err := doctorBuild(context.Background(), edit, ws, "make build", time.Minute)
	if err != nil || len(sh.ran) != 1 || sh.ran[0] != "make build" || !strings.HasPrefix(line, "make build passed") {
		t.Fatalf("declared: %q, %v, ran %q", line, err, sh.ran)
	}
	if _, err := doctorBuild(context.Background(), edit, t.TempDir(), "", time.Minute); !errors.Is(err, errNA) ||
		!strings.Contains(err.Error(), "declare one as build in [[verify]]") {
		t.Fatalf("neither: %v", err)
	}
	cfg := writeConfig(t, "http://127.0.0.1:1")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	suite := fmt.Sprintf("[[verify]]\nworkspace = %q\ncommands = [\"make test\"]\n", ws) // after the top-level keys
	withSuite := bytes.Replace(b, []byte("[servers.local]"), []byte(suite+"[servers.local]"), 1)
	if bytes.Equal(withSuite, b) {
		t.Fatalf("no [servers.local] to put [[verify]] before:\n%s", b)
	}
	if err := os.WriteFile(cfg, withSuite, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	dispatch([]string{"doctor", "-config", cfg, "-workspace", ws}, &stdout, &stderr)
	if out := stdout.String(); !strings.Contains(out, "n/a   build check: tack knows no build check") || strings.Contains(out, "make test") {
		t.Fatalf("a [[verify]] test suite became the build check:\n%s\n%s", out, stderr.String())
	}
}
