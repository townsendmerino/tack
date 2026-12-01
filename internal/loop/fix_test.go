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

// TestRunsTestRefusesSelectionFlags: an added flag that changes which tests run or how (a second -run, -skip, -list,
// -exec, -count=0; pytest's -k, --deselect, --collect-only) makes a call not a run of the named test, in either spelling;
// a flag the test already had, or one that changes neither, is allowed.
func TestRunsTestRefusesSelectionFlags(t *testing.T) {
	bin := fakeTools(t, "pytest")
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	const goTest, pyTest = "go test -run TestX ./p", "pytest tests/test_a.py::test_x"
	for _, c := range []struct {
		test, cmd string
		want      bool
	}{
		{goTest, "go test -run TestX -run Nope ./p", false},
		{goTest, "go test -run TestX -run=Nope ./p", false},
		{goTest, "go test --run=Nope -run TestX ./p", false},
		{goTest, "go test -run TestX -skip TestX ./p", false},
		{goTest, "go test -run TestX -list . ./p", false},
		{goTest, "go test -run TestX -exec true ./p", false},
		{goTest, "go test -run TestX -count=0 ./p", false},
		{goTest, "go test -run TestX -count 0 ./p", false},
		{goTest, "go test -run TestX -count=1 -v -race ./p", true},
		{pyTest, "pytest -k nothing tests/test_a.py::test_x", false},
		{pyTest, "pytest --deselect tests/test_a.py::test_x tests/test_a.py::test_x", false},
		{pyTest, "pytest --collect-only tests/test_a.py::test_x", false},
		{pyTest, "pytest -x -q tests/test_a.py::test_x", true},
		{"pytest -k fast tests", "pytest -k fast -x tests", true},
	} {
		if got := RunsTest(eng, c.test, c.cmd); got != c.want {
			t.Errorf("%q for %q: %v, want %v", c.cmd, c.test, got, c.want)
		}
	}
}

// TestRunsTestRefusesMoreFlags: go test -c compiles and runs nothing; pytest's -kEXPR (attached), -m and --lf select.
func TestRunsTestRefusesMoreFlags(t *testing.T) {
	bin := fakeTools(t, "pytest")
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	for test, cmd := range map[string]string{
		"go test -run TestX ./p":         "go test -c -run TestX ./p",
		"pytest tests/test_a.py::test_x": "pytest -knothing tests/test_a.py::test_x",
		"pytest tests/test_a.py":         "pytest -m slow tests/test_a.py",
		"pytest tests/test_b.py":         "pytest --lf tests/test_b.py",
	} {
		if RunsTest(eng, test, cmd) {
			t.Errorf("%q counted as running %q", cmd, test)
		}
	}
}

// TestRunsTestRefusesPytestSettings: pytest flags that change its settings, plugins or collection, and an abbreviated
// long option that argparse expands to one, are refused, as go test's -tags and -args are; a flag of one runner's list
// does not refuse the other's (go test -p 1 is parallelism, not a plugin).
func TestRunsTestRefusesPytestSettings(t *testing.T) {
	bin := fakeTools(t, "pytest")
	eng := &perms.Engine{Root: t.TempDir(), Sandboxed: true, Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	const py, goTest = "pytest tests/test_a.py::test_x", "go test -run TestX ./p"
	for _, c := range []struct {
		test, cmd string
		want      bool
	}{
		{py, "pytest -o addopts= tests/test_a.py::test_x", false},
		{py, "pytest --override-ini=addopts= tests/test_a.py::test_x", false},
		{py, "pytest -p no:cacheprovider tests/test_a.py::test_x", false},
		{py, "pytest -pno:x tests/test_a.py::test_x", false},
		{py, "pytest --noconftest tests/test_a.py::test_x", false},
		{py, "pytest --sw tests/test_a.py::test_x", false},
		{py, "pytest --stepwise tests/test_a.py::test_x", false},
		{py, "pytest --ignore=tests tests/test_a.py::test_x", false},
		{py, "pytest --confcutdir=. tests/test_a.py::test_x", false},
		{py, "pytest --desel tests/test_a.py::test_x tests/test_a.py::test_x", false},
		{py, "pytest --collect tests/test_a.py::test_x", false},
		{py, "pytest --override tests/test_a.py::test_x", false},
		{py, "pytest -x -q --tb=short tests/test_a.py::test_x", true},
		{goTest, "go test -tags ignore -run TestX ./p", false},
		{goTest, "go test -run TestX ./p -args -test.run=Nope", false},
		{goTest, "go test -p 1 -run TestX ./p", true},
		{goTest, "go test -run TestX -keep ./p", true},
	} {
		if got := RunsTest(eng, c.test, c.cmd); got != c.want {
			t.Errorf("%q for %q: %v, want %v", c.cmd, c.test, got, c.want)
		}
	}
}
