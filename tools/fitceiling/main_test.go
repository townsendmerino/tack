package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/eval/mine"
	"github.com/townsendmerino/tack/internal/eval/pilot"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestMeasure: through measure, on a mirror of a module whose fix commit corrects Add and adds TestAdd: the gold is
// Add's whole declaration at base, the tests are TestAdd's source at the commit, and the output is TestAdd failing at
// base, with the commit's test file in place.
func TestMeasure(t *testing.T) {
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, repo, "go.mod", "module m\n\ngo 1.22\n")
	write(t, repo, "a.go", "package m\n\n// Add adds.\nfunc Add(a, b int) int {\n\tx := a\n\treturn x - b\n}\n\nfunc Other() {}\n")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-qm", "base")
	base := git(t, repo, "rev-parse", "HEAD")
	write(t, repo, "a.go", "package m\n\n// Add adds.\nfunc Add(a, b int) int {\n\tx := a\n\treturn x + b\n}\n\nfunc Other() {}\n")
	write(t, repo, "a_test.go", "package m\n\nimport \"testing\"\n\n// TestAdd checks Add.\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatalf(\"Add(1, 2) = %d\", Add(1, 2))\n\t}\n}\n\nfunc TestUnnamed(t *testing.T) {}\n")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-qm", "fix")
	commit := git(t, repo, "rev-parse", "HEAD")
	mirrors := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", "--bare", repo, filepath.Join(mirrors, "m.git")).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	task := pilot.Task{N: 7, Candidate: mine.Candidate{Repo: "m", Base: base, Commit: commit, Tests: []string{"TestAdd"},
		Packages: []string{"./"}, TestFiles: []string{"a_test.go"}, Statement: "Make Add add."}}
	r, err := measure(context.Background(), mirrors, task)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.gold, "a.go:4-7\nfunc Add(a, b int) int {") || strings.Contains(r.gold, "Other") || r.goldLines != 4 {
		t.Errorf("gold (%d lines) %q", r.goldLines, r.gold)
	}
	if !strings.HasPrefix(r.tests, "// TestAdd checks Add.\nfunc TestAdd(") || strings.Contains(r.tests, "TestUnnamed") {
		t.Errorf("tests %q", r.tests)
	}
	if r.exit != 1 || !strings.Contains(r.output, "--- FAIL: TestAdd") || !strings.Contains(r.output, "Add(1, 2) = -1") {
		t.Errorf("output (exit %d) %q", r.exit, r.output)
	}
}

// TestTestFuncs: only the named top-level functions, doc comments included; a named test no file declares is an error.
func TestTestFuncs(t *testing.T) {
	files := map[string]string{"b_test.go": "package p\n\nfunc TestB(t *testing.T) {}\n",
		"a_test.go": "package p\n\n// TestA doc.\nfunc TestA(t *testing.T) { t.Log(1) }\n\nfunc (s S) TestA() {}\n\nfunc TestC(t *testing.T) {}\n"}
	got, err := testFuncs(files, []string{"TestA", "TestB"})
	if err != nil || got != "// TestA doc.\nfunc TestA(t *testing.T) { t.Log(1) }\n\nfunc TestB(t *testing.T) {}\n\n" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := testFuncs(files, []string{"TestMissing"}); err == nil {
		t.Error("a missing test was not an error")
	}
}

// TestCells: the minimum is gold, tests, the output cut to tack fix's cap and the fixed prompt; the statement is apart.
func TestCells(t *testing.T) {
	r := row{gold: strings.Repeat("g", 36), tests: strings.Repeat("t", 37), output: strings.Repeat("o", outputCap*2), statement: strings.Repeat("s", 18)}
	c := r.cells(1000)
	if c.gold != 10 || c.tests != 11 || c.outRaw != tokens(outputCap*2) || c.out != tokens(outputCap) || c.statement != 5 {
		t.Errorf("%+v", c)
	}
	if c.minimum != 10+11+tokens(outputCap)+1000 || c.withStatement != c.minimum+5 {
		t.Errorf("minimum %d, with statement %d", c.minimum, c.withStatement)
	}
}

// TestReport: a row at the ceiling fits and one past it does not, by half the window (25,891 bytes is 7,192 tokens, and
// 1,000 fixed makes 8,192; one byte more is 8,193).
func TestReport(t *testing.T) {
	var b bytes.Buffer
	report(&b, []row{{task: 1, repo: "a", gold: strings.Repeat("x", 25891)}, {task: 2, repo: "b", gold: strings.Repeat("x", 25892)}}, 1000, 16384)
	out := b.String()
	if !strings.Contains(out, "| 1 | a |") || !strings.Contains(out, "| 8192 | yes |") || !strings.Contains(out, "| 8193 | **no** |") ||
		!strings.Contains(out, "1 of 2 tasks fit the ceiling") {
		t.Errorf("%s", out)
	}
}

// TestRecordedCount: the fixed prompt's count is TestFixedPromptBudget's recorded answer.
func TestRecordedCount(t *testing.T) {
	n, err := recordedCount(filepath.Join("..", "..", "internal", "loop", "testdata", "fixed-prompt.json"))
	if err != nil || n < 500 || n > 16384/5 {
		t.Errorf("%d, %v", n, err)
	}
	if _, err := recordedCount(filepath.Join("..", "..", "internal", "loop", "testdata", "missing.json")); err == nil {
		t.Error("a missing cassette counted")
	}
}

// TestUsage: -mirrors is required.
func TestUsage(t *testing.T) {
	var b bytes.Buffer
	if code := run(nil, &b, &b); code != 2 || !strings.Contains(b.String(), "VERDICT: INCONCLUSIVE") {
		t.Errorf("exit %d: %s", code, b.String())
	}
}

// TestDropDownloads: the module cache's download lines go; everything else stays, in order.
func TestDropDownloads(t *testing.T) {
	in := "go: downloading x v1\n--- FAIL: TestA (0.00s)\ngo: downloading y v2\n    a_test.go:3: go: downloading is text here\nFAIL\n"
	if got, want := dropDownloads(in), "--- FAIL: TestA (0.00s)\n    a_test.go:3: go: downloading is text here\nFAIL\n"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
