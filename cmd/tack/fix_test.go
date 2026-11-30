package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/shell"
)

const fixTest = "go test -run TestA ./pkg"

// TestFixRun: tack fix past its setup, with the named test answered by verdictShell (it passes when pkg/a.go says
// good). Each case names the behavior it checks.
func TestFixRun(t *testing.T) {
	fix := func(ws string, cmds *[]string, bestOf int, attempt func(n int, prompt string) int) (int, []string, string) {
		var prompts []string
		var stderr bytes.Buffer
		n := 0
		f := fixRun{ws: ws, test: fixTest, task: "Keep the API.", edit: shellKit(ws, cmds), bestOf: bestOf,
			attempt: func(prompt string, out io.Writer) int {
				n++
				prompts = append(prompts, prompt)
				fmt.Fprintf(out, "attempt %d\n", n)
				return attempt(n, prompt)
			}}
		code := f.run(context.Background(), io.Discard, &stderr)
		return code, prompts, stderr.String()
	}
	t.Run("a test that already passes stops before any session", func(t *testing.T) {
		ws := bestOfRepo(t)
		setA(ws, "good")
		var cmds []string
		code, prompts, msg := fix(ws, &cmds, 1, func(int, string) int { t.Fatal("a session started"); return 0 })
		if code != exitOK || len(prompts) != 0 || len(cmds) != 1 || !strings.Contains(msg, "already passes") {
			t.Fatalf("code %d, prompts %d, ran %q, said %q", code, len(prompts), cmds, msg)
		}
	})
	t.Run("the first message carries the task, the test and its failing output; the test after it is the verdict", func(t *testing.T) {
		ws := bestOfRepo(t)
		var cmds []string
		code, prompts, msg := fix(ws, &cmds, 1, func(int, string) int { setA(ws, "good"); return exitOK })
		if code != exitOK || len(prompts) != 1 || !strings.Contains(msg, "passes now") {
			t.Fatalf("code %d, prompts %d, said %q", code, len(prompts), msg)
		}
		p := prompts[0]
		if !strings.HasPrefix(p, "Keep the API.\n\n") || !strings.Contains(p, "This test fails: "+fixTest) || !strings.Contains(p, "```\nFAIL\n```") {
			t.Errorf("prompt %q", p)
		}
		if len(cmds) != 2 || cmds[0] != fixTest || cmds[1] != fixTest {
			t.Errorf("ran %q, want the test before and after", cmds)
		}
	})
	t.Run("a test still failing after the session is exitStillFails, or the session's own code", func(t *testing.T) {
		var cmds []string
		if code, _, msg := fix(bestOfRepo(t), &cmds, 1, func(int, string) int { return exitOK }); code != exitStillFails || !strings.Contains(msg, "still fails (exit 1)") {
			t.Errorf("code %d, said %q", code, msg)
		}
		if code, _, _ := fix(bestOfRepo(t), &cmds, 1, func(int, string) int { return exitBudget }); code != exitBudget {
			t.Errorf("a budget stop: code %d", code)
		}
	})
	t.Run("best_of keeps the first attempt whose named test passes", func(t *testing.T) {
		ws := bestOfRepo(t)
		var cmds []string
		code, prompts, _ := fix(ws, &cmds, 3, func(n int, _ string) int {
			setA(ws, map[int]string{1: "bad", 2: "good"}[n])
			return exitOK
		})
		if code != exitOK || len(prompts) != 2 || prompts[0] != prompts[1] || !strings.Contains(readA(ws), "good") {
			t.Fatalf("code %d, attempts %d, a.go %q", code, len(prompts), readA(ws))
		}
		for _, c := range cmds {
			if c != fixTest {
				t.Errorf("best_of verified with %q, not the named test", c)
			}
		}
	})
}

// TestFixPassed: go test exits 0 when -run matches nothing or the test file is gone; that is no pass.
func TestFixPassed(t *testing.T) {
	for out, want := range map[string]bool{
		"ok  \tm/pkg\t0.1s\n":                   true,
		"ok  \tm/pkg\t0.1s [no tests to run]\n": false,
		"?   \tm/pkg\t[no test files]\n":        false,
	} {
		if got := passed(shell.Result{Output: out}); got != want {
			t.Errorf("%q: %v, want %v", out, got, want)
		}
	}
	if passed(shell.Result{Exit: 1, Output: "ok"}) {
		t.Error("exit 1 passed")
	}
}

// TestFixTestIsOneCommand: the named test is one command running one program; anything else is refused before it runs.
func TestFixTestIsOneCommand(t *testing.T) {
	ws := t.TempDir()
	var ran []string
	kit := func(root string, _ sandbox.Target) (core.EditKit, error) {
		return core.EditKit{Shell: verdictShell{ws: ws, commands: &ran}, Engine: &perms.Engine{Root: root, Sandboxed: true, Path: os.Getenv("PATH")}}, nil
	}
	for _, test := range []string{"go test ./... && rm -rf x", "go test ./... | tail", "cd pkg", "go test $PKG"} {
		if _, why := runTest(context.Background(), kit, ws, test); why == "" {
			t.Errorf("%q ran", test)
		}
	}
	if _, why := runTest(context.Background(), kit, ws, fixTest); why != "" || len(ran) != 1 {
		t.Errorf("%q: %s; ran %q", fixTest, why, ran)
	}
}

// TestTrimOutput: long output keeps its start and, mostly, its end, on line boundaries, within the cap.
func TestTrimOutput(t *testing.T) {
	var b strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	out := trimOutput(b.String(), 1000)
	if len(out) > 1000+40 || !strings.HasPrefix(out, "line 0\n") || !strings.HasSuffix(out, "line 1999\n") || !strings.Contains(out, " bytes cut …]\nline ") {
		t.Errorf("%d bytes: %q", len(out), out)
	}
	if trimOutput("short", 1000) != "short" {
		t.Error("short output changed")
	}
}

// TestFixUsage: tack fix takes exactly one test.
func TestFixUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}, {"  "}} {
		if code := fixCmd(args, io.Discard, io.Discard); code != exitUsage {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}
