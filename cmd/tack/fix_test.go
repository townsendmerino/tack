package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/shell"
)

const fixTest = "go test -run TestA ./pkg"

// fixKit is shellKit with a permission engine, as a sandbox's kit has: verdictShell answers, and the engine checks the
// named test.
func fixKit(ws string, cmds *[]string) func(string, sandbox.Target) (core.EditKit, error) {
	return func(root string, _ sandbox.Target) (core.EditKit, error) {
		return core.EditKit{Shell: verdictShell{ws: ws, commands: cmds}, Engine: &perms.Engine{Root: root, Sandboxed: true, Path: os.Getenv("PATH")}}, nil
	}
}

// fixTestFile is pkg/a_test.go with TestA, the named test, and TestOther.
const fixTestFile = "package pkg\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A() != 1 {\n\t\tt.Fatal(\"A\")\n\t}\n}\n\nfunc TestOther(t *testing.T) {\n\tif B() != 2 {\n\t\tt.Fatal(\"B\")\n\t}\n}\n"

func writeTestFile(t *testing.T, ws, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, "pkg", "a_test.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixRepo is bestOfRepo with fixTestFile committed.
func fixRepo(t *testing.T) string {
	t.Helper()
	ws := bestOfRepo(t)
	writeTestFile(t, ws, fixTestFile)
	gitIn(t, ws, "commit", "-qam", "TestA")
	return ws
}

// TestFixRun: tack fix past its setup, with the named test answered by verdictShell (it passes when pkg/a.go says
// good). Each case names the behavior it checks.
func TestFixRun(t *testing.T) {
	fix := func(ws string, cmds *[]string, bestOf int, attempt func(n int, prompt string) int) (int, []string, string) {
		var prompts []string
		var stderr bytes.Buffer
		n := 0
		f := fixRun{ws: ws, test: fixTest, task: "Keep the API.", edit: fixKit(ws, cmds), bestOf: bestOf,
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
		ws := fixRepo(t)
		setA(ws, "good")
		var cmds []string
		code, prompts, msg := fix(ws, &cmds, 1, func(int, string) int { t.Fatal("a session started"); return 0 })
		if code != exitOK || len(prompts) != 0 || len(cmds) != 1 || !strings.Contains(msg, "already passes") {
			t.Fatalf("code %d, prompts %d, ran %q, said %q", code, len(prompts), cmds, msg)
		}
	})
	t.Run("the first message carries the task, the test and its failing output; the test after it is the verdict", func(t *testing.T) {
		ws := fixRepo(t)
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
		if code, _, msg := fix(fixRepo(t), &cmds, 1, func(int, string) int { return exitOK }); code != exitStillFails || !strings.Contains(msg, "still fails (exit 1)") {
			t.Errorf("code %d, said %q", code, msg)
		}
		if code, _, _ := fix(fixRepo(t), &cmds, 1, func(int, string) int { return exitBudget }); code != exitBudget {
			t.Errorf("a budget stop: code %d", code)
		}
	})
	t.Run("a pass made by changing the named test is no pass", func(t *testing.T) {
		for name, edit := range map[string]string{
			"a weakened assertion":            strings.Replace(fixTestFile, "A() != 1", "false", 1),
			"a skip":                          strings.Replace(fixTestFile, "\tif A() != 1", "\tt.Skip()\n\tif A() != 1", 1),
			"a rename -run still matches":     strings.Replace(fixTestFile, "func TestA(", "func TestAB(", 1),
			"another test in its file edited": strings.Replace(fixTestFile, "B() != 2", "B() != 3", 1),
		} {
			ws := fixRepo(t)
			var cmds []string
			code, _, msg := fix(ws, &cmds, 1, func(int, string) int { setA(ws, "good"); writeTestFile(t, ws, edit); return exitOK })
			if code != exitStillFails || !strings.Contains(msg, "touched the named test") || strings.Contains(msg, "passes now") {
				t.Errorf("%s: code %d, said %q", name, code, msg)
			}
		}
	})
	t.Run("an edit to a test file in another package is reported beside the verdict", func(t *testing.T) {
		ws := fixRepo(t)
		var cmds []string
		code, _, msg := fix(ws, &cmds, 1, func(int, string) int {
			setA(ws, "good")
			if err := os.WriteFile(filepath.Join(ws, "pkg2", "b_test.go"), []byte("package pkg2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return exitOK
		})
		if code != exitOK || !strings.Contains(msg, "other changes to test files: added pkg2/b_test.go") {
			t.Errorf("code %d, said %q", code, msg)
		}
	})
	t.Run("best_of keeps the first attempt whose non-test change makes the named test pass", func(t *testing.T) {
		ws := fixRepo(t)
		var cmds []string
		code, prompts, msg := fix(ws, &cmds, 3, func(n int, _ string) int {
			switch n {
			case 1: // the test made to pass by editing it: not kept
				setA(ws, "good")
				writeTestFile(t, ws, strings.Replace(fixTestFile, "A() != 1", "false", 1))
			case 2: // a test edited alone: not counted
				writeTestFile(t, ws, fixTestFile+"\n")
			case 3:
				setA(ws, "good")
			}
			return exitOK
		})
		if code != exitOK || len(prompts) != 3 || !strings.Contains(readA(ws), "good") {
			t.Fatalf("code %d, attempts %d, a.go %q", code, len(prompts), readA(ws))
		}
		for _, want := range []string{"attempt 1 of 3 fails verification: the attempt touched the named test", "attempt 2 of 3 fails verification: no file but tests changed"} {
			if !strings.Contains(msg, want) {
				t.Errorf("best_of said %q, want %q", msg, want)
			}
		}
		b, _ := os.ReadFile(filepath.Join(ws, "pkg", "a_test.go"))
		if string(b) != fixTestFile {
			t.Errorf("the kept tree has another attempt's test file: %q", b)
		}
		for _, c := range cmds {
			if c != fixTest {
				t.Errorf("best_of verified with %q, not the named test", c)
			}
		}
	})
	t.Run("a test that runs nothing stops before any session", func(t *testing.T) {
		ws := fixRepo(t)
		var cmds []string
		f := fixRun{ws: ws, test: fixTest, edit: func(root string, tg sandbox.Target) (core.EditKit, error) {
			k, _ := fixKit(ws, &cmds)(root, tg)
			k.Shell = resultShell{shell.Result{Output: "ok  \tm/pkg\t0.1s [no tests to run]\n"}}
			return k, nil
		}, attempt: func(string, io.Writer) int { t.Fatal("a session started"); return 0 }}
		var stderr bytes.Buffer
		if code := f.run(context.Background(), io.Discard, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "ran no tests") {
			t.Errorf("code %d, said %q", code, stderr.String())
		}
	})
}

// resultShell answers every command with one result.
type resultShell struct{ res shell.Result }

func (s resultShell) Run(context.Context, string, time.Duration) (shell.Result, error) {
	return s.res, nil
}

// TestFixPassed: a named test passed when it exited 0 and some test ran and did not only skip. go test -run TestX ./...
// passes with the packages without TestX saying [no tests to run] beside the one that ran it.
func TestFixPassed(t *testing.T) {
	for out, want := range map[string]bool{
		"ok  \tm/pkg\t0.1s\n":                   true,
		"ok  \tm/pkg\t0.1s [no tests to run]\n": false,
		"?   \tm/pkg\t[no test files]\n":        false,
		"ok  \tm/pkg\t0.1s\nok  \tm/q\t0.1s [no tests to run]\n?   \tm/r\t[no test files]\n":                      true,
		"ok  \tm/q\t0.1s [no tests to run]\n?   \tm/r\t[no test files]\n":                                         false,
		"=== RUN   TestA\n--- SKIP: TestA (0.00s)\nPASS\nok  \tm/pkg\t0.1s\n":                                     false,
		"=== RUN   TestA\n--- PASS: TestA (0.00s)\n=== RUN   TestB\n--- SKIP: TestB (0.00s)\nok  \tm/pkg\t0.1s\n": true,
		"1 passed in 0.01s\n":            true,
		"1 skipped in 0.01s\n":           false,
		"1 passed, 2 skipped in 0.01s\n": true,
		"no tests ran in 0.01s\n":        false,
	} {
		if got := passed(shell.Result{Output: out}); got != want {
			t.Errorf("%q: %v, want %v", out, got, want)
		}
	}
	if passed(shell.Result{Exit: 1, Output: "ok"}) {
		t.Error("exit 1 passed")
	}
}

// TestNamedTests: the named test's names, from go test's -run (its top level) and pytest's node ids; anything tack can't
// read names every test.
func TestNamedTests(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pytest"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	for _, c := range []struct {
		test     string
		yes, no  []string
		allNamed bool
	}{
		{test: "go test -run ^TestA$ ./pkg", yes: []string{"TestA"}, no: []string{"TestAB", "TestB"}},
		{test: "go test -run=TestA/sub ./...", yes: []string{"TestA", "TestAB"}, no: []string{"TestB"}},
		{test: "go test ./pkg", allNamed: true},
		{test: "pytest tests/test_a.py::test_x[1] tests/test_a.py::TestC::test_y", yes: []string{"test_x", "test_y"}, no: []string{"test_z"}},
		{test: "pytest -k fast tests", allNamed: true},
		{test: "pytest tests/test_a.py tests/test_b.py::test_x", allNamed: true},
		{test: "pytest tests/test_a.py::TestC", allNamed: true},
		{test: "pytest tests/test_a.py::TestC::test_y", yes: []string{"test_y"}, no: []string{"test_x"}},
	} {
		named := namedTests(eng.Analyze(c.test)[0])
		if c.allNamed {
			if named != nil {
				t.Errorf("%q: names some, want every test", c.test)
			}
			continue
		}
		for _, n := range c.yes {
			if !named(n) {
				t.Errorf("%q: %s not named", c.test, n)
			}
		}
		for _, n := range c.no {
			if named(n) {
				t.Errorf("%q: %s named", c.test, n)
			}
		}
	}
}

// TestFixTestIsOneCommand: the named test is one command running one program; anything else, and any test without an
// engine to check it, is refused before it runs.
func TestFixTestIsOneCommand(t *testing.T) {
	ws := t.TempDir()
	var ran []string
	kit := fixKit(ws, &ran)
	for _, test := range []string{"go test ./... && rm -rf x", "go test ./... | tail", "cd pkg", "go test $PKG"} {
		if _, _, why := runTest(context.Background(), kit, ws, test); why == "" {
			t.Errorf("%q ran", test)
		}
	}
	if _, _, why := runTest(context.Background(), shellKit(ws, &ran), ws, fixTest); !strings.Contains(why, "no permission engine") {
		t.Errorf("with no engine: %q", why)
	}
	if len(ran) != 0 {
		t.Fatalf("ran %q", ran)
	}
	if _, _, why := runTest(context.Background(), kit, ws, fixTest); why != "" || len(ran) != 1 {
		t.Errorf("%q: %s; ran %q", fixTest, why, ran)
	}
}

// TestTrimOutput: long output keeps its start and, mostly, its end, on line boundaries, within the cap; a part with no line
// break is cut on a rune boundary.
func TestTrimOutput(t *testing.T) {
	var b strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	out := trimOutput(b.String(), 1000)
	if len(out) > 1000 || !strings.HasPrefix(out, "line 0\n") || !strings.HasSuffix(out, "line 1999\n") || !strings.Contains(out, " bytes cut …]\nline ") {
		t.Errorf("%d bytes: %q", len(out), out)
	}
	if trimOutput("short", 1000) != "short" {
		t.Error("short output changed")
	}
	wide := strings.Repeat("€", 2000) // three bytes a rune, no line break; a cap of 1005 puts the head's cut mid-rune
	if cut := trimOutput(wide, 1005); len(cut) > 1005 || !utf8.ValidString(cut) {
		t.Errorf("a cut with no line break: %d bytes, valid %v", len(cut), utf8.ValidString(cut))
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

// TestFixStopsOnOnlySkips: a test that only skips before the session stops tack fix: un-skipping it would change the
// named test, which no verdict accepts.
func TestFixStopsOnOnlySkips(t *testing.T) {
	ws := fixRepo(t)
	var cmds []string
	f := fixRun{ws: ws, test: fixTest, edit: func(root string, tg sandbox.Target) (core.EditKit, error) {
		k, _ := fixKit(ws, &cmds)(root, tg)
		k.Shell = resultShell{shell.Result{Output: "=== RUN   TestA\n--- SKIP: TestA (0.00s)\nPASS\nok  \tm/pkg\t0.1s\n"}}
		return k, nil
	}, attempt: func(string, io.Writer) int { t.Fatal("a session started"); return 0 }}
	var stderr bytes.Buffer
	if code := f.run(context.Background(), io.Discard, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "only skips") {
		t.Errorf("code %d, said %q", code, stderr.String())
	}
}

// TestFixVerifierSkipsConftest: under best_of, a conftest.py or a pytest settings file is not a change that qualifies an
// attempt, as a test file is not.
func TestFixVerifierSkipsConftest(t *testing.T) {
	var cmds []string
	v := testVerifier(fixKit(t.TempDir(), &cmds), fixTest, testGuard{})
	got := v.counted([]change{{path: "conftest.py"}, {path: "tests/conftest.py"}, {path: "pytest.ini"}, {path: "sub/pyproject.toml"}, {path: "pkg/a_test.go"}, {path: "pkg/a.go"}})
	if len(got) != 1 || got[0].path != "pkg/a.go" {
		t.Errorf("counted %v", got)
	}
}
