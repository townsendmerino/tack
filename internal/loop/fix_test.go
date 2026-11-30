package loop

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/tools"
)

// TestRunsTest: a call runs the named test when it runs the same program with the test's arguments in order, alone or
// after a cd, once; anything that could hide its exit status (a pipe, a command after it) or another program does not.
func TestRunsTest(t *testing.T) {
	bin := fakeTools(t, "pytest")
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	const test = "go test -run TestX ./p"
	for cmd, want := range map[string]bool{
		"go test -run TestX ./p":                           true,
		"go test -v -count=1 -run TestX ./p":               true,
		"cd sub && go test -run TestX ./p":                 true,
		"go test -run TestY ./p":                           false,
		"go test -run TestX ./q":                           false,
		"go test ./p":                                      false,
		"go test -run TestX ./p | tail -5":                 false,
		"go test -run TestX ./p; echo ok":                  false,
		"go test -run TestX ./p || true":                   false,
		"go test -run TestX ./p && go vet ./...":           false,
		"go test -run TestX ./p && go test -run TestX ./p": false,
		"echo go test -run TestX ./p":                      false,
	} {
		if got := RunsTest(eng, test, cmd); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
	if !RunsTest(eng, "pytest tests/test_a.py::test_x", "pytest -x tests/test_a.py::test_x") {
		t.Error("pytest with a flag added")
	}
	if RunsTest(eng, "cd p && go test", "go test") || RunsTest(nil, test, test) {
		t.Error("a test of more than one program, or no engine, ran")
	}
}

// TestFixDoneCheck: in a fix task the named test is done's check: done after a change is refused, naming the test, until
// it has run since, whatever else verified; done then says whether that run passed. The refusals are capped as the
// done-verification rule's are.
func TestFixDoneCheck(t *testing.T) {
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: os.Getenv("PATH")}
	bash := func(v *verifyState, call int, cmd string, exit int) {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		r := tools.Result{Text: "out\n"}
		if exit != 0 {
			r = tools.Result{Text: "--- FAIL: TestX\n[exit status 1]", IsError: true}
		}
		v.observe(call, "bash", in, r, eng)
	}
	v := verifyState{fix: "go test -run TestX ./p"}
	bash(&v, 1, "go test -run TestX ./p", 1)
	v.observe(2, "edit", nil, tools.Result{}, eng)
	bash(&v, 3, "go build ./...", 0)
	if !v.refuses(false) {
		t.Fatal("done after a change and a build, not the test, was not refused")
	}
	want := FixRefusal + " your change at call 2. Its last run, at call 1, exited 1:\n--- FAIL: TestX\n[exit status 1]\nRun go test -run TestX ./p, as its own command, then call done."
	if got := v.refusal(); got != want {
		t.Errorf("refusal:\n got %q\nwant %q", got, want)
	}
	if got := v.fixFinish(); got != DoneFixNotRun {
		t.Errorf("finish before the test ran: %q", got)
	}
	bash(&v, 4, "go test -v -run TestX ./p", 1)
	if v.refuses(false) || v.fixFinish() != DoneFixFailed {
		t.Errorf("after a failing run: refuses %v, finish %q", v.refuses(false), v.fixFinish())
	}
	bash(&v, 5, "go test -run TestX ./p", 0)
	if v.fixFinish() != DoneFixPassed {
		t.Errorf("after a passing run: %q", v.fixFinish())
	}
	v.observe(6, "edit", nil, tools.Result{}, eng)
	for range VerifyRefusals {
		if !v.refuses(false) {
			t.Fatal("refused fewer than VerifyRefusals times")
		}
		v.refusals++
	}
	if v.refuses(false) || v.fixFinish() != DoneFixNotRun {
		t.Errorf("after the cap: refuses %v, finish %q", v.refuses(false), v.fixFinish())
	}
	// Outside a fix task, nothing changes: verify_done decides.
	g := verifyState{change: 2}
	if g.refuses(false) || !g.refuses(true) {
		t.Error("outside a fix task, refuses follows verify_done")
	}
}
