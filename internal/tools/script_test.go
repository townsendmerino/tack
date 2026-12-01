package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.starlark.net/starlark"

	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/shell"
)

type noShell struct{ ran *int }

func (n noShell) Run(context.Context, string, time.Duration) (shell.Result, error) {
	*n.ran++
	return shell.Result{}, nil
}

// scriptSet is a set with code mode and every kind of tool around it: the edit tools, a shell and done.
func scriptSet(t *testing.T) (*Set, *Workspace, *int) {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{"a.go": "package a\n\nfunc A() {}\n", "b.go": "package a\n\nfunc B() {}\n",
		".env": "TOKEN=hunter2-secret\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	ran := new(int)
	return New(Options{Write: true, Shell: noShell{ran}, Done: true, CodeMode: true}), ws, ran
}

func runScriptCtx(t *testing.T, ctx context.Context, tool Tool, ws *Workspace, script string) Result {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"script": script})
	r, err := tool.Run(ctx, ws, in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// passThrough is an InnerCall that runs s's tool directly, as the loop does less its budgets and redaction.
func passThrough(s *Set, ws *Workspace) context.Context {
	return WithInnerCall(context.Background(), func(ctx context.Context, name string, in json.RawMessage) (Result, error) {
		tool, _ := s.Get(name)
		return tool.Run(ctx, ws, in)
	})
}

func runScript(t *testing.T, s *Set, ws *Workspace, script string) Result {
	t.Helper()
	tool, ok := s.Get(ScriptTool)
	if !ok {
		t.Fatal("no run_script in a set with CodeMode")
	}
	return runScriptCtx(t, passThrough(s, ws), tool, ws, script)
}

// TestAScriptReturnsOnlyWhatItPrints: three read-only calls; their results reach the script, only its print returns,
// each call is counted, and the calls and outputs come back for the store.
func TestAScriptReturnsOnlyWhatItPrints(t *testing.T) {
	s, ws, _ := scriptSet(t)
	r := runScript(t, s, ws, `
hits = grep(pattern="func ")
a = read(path="a.go")
b = read(path="b.go", offset=1.0, limit=3.0)
print("A" if "func A" in a else "-", "B" if "func B" in b else "-", len(hits.splitlines()))
`)
	if r.IsError || r.Text != "A B 2\n" || r.Calls != 3 {
		t.Fatalf("result %q, error %v, calls %d", r.Text, r.IsError, r.Calls)
	}
	for _, want := range []string{"### grep ", "### read {\"path\":\"a.go\"}", "func A() {}", `"offset":1`} {
		if !strings.Contains(r.Outputs, want) {
			t.Errorf("Outputs lack %q:\n%s", want, r.Outputs)
		}
	}
}

// TestAScriptNamingAWriteToolIsRefusedBeforeItRuns: bash, edit, write, done and run_script are not functions in a
// script, so a script naming one fails to resolve, and nothing in it runs, not even the print and the read before it.
func TestAScriptNamingAWriteToolIsRefusedBeforeItRuns(t *testing.T) {
	s, ws, ran := scriptSet(t)
	for _, name := range []string{"bash(command=\"ls\")", "edit(path=\"a.go\", old_string=\"A\", new_string=\"C\")",
		"write(path=\"c.go\", content=\"x\")", "done(reason=\"x\")", "run_script(script=\"print(1)\")"} {
		r := runScript(t, s, ws, "print(\"before\")\nread(path=\"a.go\")\n"+name+"\n")
		if !r.IsError || r.Calls != 0 || !strings.Contains(r.Text, "undefined") ||
			!strings.HasSuffix(r.Text, "printed before it failed:\n(the script printed nothing)\n") {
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

// TestAScriptCannotReadADeniedPath: the read deny-list holds inside a script: read of .env returns its refusal and the
// file's content reaches neither the script nor the outputs.
func TestAScriptCannotReadADeniedPath(t *testing.T) {
	s, ws, _ := scriptSet(t)
	r := runScript(t, s, ws, "print(read(path=\".env\"))\nprint(grep(pattern=\"hunter2\"))\n")
	if strings.Contains(r.Text, "hunter2-secret") || strings.Contains(r.Outputs, "hunter2-secret") || !strings.Contains(r.Text, "secrets deny-list") {
		t.Errorf("result %q\noutputs %q", r.Text, r.Outputs)
	}
}

// TestAScriptStopsWhereTheLoopRefuses: with the loop's InnerCall refusing past two calls, the third fails the script; two
// are counted, and the refused one is in the outputs as not run.
func TestAScriptStopsWhereTheLoopRefuses(t *testing.T) {
	s, ws, _ := scriptSet(t)
	tool, _ := s.Get(ScriptTool)
	read, _ := s.Get("read")
	n := 0
	ctx := WithInnerCall(context.Background(), func(ctx context.Context, name string, in json.RawMessage) (Result, error) {
		if n == 2 {
			return Result{}, ErrBudgetSpent
		}
		n++
		return read.Run(ctx, ws, in)
	})
	r := runScriptCtx(t, ctx, tool, ws, "for p in [\"a.go\", \"b.go\", \"a.go\"]:\n    print(len(read(path=p)))\n")
	if !r.IsError || r.Calls != 2 || !strings.Contains(r.Text, "budget is spent") || !strings.Contains(r.Text, "printed before it failed:\n44\n44") ||
		!strings.Contains(r.Outputs, "not run: the tool-call budget is spent") {
		t.Errorf("result %q, calls %d, outputs %q", r.Text, r.Calls, r.Outputs)
	}
}

// TestAScriptErrorSaysWhere: a syntax error and a runtime error both come back as an error result naming the line.
func TestAScriptErrorSaysWhere(t *testing.T) {
	s, ws, _ := scriptSet(t)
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

// TestAScriptThatNeverEndsIsStopped: a loop with no calls ends at the step limit, as an error that says so.
func TestAScriptThatNeverEndsIsStopped(t *testing.T) {
	s, ws, _ := scriptSet(t)
	start := time.Now()
	if r := runScript(t, s, ws, "while True:\n    pass\n"); !r.IsError || !strings.Contains(r.Text, "too many steps") {
		t.Errorf("result %q", r.Text)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("took %s", d)
	}
}

// slowTool waits for its context to end.
type slowTool struct{}

func (slowTool) ReadOnly() bool    { return true }
func (slowTool) Spec() server.Tool { return server.Tool{Name: "grep"} }
func (slowTool) Run(ctx context.Context, _ *Workspace, _ json.RawMessage) (Result, error) {
	<-ctx.Done()
	return Result{}, ctx.Err()
}

// TestAScriptPastItsWallIsStopped: a call still running at the script's wall time ends it, with an error saying so,
// and the failed call is in the outputs.
func TestAScriptPastItsWallIsStopped(t *testing.T) {
	_, ws, _ := scriptSet(t)
	st := newScriptTool([]Tool{slowTool{}})
	st.wall = 50 * time.Millisecond
	ctx := WithInnerCall(context.Background(), func(ctx context.Context, _ string, in json.RawMessage) (Result, error) {
		return slowTool{}.Run(ctx, ws, in)
	})
	r := runScriptCtx(t, ctx, st, ws, "grep(pattern=\"x\")\n")
	if !r.IsError || !strings.Contains(r.Text, "ran past its 50ms") || !strings.Contains(r.Outputs, "### grep {\"pattern\":\"x\"}\nfailed:") || r.Calls != 1 {
		t.Errorf("result %q, outputs %q, calls %d", r.Text, r.Outputs, r.Calls)
	}
}

// TestCappedKeepsItsMax: past its cap a capped builder keeps no more and says so once.
func TestCappedKeepsItsMax(t *testing.T) {
	c := &capped{max: 10}
	c.write("12345678")
	c.write("abcdef")
	c.write("more")
	if got := c.b.String(); !strings.HasPrefix(got, "12345678ab\n[… past 10 bytes") || strings.Count(got, "past 10 bytes") != 1 {
		t.Errorf("capped %q", got)
	}
}

// TestCodeModeOffListsNoScriptTool: without CodeMode the set has no run_script.
func TestCodeModeOffListsNoScriptTool(t *testing.T) {
	if _, ok := New(Options{Write: true}).Get(ScriptTool); ok {
		t.Error("run_script listed with CodeMode off")
	}
}

// TestToGoTakesListsTuplesDictsAndWholeFloats: the keyword values a model writes become JSON values: a tuple as a list,
// a whole float as an integer, a dict with string keys as an object.
func TestToGoTakesListsTuplesDictsAndWholeFloats(t *testing.T) {
	d := starlark.NewDict(1)
	d.SetKey(starlark.String("k"), starlark.MakeInt(2))
	for _, c := range []struct {
		v    starlark.Value
		want string
	}{
		{starlark.Tuple{starlark.String("a"), starlark.MakeInt(1)}, `["a",1]`},
		{starlark.NewList([]starlark.Value{starlark.Bool(true)}), `[true]`},
		{starlark.Float(3), `3`},
		{starlark.Float(2.5), `2.5`},
		{d, `{"k":2}`},
	} {
		items := scriptArgItems
		got, err := toGo(c.v, &items)
		b, _ := json.Marshal(got)
		if err != nil || string(b) != c.want {
			t.Errorf("toGo(%v) = %s, %v; want %s", c.v, b, err, c.want)
		}
	}
}

// TestToGoRefusesWhatWouldBlowUp: a range is refused before it is expanded, a list repeated inside itself is stopped at
// the item budget, and a NaN or a string over the limit is refused.
func TestToGoRefusesWhatWouldBlowUp(t *testing.T) {
	s, ws, _ := scriptSet(t)
	for script, want := range map[string]string{
		"read(path=\"a.go\", limit=range(2147483647))\n":                           "where a string",
		"x = [1] * 64\ny = [x] * 64\nz = [y] * 64\nread(path=\"a.go\", limit=z)\n": "more than 4096 values",
		"read(path=\"a.go\", limit=float(\"nan\"))\n":                              "NaN",
		"read(path=\"x\" * 70000)\n":                                               "over 65536",
	} {
		start := time.Now()
		r := runScript(t, s, ws, script)
		if !r.IsError || !strings.Contains(r.Text, want) || r.Calls != 0 {
			t.Errorf("%q: result %q, calls %d", script, r.Text, r.Calls)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%q took %s", script, d)
		}
	}
}

// TestAScriptThatAllocatesTooMuchIsStopped: a script that builds large strings is cancelled once its allocations pass
// the cap, with an error that says so.
func TestAScriptThatAllocatesTooMuchIsStopped(t *testing.T) {
	s, ws, _ := scriptSet(t)
	tool, _ := s.Get(ScriptTool)
	st := tool.(scriptTool)
	st.allocMax = 32 << 20
	r := runScriptCtx(t, passThrough(s, ws), st, ws, "x = []\nfor i in range(1000):\n    x.append(\"y\" * (8 << 20))\nprint(len(x))\n")
	if !r.IsError || !strings.Contains(r.Text, ScriptBackstopMessage) || !strings.Contains(r.Text, "more than 32 MiB") {
		t.Errorf("result %.300q", r.Text)
	}
}

// TestAScriptWithoutTheLoopIsRefused: with no InnerCall, as on any path but the loop's, a script does not run.
func TestAScriptWithoutTheLoopIsRefused(t *testing.T) {
	s, ws, _ := scriptSet(t)
	tool, _ := s.Get(ScriptTool)
	if r := runScriptCtx(t, context.Background(), tool, ws, "print(read(path=\"a.go\"))\n"); !r.IsError || r.Calls != 0 ||
		!strings.Contains(r.Text, "only in a session's turn") {
		t.Errorf("result %q", r.Text)
	}
}

// TestACancelledTurnIsLabelledACancel: a script stopped because the turn was cancelled says so, not that it ran past its
// time.
func TestACancelledTurnIsLabelledACancel(t *testing.T) {
	_, ws, _ := scriptSet(t)
	st := newScriptTool([]Tool{slowTool{}})
	parent, cancel := context.WithCancel(context.Background())
	ctx := WithInnerCall(parent, func(ctx context.Context, _ string, in json.RawMessage) (Result, error) {
		cancel()
		return slowTool{}.Run(ctx, ws, in)
	})
	r := runScriptCtx(t, ctx, st, ws, "grep(pattern=\"x\")\n")
	if !r.IsError || !strings.Contains(r.Text, "the turn was cancelled") || strings.Contains(r.Text, "ran past") {
		t.Errorf("result %q", r.Text)
	}
}

// TestCappedNeverCutsACharacter: a cut that would fall inside a multi-byte character falls before it.
func TestCappedNeverCutsACharacter(t *testing.T) {
	c := &capped{max: 5}
	c.write("abcdé") // é is two bytes: the cap falls inside it
	got := c.b.String()
	if !utf8.ValidString(got) || !strings.HasPrefix(got, "abcd\n[… past 5 bytes") {
		t.Errorf("capped %q", got)
	}
}

// TestCappedBacksOffAtMostACharacter: on bytes that are all continuation bytes (binary, or invalid UTF-8), the cut backs
// off at most utf8.UTFMax-1 bytes, never to the start.
func TestCappedBacksOffAtMostACharacter(t *testing.T) {
	c := &capped{max: 8}
	c.write("ab" + strings.Repeat("\x80", 20))
	kept, _, _ := strings.Cut(c.b.String(), "\n[… past")
	if len(kept) < 8-(utf8.UTFMax-1) {
		t.Errorf("kept %d bytes of the 8 allowed: %q", len(kept), kept)
	}
}
