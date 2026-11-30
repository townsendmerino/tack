package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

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
	fs := flag.NewFlagSet("fix", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fs.String("workspace", "", "repository to work in (default: the git root of the current directory)")
	serverName := fs.String("server", "", "server from the config to use (default: its main)")
	jsonOut := fs.Bool("json", false, "stream every event as one JSON line on stdout")
	task := fs.String("task", "", "what the change is for, beside the failing test (optional)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		fmt.Fprintln(stderr, `tack fix: give the test as one quoted command: tack fix "go test -run TestX ./pkg"`)
		return exitUsage
	}
	test := strings.TrimSpace(fs.Arg(0))
	cfg, path, stateDir, err := loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack fix:", err)
		return exitError
	}
	name := cfg.Main
	if *serverName != "" {
		name = *serverName
	}
	ws := *wsFlag
	if ws == "" {
		ws = gitRoot()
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
	opts.Edit = editKit(stateDir, filepath.Dir(path), cfg.Sandbox.Read)
	// ken's top hits for the failure: the injection searches with the first message, which carries the failing output.
	opts.InjectContext, opts.OpenInject = true, injectOpener(stderr)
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
	f := fixRun{ws: ws, test: test, task: *task, edit: opts.Edit, bestOf: cfg.Run.BestOf,
		attempt: func(prompt string, out io.Writer) int {
			return drive(ctx, c, token, ws, prompt, proto.ModeAuto, *jsonOut, out, stderr)
		}}
	return f.run(ctx, stdout, stderr)
}

// fixRun is tack fix past its setup.
type fixRun struct {
	ws, test, task string
	edit           func(string, sandbox.Target) (core.EditKit, error)
	bestOf         int                                    // [run] best_of: attempts, kept by the named test
	attempt        func(prompt string, out io.Writer) int // one session on prompt, its exit code
}

// run runs the named test in the sandbox; if it passes, it says so and stops. Otherwise it starts the session (or
// best_of's attempts, the first whose named test passes kept) with the task, the failing output and the test, and
// after it runs the test once more: that run is the verdict, and the exit code is exitOK when it passes. When it fails,
// the session's own code stands when that was not exitOK, else exitStillFails.
func (f fixRun) run(ctx context.Context, stdout, stderr io.Writer) int {
	res, why := runTest(ctx, f.edit, f.ws, f.test)
	switch {
	case why != "":
		fmt.Fprintf(stderr, "tack fix: %s\n", why)
		return exitError
	case passed(res):
		fmt.Fprintf(stderr, "tack fix: %s already passes; there is nothing to fix\n", f.test)
		return exitOK
	}
	prompt := fixPrompt(f.test, f.task, res.Output)
	one := func(_ int, out io.Writer) int { return f.attempt(prompt, out) }
	code := 0
	if f.bestOf > 1 {
		code = bestOfWith(ctx, f.bestOf, f.ws, testVerifier(f.edit, f.test), one, stdout, stderr)
	} else {
		code = one(1, stdout)
	}
	if ctx.Err() != nil {
		return code
	}
	res, why = runTest(ctx, f.edit, f.ws, f.test)
	switch {
	case why != "":
		fmt.Fprintf(stderr, "tack fix: after the session: %s\n", why)
		return exitError
	case passed(res):
		fmt.Fprintf(stderr, "tack fix: %s passes now\n", f.test)
		return exitOK
	}
	fmt.Fprintf(stderr, "tack fix: %s still fails (%s)\n", f.test, failure(res))
	if code != exitOK {
		return code
	}
	return exitStillFails
}

// runTest runs test in ws through a fresh edit kit's sandboxed shell, as bash would, and returns its result, or why it
// could not run: the kit could not be made, the test is not one command (loop.RunsTest), or the run was stopped.
func runTest(ctx context.Context, edit func(string, sandbox.Target) (core.EditKit, error), ws, test string) (shell.Result, string) {
	kit, err := edit(ws, sandbox.Target{Mark: sandbox.NewMark("f"), Since: time.Now()})
	if err != nil {
		return shell.Result{}, "the test cannot run: " + err.Error()
	}
	if kit.Close != nil {
		defer kit.Close()
	}
	if kit.Engine != nil && !loop.RunsTest(kit.Engine, test, test) {
		return shell.Result{}, fmt.Sprintf("%q is not one command running one program with literal arguments: give the test command itself", test)
	}
	res, err := kit.Shell.Run(shell.WithApproval(ctx, perms.ByMode), test, fixTestTimeout)
	switch {
	case err != nil:
		return res, "the test did not run: " + err.Error()
	case res.Stopped != "":
		return res, "the test was stopped: " + res.Stopped
	}
	return res, ""
}

// passed reports whether a run of the named test passed: exit 0, and go test did not say it ran no test (a -run that
// matches nothing, a deleted test file).
func passed(res shell.Result) bool {
	return res.Exit == 0 && !strings.Contains(res.Output, "[no tests to run]") && !strings.Contains(res.Output, "[no test files]")
}

func failure(res shell.Result) string {
	if res.Exit == 0 {
		return "it ran no tests"
	}
	return fmt.Sprintf("exit %d", res.Exit)
}

// testVerifier is best_of's verifier for tack fix: any changed file counts, and the named test must pass.
func testVerifier(edit func(string, sandbox.Target) (core.EditKit, error), test string) verifier {
	return verifier{counted: func(cs []change) []change { return cs }, none: "no file changed",
		check: func(ctx context.Context, ws string, _ []change) (bool, string) {
			res, why := runTest(ctx, edit, ws, test)
			switch {
			case why != "":
				return false, why
			case passed(res):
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

// trimOutput is out cut to about max bytes on line boundaries: its first quarter and its last three quarters, where an
// assertion and its trace usually are, with a line saying how much was cut between them.
func trimOutput(out string, max int) string {
	if len(out) <= max {
		return out
	}
	head, tail := out[:max/4], out[len(out)-max*3/4:]
	if i := strings.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	}
	if i := strings.IndexByte(tail, '\n'); i >= 0 {
		tail = tail[i+1:]
	}
	return fmt.Sprintf("%s[… %d bytes cut …]\n%s", head, len(out)-len(head)-len(tail), tail)
}
