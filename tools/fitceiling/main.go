// Command fitceiling is the fits-the-window ceiling (docs/design/proposal-design-review-2026-11-09.md §3, item 1), with
// no model: for each task it counts the least a run must hold to fix it, the gold symbols at base (FixGold's widened
// spans), the named tests' source at the fix commit, and their failing output at base, beside tack's fixed prompt, and
// reports whether that minimum fits in half the design window. A task whose minimum does not fit cannot pass under any
// loop.
//
//	go run ./tools/fitceiling -mirrors DIR [-tasks eval/e1/calibration.jsonl] [-window 16384] [-dump DIR]
//
// Tokens are bytes/3.6, except the fixed prompt's, which is the count goinfer's count_tokens recorded with the Qwen2.5
// tokenizer for TestFixedPromptBudget. -dump writes each task's texts, so a real tokenizer can count them elsewhere.
// It ends with VERDICT: PASS when every task was measured, and FAIL when one could not be: an error, or a task refused
// because its base run gave no failing output to count (its named tests pass at base, or the run was stopped), each
// refused task named in the verdict. The ceiling's own reading is the report's, not the verdict's.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/server/cassette"
	"github.com/townsendmerino/tack/tools/gate"
)

const (
	// bytesPerToken is the estimate's rate for the texts no tokenizer here counts.
	bytesPerToken = 3.6
	// outputCap is the most failing output tack fix's first message carries (cmd/tack/fix.go:fixOutputBytes), and so the
	// most of it the minimum needs.
	outputCap = 6 << 10
	// testTimeout bounds each run of a task's named tests.
	testTimeout = 5 * time.Minute
	// maxOutput is the most of a test run's output kept.
	maxOutput = 1 << 20
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, w, logw io.Writer) int {
	fs := flag.NewFlagSet("fitceiling", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mirrors := fs.String("mirrors", "", "the E1 mirrors directory (<repo>.git)")
	tasksPath := fs.String("tasks", "eval/e1/calibration.jsonl", "the task set")
	window := fs.Int("window", 16384, "the design window, tokens; the ceiling is half of it")
	fixed := fs.String("fixed", "internal/loop/testdata/fixed-prompt.json", "the cassette holding the fixed prompt's recorded count")
	dump := fs.String("dump", "", "write each task's texts under this directory")
	if err := fs.Parse(args); err != nil || *mirrors == "" || fs.NArg() != 0 {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "fitceiling: usage: -mirrors DIR [-tasks FILE] [-window N] [-fixed CASSETTE] [-dump DIR]"))
		return 2
	}
	fixedTokens, err := recordedCount(*fixed)
	if err != nil {
		fmt.Fprintln(w, gate.Verdict(gate.Fail, "fitceiling: "+err.Error()))
		return 1
	}
	ts, err := pilot.LoadTasks(*tasksPath, 1, 1<<30)
	if err != nil {
		fmt.Fprintln(w, gate.Verdict(gate.Fail, "fitceiling: "+err.Error()))
		return 1
	}
	var rows []row
	var refusals []string
	for _, t := range ts {
		fmt.Fprintf(logw, "task %d (%s %s)\n", t.N, t.Repo, t.Base[:8])
		r, err := measure(context.Background(), *mirrors, t)
		if why, ok := errors.AsType[refused](err); ok {
			refusals = append(refusals, fmt.Sprintf("task %d: %s", t.N, why))
			continue
		}
		if err != nil {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, fmt.Sprintf("fitceiling: task %d: %v", t.N, err)))
			return 1
		}
		if *dump != "" {
			if err := r.dump(filepath.Join(*dump, fmt.Sprintf("task%02d", t.N))); err != nil {
				fmt.Fprintln(w, gate.Verdict(gate.Fail, "fitceiling: "+err.Error()))
				return 1
			}
		}
		rows = append(rows, r)
	}
	report(w, rows, fixedTokens, *window)
	if len(refusals) > 0 {
		fmt.Fprintln(w, gate.Verdict(gate.Fail, fmt.Sprintf("fitceiling: %d tasks measured, %d refused: %s", len(rows), len(refusals),
			strings.Join(refusals, "; "))))
		return 1
	}
	fmt.Fprintln(w, gate.Verdict(gate.OK, fmt.Sprintf("fitceiling: %d tasks measured", len(rows))))
	return 0
}

// row is one task's texts: what its minimum holds.
type row struct {
	task      int
	repo      string
	goldLines int
	gold      string // the gold symbols at base
	tests     string // the named tests' source at the fix commit
	output    string // their output at base, the commit's test files in place
	exit      int    // that run's exit status
	statement string
}

func measure(ctx context.Context, mirrors string, t pilot.Task) (row, error) {
	r := row{task: t.N, repo: t.Repo, statement: t.Statement}
	_, gold, err := pilot.FixGold(ctx, mirrors, t.Repo, t.Base, t.Commit, t.TestFiles)
	if err != nil {
		return r, err
	}
	base, err := pilot.BaseTree(mirrors, t.Repo, t.Base)
	if err != nil {
		return r, err
	}
	if r.gold, r.goldLines, err = spanText(base, gold); err != nil {
		return r, err
	}
	gitDir := filepath.Join(mirrors, t.Repo+".git")
	commitFiles := map[string]string{}
	for _, f := range t.TestFiles {
		b, err := exec.Command("git", "--git-dir", gitDir, "show", t.Commit+":"+f).Output()
		if err != nil {
			return r, fmt.Errorf("git show %s:%s: %w", t.Commit[:8], f, err)
		}
		commitFiles[f] = string(b)
	}
	r.tests, err = testFuncs(commitFiles, t.Tests)
	if err != nil {
		return r, err
	}
	var stopped bool
	r.output, r.exit, stopped, err = failingOutput(ctx, gitDir, t.Base, commitFiles, t.Tests, t.Packages)
	if err != nil {
		return r, err
	}
	if why := refusal(r.exit, r.output, stopped); why != "" {
		return r, refused(why)
	}
	return r, nil
}

// refused is a task the ceiling cannot read: its base run gave no failing output to count.
type refused string

func (r refused) Error() string { return string(r) }

// refusal says why a base run of the named tests gives no failing output to count, or is "": they pass at base (exit
// 0, so the task is mis-specified), the run was stopped (timeout or kill, so its output is partial), or go test's own
// timeout panicked.
func refusal(exit int, output string, stopped bool) string {
	switch {
	case stopped || exit < 0:
		return "the base run was stopped, so its output is partial"
	case strings.Contains(output, "panic: test timed out"):
		return "the base run timed out, so its output is partial"
	case exit == 0:
		return "the named tests pass at base, so the task is mis-specified"
	}
	return ""
}

// spanText is the text of spans in tree, each headed by its place, and how many lines it holds. A span naming a file
// tree does not hold, or lines past its end, is an error: dropping it would make the minimum smaller than it is.
func spanText(tree map[string]string, spans []pilot.LineSpan) (string, int, error) {
	var b strings.Builder
	n := 0
	for _, s := range spans {
		content, ok := tree[s.File]
		lines := strings.SplitAfter(content, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if !ok || s.Start < 1 || s.End > len(lines) || s.Start > s.End {
			return "", 0, fmt.Errorf("gold span %s:%d-%d is not in the base tree", s.File, s.Start, s.End)
		}
		fmt.Fprintf(&b, "%s:%d-%d\n", s.File, s.Start, s.End)
		b.WriteString(strings.Join(lines[s.Start-1:s.End], ""))
		n += s.End - s.Start + 1
	}
	return b.String(), n, nil
}

// testFuncs is the source of the Go test functions named, from files (path to content), in file order; a named test no
// file declares is an error.
func testFuncs(files map[string]string, names []string) (string, error) {
	var b strings.Builder
	found := map[string]bool{}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		src := files[p]
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, src, parser.ParseComments)
		if err != nil {
			return "", fmt.Errorf("parsing %s: %w", p, err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !slices.Contains(names, fn.Name.Name) {
				continue
			}
			from, to := fset.Position(fn.Pos()).Offset, fset.Position(fn.End()).Offset
			if fn.Doc != nil {
				from = fset.Position(fn.Doc.Pos()).Offset
			}
			b.WriteString(src[from:to] + "\n\n")
			found[fn.Name.Name] = true
		}
	}
	for _, n := range names {
		if !found[n] {
			return "", fmt.Errorf("no test file declares %s", n)
		}
	}
	return b.String(), nil
}

// failingOutput runs the named tests at base with the fix commit's test files in place, in the miner's environment
// (internal/eval/mine/verify.go:checkCmd: GOWORK=off GOFLAGS=-mod=mod CGO_ENABLED=0) as go test -count=1 -timeout
// 120s -buildvcs=false -run '^(names)x27 packages, without -json, so the output is what a person, or tack fix, sees.
// stopped says testTimeout ended the run, so its output is partial.
func failingOutput(ctx context.Context, gitDir, base string, testFiles map[string]string, tests, pkgs []string) (output string, exit int, stopped bool, err error) {
	tmp, err := os.MkdirTemp("", "tack-fitceiling-*")
	if err != nil {
		return "", 0, false, err
	}
	defer os.RemoveAll(tmp)
	var tarball bytes.Buffer
	arc := exec.Command("git", "--git-dir", gitDir, "archive", "--format=tar", base)
	arc.Stdout = &tarball
	if err := arc.Run(); err != nil {
		return "", 0, false, fmt.Errorf("git archive %s: %w", base[:8], err)
	}
	x := exec.Command("tar", "-x", "-C", tmp)
	x.Stdin = &tarball
	if b, err := x.CombinedOutput(); err != nil {
		return "", 0, false, fmt.Errorf("tar: %v: %s", err, b)
	}
	for p, content := range testFiles {
		abs := filepath.Join(tmp, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return "", 0, false, err
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			return "", 0, false, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	args := append([]string{"test", "-count=1", "-timeout", "120s", "-buildvcs=false", "-run", "^(" + strings.Join(tests, "|") + ")$"}, pkgs...)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "CGO_ENABLED=0")
	out, runErr := cmd.CombinedOutput()
	if len(out) > maxOutput {
		out = out[:maxOutput]
	}
	if ee, ok := runErr.(*exec.ExitError); ok {
		exit = ee.ExitCode()
	} else if runErr != nil {
		return "", 0, false, fmt.Errorf("go test: %w", runErr)
	}
	return dropDownloads(strings.ReplaceAll(string(out), tmp, "<base>")), exit, ctx.Err() != nil, nil
}

// dropDownloads is go test's output without the module cache's "go: downloading" lines, which a run with a warm cache
// does not print.
func dropDownloads(out string) string {
	var b strings.Builder
	for line := range strings.SplitAfterSeq(out, "\n") {
		if !strings.HasPrefix(line, "go: downloading ") {
			b.WriteString(line)
		}
	}
	return b.String()
}

// inputTokens matches count_tokens' answer in a recorded response.
var inputTokens = regexp.MustCompile(`"input_tokens"\s*:\s*(\d+)`)

// recordedCount is the token count a count_tokens cassette recorded: TestFixedPromptBudget's, the fixed prompt (the
// edit system prompt and the widest tool set) counted with the model's own tokenizer. The cassette must hold exactly
// one interaction, a count_tokens request answered with a count, so the count read is that one.
func recordedCount(path string) (int, error) {
	c, err := cassette.Load(path)
	if err != nil {
		return 0, err
	}
	if len(c.Interactions) != 1 || c.Interactions[0].Request.Path != "/v1/messages/count_tokens" {
		return 0, fmt.Errorf("%s: want one count_tokens interaction, have %d interactions", path, len(c.Interactions))
	}
	m := inputTokens.FindStringSubmatch(c.Interactions[0].Response.Body)
	if m == nil {
		return 0, fmt.Errorf("%s records no count", path)
	}
	return strconv.Atoi(m[1])
}

// tokens is the estimate for n bytes.
func tokens(n int) int { return int(math.Ceil(float64(n) / bytesPerToken)) }

// cells is a row's counts against the fixed prompt: the minimum is gold, tests, failing output (cut to outputCap) and
// the fixed prompt; withStatement adds the task statement.
type cells struct {
	gold, tests, outRaw, out, statement, fixed, minimum, withStatement int
}

func (r row) cells(fixed int) cells {
	c := cells{gold: tokens(len(r.gold)), tests: tokens(len(r.tests)), outRaw: tokens(len(r.output)),
		out: tokens(min(len(r.output), outputCap)), statement: tokens(len(r.statement)), fixed: fixed}
	c.minimum = c.gold + c.tests + c.out + c.fixed
	c.withStatement = c.minimum + c.statement
	return c
}

func report(w io.Writer, rows []row, fixed, window int) {
	ceiling := window / 2
	fmt.Fprintf(w, "fits-the-window ceiling: half of a %d-token window is %d tokens. Tokens are bytes/%.1f, an estimate, except "+
		"the fixed prompt's %d, recorded with the Qwen2.5 tokenizer (internal/loop/testdata/fixed-prompt.json).\n\n", window, ceiling, bytesPerToken, fixed)
	fmt.Fprintln(w, "| task | repo | gold lines | gold | tests | output (raw) | output (cut) | fixed | minimum | fits | + statement | fits |")
	fmt.Fprintln(w, "|---:|---|---:|---:|---:|---:|---:|---:|---:|:---:|---:|:---:|")
	fits, fitsWith := 0, 0
	for _, r := range rows {
		c := r.cells(fixed)
		yes := c.minimum <= ceiling
		yesWith := c.withStatement <= ceiling
		if yes {
			fits++
		}
		if yesWith {
			fitsWith++
		}
		fmt.Fprintf(w, "| %d | %s | %d | %d | %d | %d (exit %d) | %d | %d | %d | %s | %d | %s |\n", r.task, r.repo, r.goldLines,
			c.gold, c.tests, c.outRaw, r.exit, c.out, c.fixed, c.minimum, mark(yes), c.withStatement, mark(yesWith))
	}
	fmt.Fprintf(w, "\n%d of %d tasks fit the ceiling; %d of %d with the statement.\n", fits, len(rows), fitsWith, len(rows))
}

func mark(ok bool) string {
	if ok {
		return "yes"
	}
	return "**no**"
}

// dump writes the row's texts into dir, one file each.
func (r row) dump(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, text := range map[string]string{"gold.txt": r.gold, "tests.txt": r.tests, "output.txt": r.output,
		"output-cut.txt": r.output[:min(len(r.output), outputCap)], "statement.txt": r.statement} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}
