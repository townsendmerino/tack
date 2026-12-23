package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"

	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/store"
)

// exitStillFails is tack fix's exit code when the session ended as it should and the named test still fails.
const exitStillFails = 10

// fixOutputBytes caps the failing output the first message carries: about a tenth of the 16k-token window tack is
// designed for (CLAUDE.md, "Small window first"), so the room is left to reading code.
const fixOutputBytes = 6 << 10

// fixTestTimeout bounds each run of the named test that tack fix makes itself.
const fixTestTimeout = 5 * time.Minute

// fixCmd is tack fix <test>: an edit task whose goal is a failing test, given as the command line that runs it
// (DESIGN §17.1, candidate 1; docs/design/proposal-design-review-2026-11-09.md §6, feature 2).
func fixCmd(args []string, stdout, stderr io.Writer) int {
	const (
		fixUsage   = `tack fix [-task TEXT] [-workspace DIR] [-server NAME] [-json] [-config FILE] "<test command>"`
		fixMissing = `tack fix: give the test as one quoted command: tack fix "go test -run TestX ./pkg"`
	)
	fs := flag.NewFlagSet("fix", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fs.String("workspace", "", "repository to work in (default: the git root of the current directory)")
	serverName := fs.String("server", "", "server from the config to use (default: its main)")
	jsonOut := fs.Bool("json", false, "stream every event as one JSON line on stdout")
	task := fs.String("task", "", "what the change is for, beside the failing test (optional)")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack fix", usage: fixUsage, minArgs: 1, maxArgs: 1, missing: fixMissing}, stdout, stderr); !ok {
		return code
	}
	if strings.TrimSpace(fs.Arg(0)) == "" {
		fmt.Fprintln(stderr, fixMissing)
		return exitUsage
	}
	test := strings.TrimSpace(fs.Arg(0))
	cfg, path, stateDir, err := taskConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack fix:", err)
		return exitError
	}
	name := cfg.Main
	if *serverName != "" {
		name = *serverName
	}
	cwd, _ := os.Getwd()
	ws := *wsFlag
	if ws == "" {
		ws = gitRoot()
		if err := validateImplicitWorkspace(ws, filepath.Dir(path), stateDir); err != nil {
			fmt.Fprintln(stderr, "tack fix:", err)
			return exitError
		}
	}
	if h, err := halt.Check(stateDir); err != nil {
		fmt.Fprintln(stderr, "tack fix: reading the HALT file:", err)
		return exitHalted
	} else if h != nil {
		fmt.Fprintf(stderr, "tack fix: tack is halted (%s); run tack resume\n", halt.Path(stateDir))
		return exitHalted
	}
	st, err := store.Open(stateDir)
	if err != nil {
		fmt.Fprintln(stderr, "tack fix:", err)
		return exitError
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := coreOptions(cfg, name, stateDir, st, nil, stderr)
	opts.EditTask, opts.FixTest = true, test
	opts.Edit = editKitWithPostSnapshots(editKit(stateDir, filepath.Dir(path), cfg.Sandbox.Read), stateDir, *cfg.Run.Snapshots, cfg.Run.SnapshotMaxBytes)
	// ken's top hits for the failure: the injection searches with the first message, which carries the failing output.
	opts.InjectContext = true
	if cfg.Run.BestOf > 1 {
		if why := greedy(opts.Sampling); why != "" {
			fmt.Fprintf(stderr, "tack fix: best_of needs sampling: at %s every attempt would be the same\n", why)
			return exitUsage
		}
	}
	token, err := localToken()
	if err != nil {
		fmt.Fprintln(stderr, "tack fix:", err)
		return exitError
	}
	opts.ClientToken = token
	c := core.New(ctx, opts)
	defer c.Close()
	go halt.Watch(ctx, stateDir, halt.Interval, c.Halt, c.Resume)
	f := fixRun{ws: ws, cwd: cwd, test: test, task: *task, edit: opts.Edit, bestOf: cfg.Run.BestOf,
		attempt: func(prompt string, out io.Writer) int {
			return drive(ctx, c, token, ws, prompt, proto.ModeAuto, *jsonOut, out, stderr)
		}}
	return f.run(ctx, stdout, stderr)
}

// fixRun is tack fix past its setup.
type fixRun struct {
	ws, cwd, test, task string
	edit                func(string, sandbox.Target) (core.EditKit, error)
	bestOf              int                                    // [run] best_of: attempts, kept by the named test
	attempt             func(prompt string, out io.Writer) int // one session on prompt, its exit code
}

// run runs the named test in the sandbox: if it passes, or runs no test, it says so and stops. Otherwise it reads the
// workspace's test files (loop.SnapshotTests) and starts the session (or best_of's attempts, the first kept whose
// non-test change makes the named test pass) with the task, the failing output and the test. After it, it runs the test
// once more: that run is the verdict. The test passing is a pass only when the named test itself was not removed,
// renamed, skipped or changed; other test-file edits are reported. The exit code is exitOK for a pass; otherwise the
// session's own code when that was not exitOK, else exitStillFails.
func (f fixRun) run(ctx context.Context, stdout, stderr io.Writer) int {
	res, test, why := runTest(ctx, f.edit, f.ws, f.test)
	cwd := f.cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	subRel := subdirRel(f.ws, cwd)
	switch {
	case why != "":
		fmt.Fprintf(stderr, "tack fix: %s\n", why)
		return exitError
	case ranNoTests(res.Output):
		if subRel != "" {
			hint := fmt.Sprintf(" (ran from repository root %s, not current directory %s)", f.ws, cwd)
			if suggest := rewriteSubdirGoTest(f.ws, subRel, f.test, test); suggest != "" {
				fmt.Fprintf(stderr, "tack fix: %s ran no tests%s; try: tack fix %q\n", f.test, hint, suggest)
			} else {
				fmt.Fprintf(stderr, "tack fix: %s ran no tests%s: check the test's name or pattern\n", f.test, hint)
			}
			return exitUsage
		}
		fmt.Fprintf(stderr, "tack fix: %s ran no tests: check the test's name or pattern\n", f.test)
		return exitUsage
	case subRel != "" && res.Exit != 0 && missingTargetAtRoot(res.Output):
		hint := fmt.Sprintf(" (ran from repository root %s, not current directory %s)", f.ws, cwd)
		firstLine, _, _ := strings.Cut(strings.TrimSpace(res.Output), "\n")
		if suggest := rewriteSubdirGoTest(f.ws, subRel, f.test, test); suggest != "" {
			fmt.Fprintf(stderr, "tack fix: %s could not find its package or files%s: %s; try: tack fix %q\n", f.test, hint, firstLine, suggest)
		} else {
			fmt.Fprintf(stderr, "tack fix: %s could not find its package or files%s: %s\n", f.test, hint, firstLine)
		}
		return exitUsage
	case res.Exit == 0 && onlySkips(res.Output):
		fmt.Fprintf(stderr, "tack fix: %s only skips: un-skip it first, since a verdict never accepts a change to the named test\n", f.test)
		return exitUsage
	case passed(res):
		fmt.Fprintf(stderr, "tack fix: %s already passes; there is nothing to fix\n", f.test)
		return exitOK
	}
	snap, err := loop.SnapshotTests(f.ws)
	if err != nil {
		fmt.Fprintf(stderr, "tack fix: reading the test files: %v\n", err)
		return exitError
	}
	g := testGuard{snap: snap, isNamed: namedTests(test)}
	prompt := fixPrompt(f.test, f.task, res.Output)
	one := func(_ int, out io.Writer) int { return f.attempt(prompt, out) }
	var code int
	if f.bestOf > 1 {
		code = bestOfWith(ctx, f.bestOf, f.ws, testVerifier(f.edit, f.test, g), one, stdout, stderr)
	} else {
		code = one(1, stdout)
	}
	if ctx.Err() != nil {
		return code
	}
	res, _, why = runTest(ctx, f.edit, f.ws, f.test)
	if why != "" {
		fmt.Fprintf(stderr, "tack fix: after the session: %s\n", why)
		return exitError
	}
	named, others, err := g.check()
	if len(others) > 0 {
		fmt.Fprintf(stderr, "tack fix: other changes to test files: %s\n", strings.Join(others, "; "))
	}
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "tack fix: reading the test files after the session: %v\n", err)
		return exitError
	case len(named) > 0:
		fmt.Fprintf(stderr, "tack fix: the change touched the named test (%s): no verdict from it counts\n", strings.Join(named, "; "))
	case passed(res):
		fmt.Fprintf(stderr, "tack fix: %s passes now\n", f.test)
		return exitOK
	default:
		fmt.Fprintf(stderr, "tack fix: %s still fails (%s)\n", f.test, failure(res))
	}
	if code != exitOK {
		return code
	}
	return exitStillFails
}

// testGuard is the named test as it was before the session: the workspace's test files, and which test names are named.
type testGuard struct {
	snap    *loop.TestSnapshot
	isNamed func(string) bool
}

// check is what the change did to the test files: to the named test, and otherwise.
func (g testGuard) check() (named, others []string, err error) { return g.snap.Changes(g.isNamed) }

// namedTests says which test names the named test runs, as far as tack can tell from its arguments: go test's -run
// pattern (its top level, before any /), pytest's node ids naming a test function (file.py::test_x,
// file.py::TestC::test_y). Anything else (no -run, pytest -k, a file or a class node id, another runner) names every
// test, so any change to one counts against the verdict. A node id is read with pytest's default naming: a leaf not
// starting with test (a class, or a function a custom python_functions names) names every test.
func namedTests(test perms.Simple) func(string) bool {
	args := test.Args
	switch name := filepath.Base(test.Name); {
	case name == "go":
		pattern := ""
		for i, a := range args {
			switch {
			case a == "-run" || a == "--run":
				if i+1 < len(args) {
					pattern = args[i+1]
				}
			case strings.HasPrefix(a, "-run=") || strings.HasPrefix(a, "--run="):
				_, pattern, _ = strings.Cut(a, "=")
			}
		}
		top, _, _ := strings.Cut(pattern, "/")
		re, err := regexp.Compile(top)
		if pattern == "" || err != nil {
			return nil
		}
		return re.MatchString
	case name == "pytest" || name == "py.test" || slices.Contains(args, "pytest"):
		if slices.Contains(args, "-k") || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "-k=") }) {
			return nil
		}
		var names []string
		for _, a := range args {
			if strings.HasPrefix(a, "-") || a == "pytest" {
				continue
			}
			_, id, ok := strings.Cut(a, "::")
			if !ok {
				return nil // a file or directory, or a flag's value: every test in it runs
			}
			parts := strings.Split(id, "::")
			leaf, _, _ := strings.Cut(parts[len(parts)-1], "[")
			if !strings.HasPrefix(leaf, "test") {
				return nil // a class: its methods run, and tack does not read which they are
			}
			names = append(names, leaf)
		}
		if len(names) == 0 {
			return nil
		}
		return func(n string) bool { return slices.Contains(names, n) }
	}
	return nil
}

// runTest runs test in ws through a fresh edit kit's sandboxed shell, as bash would, and returns its result and the test
// as the kit's engine parses it, or why it could not run: the kit could not be made or has no engine to check the test
// with, the test is not one command (loop.RunsTest), or the run was stopped.
func runTest(ctx context.Context, edit func(string, sandbox.Target) (core.EditKit, error), ws, test string) (shell.Result, perms.Simple, string) {
	kit, err := edit(ws, sandbox.Target{Mark: sandbox.NewMark("f"), Since: time.Now()})
	if err != nil {
		return shell.Result{}, perms.Simple{}, "the test cannot run: " + err.Error()
	}
	if kit.Close != nil {
		defer kit.Close()
	}
	if kit.Engine == nil {
		return shell.Result{}, perms.Simple{}, "the test cannot run: the sandbox has no permission engine to check it with"
	}
	if !loop.RunsTest(kit.Engine, test, test) {
		return shell.Result{}, perms.Simple{}, fmt.Sprintf("%q is not one command running one program with literal arguments: give the test command itself", test)
	}
	parsed := kit.Engine.Analyze(test)[0]
	execCmd := injectGoTestVerbose(test, parsed)
	res, err := kit.Shell.Run(shell.WithApproval(ctx, perms.ByMode), execCmd, fixTestTimeout)
	switch {
	case err != nil:
		return res, parsed, "the test did not run: " + err.Error()
	case res.Stopped != "":
		return res, parsed, "the test was stopped: " + res.Stopped
	}
	return res, parsed, ""
}

// injectGoTestVerbose inserts -v right after the `test` subcommand when parsed is a `go test` invocation that carries
// neither -v/-test.v nor -json, so skip-only runs emit `--- SKIP:` lines instead of a silent `ok` pass.
func injectGoTestVerbose(test string, parsed perms.Simple) string {
	if filepath.Base(parsed.Name) != "go" && filepath.Base(parsed.Program) != "go" {
		return test
	}
	subIdx := -1
	switch {
	case len(parsed.Args) > 0 && parsed.Args[0] == "test":
		subIdx = 0
	case len(parsed.Args) >= 3 && (parsed.Args[0] == "-C" || parsed.Args[0] == "--C") && parsed.Args[2] == "test":
		subIdx = 2
	case len(parsed.Args) >= 2 && (strings.HasPrefix(parsed.Args[0], "-C=") || strings.HasPrefix(parsed.Args[0], "--C=")) && parsed.Args[1] == "test":
		subIdx = 1
	default:
		return test
	}
	for _, a := range parsed.Args[subIdx+1:] {
		if a == "-args" || a == "--args" {
			break
		}
		flagName, _, _ := strings.Cut(a, "=")
		switch flagName {
		case "-v", "--v", "-test.v", "--test.v", "-json", "--json":
			return test
		}
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(test), "")
	if err != nil || len(f.Stmts) != 1 {
		return test
	}
	call, ok := f.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || 1+subIdx >= len(call.Args) {
		return test
	}
	off := int(call.Args[1+subIdx].End().Offset())
	if off <= 0 || off > len(test) {
		return test
	}
	return test[:off] + " -v" + test[off:]
}

// subdirRel returns cwd's slash-separated path relative to ws when cwd is strictly below ws, or "" otherwise.
func subdirRel(ws, cwd string) string {
	if ws == "" || cwd == "" {
		return ""
	}
	rel, err := filepath.Rel(evalOrClean(ws), evalOrClean(cwd))
	if err != nil || rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// missingTargetAtRoot reports whether a test runner's failing output indicates its target package, module, or test
// path does not exist at the repository root (typical when invoked from a subdirectory with relative `.`).
func missingTargetAtRoot(output string) bool {
	for _, marker := range []string{
		"no Go files in ",
		"go.mod file not found",
		"does not contain main module",
		"cannot find package",
		"no required module provides package",
		"matched no packages",
		"is not in std",
		"file or directory not found:",
	} {
		if strings.Contains(output, marker) {
			return true
		}
	}
	return false
}

var (
	goTestBoolFlags = []string{
		"-v", "-json", "-short", "-race", "-msan", "-asan", "-cover", "-failfast",
		"-fullpath", "-trimpath", "-work", "-x", "-n", "-a", "-i", "-c",
	}
	goTestValuedFlags = []string{
		"-run", "-skip", "-bench", "-benchtime", "-blockprofile", "-blockprofilerate",
		"-count", "-covermode", "-coverpkg", "-coverprofile", "-cpu", "-cpuprofile",
		"-exec", "-fuzz", "-fuzztime", "-fuzzminimizetime", "-list", "-memprofile",
		"-memprofilerate", "-mutexprofile", "-mutexprofilefraction", "-o", "-outputdir",
		"-p", "-parallel", "-shuffle", "-tags", "-timeout", "-trace", "-vet",
		"-mod", "-modfile", "-overlay", "-pkgdir", "-ldflags", "-gcflags", "-asmflags",
		"-gccgoflags", "-buildmode", "-compiler", "-toolexec",
	}
)

// rewriteSubdirGoTest rewrites relative `.`, `./...`, or `./<subpath>` package arguments in a clean `go test` command
// from subdirectory subRel so the command runs against that subdirectory from the repository root ws. It returns ""
// when the command is not an unambiguous relative `go test` invocation.
func rewriteSubdirGoTest(ws, subRel, raw string, parsed perms.Simple) string {
	if subRel == "" || filepath.Base(parsed.Name) != "go" || len(parsed.Args) == 0 || parsed.Args[0] != "test" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(ws, "go.mod")); err != nil {
		if _, subErr := os.Stat(filepath.Join(ws, filepath.FromSlash(subRel), "go.mod")); subErr == nil {
			f, err := syntax.NewParser().Parse(strings.NewReader(raw), "")
			if err == nil && len(f.Stmts) == 1 {
				if call, ok := f.Stmts[0].Cmd.(*syntax.CallExpr); ok && len(call.Args) >= 2 {
					off := int(call.Args[0].End().Offset())
					if off > 0 && off <= len(raw) {
						return raw[:off] + " -C " + subRel + raw[off:]
					}
				}
			}
		}
		return ""
	}
	var pkgIdxs []int
	argsIdx := len(parsed.Args)
	for i := 1; i < len(parsed.Args); i++ {
		a := parsed.Args[i]
		if a == "-args" || a == "--args" {
			argsIdx = i
			break
		}
		if a == "-C" || a == "--C" || strings.HasPrefix(a, "-C=") || strings.HasPrefix(a, "--C=") {
			return ""
		}
		if strings.HasPrefix(a, "-") {
			norm := a
			if strings.HasPrefix(norm, "--") {
				norm = norm[1:]
			}
			if strings.Contains(norm, "=") || slices.Contains(goTestBoolFlags, norm) {
				continue
			}
			if slices.Contains(goTestValuedFlags, norm) && i+1 < len(parsed.Args) {
				i++
				continue
			}
			return ""
		}
		pkgIdxs = append(pkgIdxs, i)
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(raw), "")
	if err != nil || len(f.Stmts) != 1 {
		return ""
	}
	call, ok := f.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) != 1+len(parsed.Args) {
		return ""
	}
	if len(pkgIdxs) == 0 {
		pkg := "./" + subRel
		if argsIdx < len(parsed.Args) {
			off := int(call.Args[1+argsIdx].Pos().Offset())
			if off > 0 && off <= len(raw) {
				return raw[:off] + pkg + " " + raw[off:]
			}
			return ""
		}
		return raw + " " + pkg
	}
	type span struct {
		start, end int
		repl       string
	}
	var edits []span
	for _, idx := range pkgIdxs {
		arg := parsed.Args[idx]
		var repl string
		switch {
		case arg == ".":
			repl = "./" + subRel
		case arg == "./...":
			repl = "./" + subRel + "/..."
		case strings.HasPrefix(arg, "./"):
			repl = "./" + subRel + "/" + strings.TrimPrefix(arg, "./")
		default:
			return ""
		}
		w := call.Args[1+idx]
		s, e := int(w.Pos().Offset()), int(w.End().Offset())
		if s < 0 || e < s || e > len(raw) {
			return ""
		}
		edits = append(edits, span{start: s, end: e, repl: repl})
	}
	out := raw
	for _, ed := range slices.Backward(edits) {
		out = out[:ed.start] + ed.repl + out[ed.end:]
	}
	return out
}

// pytestCounts matches pytest's summary counts: "1 passed", "2 skipped".
var pytestCounts = regexp.MustCompile(`\b\d+ (passed|skipped)\b`)

// ranNoTests reports whether a run of the named test ran no test: go test said so for every package it ran
// (loop.RanNoTests), or pytest did.
func ranNoTests(output string) bool {
	return loop.RanNoTests(output) || strings.Contains(output, "no tests ran")
}

// passed reports whether a run of the named test passed: exit 0, some test ran, and not only skips (pytest's summary
// with skips and no passes, go test -v's SKIP lines with no PASS).
func passed(res shell.Result) bool {
	if res.Exit != 0 || ranNoTests(res.Output) {
		return false
	}
	return !onlySkips(res.Output)
}

// onlySkips reports whether a test run's output says it only skipped: pytest's summary with skips and no passes, go
// test -v's SKIP lines with no PASS, or go test -json's per-test skip events with no per-test pass event.
func onlySkips(output string) bool {
	counts := map[string]bool{}
	for _, m := range pytestCounts.FindAllStringSubmatch(output, -1) {
		counts[m[1]] = true
	}
	if counts["skipped"] && !counts["passed"] ||
		strings.Contains(output, "--- SKIP: ") && !strings.Contains(output, "--- PASS: ") {
		return true
	}
	var jsonSkip, jsonPass bool
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "skip":
			jsonSkip = true
		case "pass":
			jsonPass = true
		}
	}
	return jsonSkip && !jsonPass
}

func failure(res shell.Result) string {
	switch {
	case res.Exit != 0:
		return fmt.Sprintf("exit %d", res.Exit)
	case ranNoTests(res.Output):
		return "it ran no tests"
	}
	return "it only skipped"
}

// testVerifier is best_of's verifier for tack fix: only changes to files that are neither tests nor pytest's conftest.py
// and settings files (loop.IsTestInput) count, so an attempt that changed only those is not kept, and the named test must
// pass unchanged (testGuard).
func testVerifier(edit func(string, sandbox.Target) (core.EditKit, error), test string, g testGuard) verifier {
	return verifier{counted: func(cs []change) []change {
		return slices.DeleteFunc(slices.Clone(cs), func(c change) bool {
			return loop.IsTestInput(c.path)
		})
	}, none: "no file but tests changed",
		check: func(ctx context.Context, ws string, _ []change) (bool, string) {
			res, _, why := runTest(ctx, edit, ws, test)
			if why != "" {
				return false, why
			}
			named, _, err := g.check()
			switch {
			case err != nil:
				return false, "reading the test files: " + err.Error()
			case len(named) > 0:
				return false, "the attempt touched the named test (" + strings.Join(named, "; ") + ")"
			}
			if passed(res) {
				return true, test
			}
			return false, test + ": " + failure(res)
		}}
}

// fixPrompt is a fix task's first message: the task when one was given, the test and its failing output, cut to
// fixOutputBytes (trimOutput).
func fixPrompt(test, task, output string) string {
	var b strings.Builder
	if task = strings.TrimSpace(task); task != "" {
		b.WriteString(task + "\n\n")
	}
	fmt.Fprintf(&b, "This test fails: %s (run from the repository root). Find the cause in the code it exercises and fix it, "+
		"then run the test and call done.\n\nIts output now:\n```\n%s\n```\n", test, trimOutput(strings.TrimRight(output, "\n"), fixOutputBytes))
	return b.String()
}

// trimMark is the most a trimOutput marker line takes.
const trimMark = 40

// trimOutput is out cut to at most max bytes on line boundaries, or rune boundaries where a cut part has no line break:
// its first quarter and its last three quarters, where an assertion and its trace usually are, with a line saying how
// much was cut between them.
func trimOutput(out string, max int) string {
	if len(out) <= max {
		return out
	}
	room := max - trimMark
	h, t := room/4, len(out)-room*3/4
	for h > 0 && !utf8.RuneStart(out[h]) {
		h--
	}
	for t < len(out) && !utf8.RuneStart(out[t]) {
		t++
	}
	head, tail := out[:h], out[t:]
	if i := strings.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	}
	if i := strings.IndexByte(tail, '\n'); i >= 0 {
		tail = tail[i+1:]
	}
	return fmt.Sprintf("%s[… %d bytes cut …]\n%s", head, len(out)-len(head)-len(tail), tail)
}
