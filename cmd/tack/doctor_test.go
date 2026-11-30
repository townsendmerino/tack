package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/core"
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
	os.WriteFile(filepath.Join(goWS, "go.mod"), []byte("module m\n"), 0o644)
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
		{"passes", goWS, shell.Result{}, nil, "go build ./... passed in the sandbox", false, false},
		{"code", goWS, shell.Result{Exit: 1, Output: "./x.go:3: undefined: c"}, nil, "the workspace does not build (exit 1): ./x.go:3: undefined: c", false, true},
		{"toolchain", goWS, shell.Result{Exit: 127, Output: "go: not found"}, nil, "the environment: a program it needs is not installed", false, true},
		{"denied", goWS, shell.Result{Exit: 1, Output: "mkdir /x: operation not permitted"}, nil, "the environment: the sandbox refused", false, true},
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
		line, err := doctorBuild(context.Background(), edit, c.ws, time.Minute)
		got := line
		if err != nil {
			got = err.Error()
		}
		if errors.Is(err, errNA) != c.na || (err != nil && !errors.Is(err, errNA)) != c.fail || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, %v; want n/a=%v fail=%v and %q", c.name, line, err, c.na, c.fail, c.want)
		}
		if c.edit == nil && !c.na && (len(sh.ran) != 1 || sh.ran[0] != "go build ./...") {
			t.Errorf("%s: ran %q", c.name, sh.ran)
		}
		if c.na && len(sh.ran) != 0 {
			t.Errorf("%s: ran %q where no check applies", c.name, sh.ran)
		}
	}
}

// TestDoctorKenWithoutKenIsNA: with no [ken], the ken line is n/a, not a failure: the tools are off by choice.
func TestDoctorKenWithoutKenIsNA(t *testing.T) {
	if _, err := doctorKen(context.Background(), nil, t.TempDir(), time.Minute); !errors.Is(err, errNA) {
		t.Fatalf("%v, want n/a", err)
	}
}

// TestDoctorCommand: tack doctor through dispatch with a config whose one server does not answer: every line prints,
// the server's is FAIL, and the exit code is 1. It starts no daemon and leaves no HALT file.
func TestDoctorCommand(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	ws := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := dispatch([]string{"doctor", "-config", cfg, "-workspace", ws}, &stdout, &stderr)
	out := stdout.String()
	for _, want := range []string{"ok    config: ", "ok    halt: not halted", "ok    daemon: not running", "FAIL  server local: ",
		"n/a   ken: no [ken]", "sandbox: ", "n/a   build check: tack knows no build check", "tack doctor: "} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if code != exitError {
		t.Errorf("exit %d with a server down", code)
	}
	if strings.Count(out, "\n") != 8 {
		t.Errorf("%d lines, want 8 (7 checks and the count):\n%s", strings.Count(out, "\n"), out)
	}
}
