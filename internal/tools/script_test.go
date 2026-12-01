package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/shell"
)

type noShell struct{ ran *int }

func (n noShell) Run(context.Context, string, time.Duration) (shell.Result, error) {
	*n.ran++
	return shell.Result{}, nil
}

// scriptSet is a set with code mode and every kind of tool around it: the edit tools, a shell and done.
func scriptSet(t *testing.T, limit func(context.Context) (int, bool)) (*Set, *Workspace, *int) {
	t.Helper()
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\nfunc A() {}\n"), 0o644)
	os.WriteFile(filepath.Join(root, "b.go"), []byte("package a\n\nfunc B() {}\n"), 0o644)
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	ran := new(int)
	return New(Options{Write: true, Shell: noShell{ran}, Done: true, CodeMode: true, ScriptCalls: limit}), ws, ran
}

func runScript(t *testing.T, s *Set, ws *Workspace, script string) Result {
	t.Helper()
	tool, ok := s.Get(ScriptTool)
	if !ok {
		t.Fatal("no run_script in a set with CodeMode")
	}
	in, _ := json.Marshal(map[string]string{"script": script})
	r, err := tool.Run(context.Background(), ws, in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestAScriptReturnsOnlyWhatItPrints: three read-only calls; their whole results reach the script, only its print
// returns, each call is counted, and the calls and whole outputs come back for the store.
func TestAScriptReturnsOnlyWhatItPrints(t *testing.T) {
	s, ws, _ := scriptSet(t, nil)
	r := runScript(t, s, ws, `
hits = grep(pattern="func ")
a = read(path="a.go")
b = read(path="b.go")
print("A" if "func A" in a else "-", "B" if "func B" in b else "-", len(hits.splitlines()))
`)
	if r.IsError || r.Text != "A B 2\n" || r.Calls != 3 {
		t.Fatalf("result %q, error %v, calls %d", r.Text, r.IsError, r.Calls)
	}
	for _, want := range []string{"### grep ", "### read {\"path\":\"a.go\"}", "func A() {}", "### read {\"path\":\"b.go\"}"} {
		if !strings.Contains(r.Outputs, want) {
			t.Errorf("Outputs lack %q:\n%s", want, r.Outputs)
		}
	}
}

// TestAScriptNamingAWriteToolIsRefusedBeforeItRuns: bash, edit, write and done are not functions in a script, so a
// script naming one fails to resolve, and nothing in it runs, not even the calls before it.
func TestAScriptNamingAWriteToolIsRefusedBeforeItRuns(t *testing.T) {
	s, ws, ran := scriptSet(t, nil)
	for _, name := range []string{"bash(command=\"ls\")", "edit(path=\"a.go\", old_string=\"A\", new_string=\"C\")",
		"write(path=\"c.go\", content=\"x\")", "done(reason=\"x\")", "run_script(script=\"print(1)\")"} {
		r := runScript(t, s, ws, "print(\"before\")\nread(path=\"a.go\")\n"+name+"\n")
		if !r.IsError || r.Calls != 0 || strings.Contains(r.Text, "before\n(") || !strings.Contains(r.Text, "undefined") {
			t.Errorf("%s: result %q, calls %d", name, r.Text, r.Calls)
		}
	}
	if *ran != 0 {
		t.Errorf("the shell ran %d times", *ran)
	}
	if b, _ := os.ReadFile(filepath.Join(ws.Root(), "a.go")); !strings.Contains(string(b), "func A()") {
		t.Error("a.go changed")
	}
}

// TestAScriptsInnerCallsStopAtTheBudget: with two calls left in the turn, the third call fails the script, and two are
// counted.
func TestAScriptsInnerCallsStopAtTheBudget(t *testing.T) {
	s, ws, _ := scriptSet(t, func(context.Context) (int, bool) { return 2, true })
	r := runScript(t, s, ws, "for p in [\"a.go\", \"b.go\", \"a.go\"]:\n    print(len(read(path=p)))\n")
	if !r.IsError || r.Calls != 2 || !strings.Contains(r.Text, "budget is spent") || !strings.Contains(r.Text, "printed before it failed:\n44\n44") {
		t.Errorf("result %q, calls %d", r.Text, r.Calls)
	}
}

// TestAScriptErrorSaysWhere: a syntax error and a runtime error both come back as an error result naming the line.
func TestAScriptErrorSaysWhere(t *testing.T) {
	s, ws, _ := scriptSet(t, nil)
	if r := runScript(t, s, ws, "x = 1\nprint(x\n"); !r.IsError || !strings.Contains(r.Text, "script.star:3") {
		t.Errorf("syntax error: %q", r.Text)
	}
	if r := runScript(t, s, ws, "x = 1\ny = x + \"a\"\n"); !r.IsError || !strings.Contains(r.Text, "script.star:2") {
		t.Errorf("runtime error: %q", r.Text)
	}
	if r := runScript(t, s, ws, "read(\"a.go\")\n"); !r.IsError || !strings.Contains(r.Text, "keyword arguments") {
		t.Errorf("positional argument: %q", r.Text)
	}
}

// TestAScriptThatNeverEndsIsStopped: a loop with no calls ends at the step limit, as an error.
func TestAScriptThatNeverEndsIsStopped(t *testing.T) {
	s, ws, _ := scriptSet(t, nil)
	start := time.Now()
	if r := runScript(t, s, ws, "while True:\n    pass\n"); !r.IsError {
		t.Errorf("result %q", r.Text)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("took %s", d)
	}
}

// TestCodeModeOffListsNoScriptTool: without CodeMode the set has no run_script.
func TestCodeModeOffListsNoScriptTool(t *testing.T) {
	if _, ok := New(Options{Write: true}).Get(ScriptTool); ok {
		t.Error("run_script listed with CodeMode off")
	}
}
