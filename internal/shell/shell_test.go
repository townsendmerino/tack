package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/testgit"
)

// With TACK_SHELL_CHILD=1 this test binary is `tack shell`.
func TestMain(m *testing.M) {
	if os.Getenv("TACK_SHELL_CHILD") == "1" {
		os.Exit(Child(os.Stdin, os.Stdout, os.NewFile(3, "reply")))
	}
	testgit.Isolate()
	os.Exit(m.Run())
}

// session is a shell over a fresh workspace, with the given rules, inside or outside the sandbox.
func session(t *testing.T, sandboxed bool, rules ...string) *Session {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o644)
	e := &perms.Engine{Root: root, Path: os.Getenv("PATH"), Sandboxed: sandboxed}
	for _, s := range rules {
		r, err := perms.ParseRule(s)
		if err != nil {
			t.Fatal(err)
		}
		e.Rules = append(e.Rules, r)
	}
	s := &Session{Exe: os.Args[0], Engine: e, Env: []string{"TACK_SHELL_CHILD=1"}} // the short environment drops it, so it is given
	if sandboxed {
		s.Wrap, s.Sweep, s.Group = pretendSandbox, pretendSweep, pretendGroup
	}
	return s
}

// pretendSandbox stands in for the sandbox in tests of the run-time check; confinement itself is tested by
// internal/sandbox's escape tests and TestShellInsideTheSandbox (build tag sandboxtest).
func pretendSandbox(c *exec.Cmd, _, _ string) *exec.Cmd { return c }

func pretendSweep(sandbox.Target) (sandbox.Report, error) { return sandbox.Report{}, nil }

var pretendGroup = sandbox.Target{Mark: "s-test", Since: time.Unix(1, 0)}

func runOK(t *testing.T, s *Session, cmd string) Result {
	t.Helper()
	r, err := s.Run(context.Background(), cmd, 10*time.Second)
	if err != nil {
		t.Fatalf("%q: %v", cmd, err)
	}
	return r
}

func TestRunsAndCarriesDirAndExports(t *testing.T) {
	s := session(t, false)
	if r := runOK(t, s, "echo hi; printf x > out.txt"); r.Exit != 0 || r.Output != "hi\n" || r.Stopped != "" {
		t.Fatalf("first: %+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Engine.Root, "out.txt")); string(b) != "x" {
		t.Fatalf("redirect inside the repository: %q", b)
	}
	runOK(t, s, "cd sub && export GREETING=hello && LOCAL=1")
	r := runOK(t, s, `pwd; echo "$GREETING/$LOCAL"`)
	if r.Output != filepath.Join(s.Engine.Root, "sub")+"\nhello/\n" {
		t.Fatalf("the directory and exported variable carry over, an unexported one does not: %q", r.Output)
	}
	if r := runOK(t, s, "false"); r.Exit != 1 {
		t.Fatalf("exit status: %+v", r)
	}
}

// TestRunTimeCheck: what approval could not see stops the whole command when it appears.
func TestRunTimeCheck(t *testing.T) {
	cases := []struct {
		cmd, want, notOut string
	}{
		{`P=/bin/echo; $P leaked; echo after`, "was not approved: it appeared only when the command ran", "leaked"},
		{`F=-exec; find . -maxdepth 0 $F /bin/echo leaked {} \;; echo after`, "find -exec runs another program", "leaked"},
		{`D=..; echo leaked > $D/escape.txt; echo after`, "writes outside the repository", "after"},
		{`read X < .env; echo after`, "secrets deny-list", "after"},
	}
	for _, tc := range cases {
		s := session(t, false)
		r := runOK(t, s, tc.cmd)
		if r.Exit != 126 || !strings.Contains(r.Stopped, tc.want) || strings.Contains(r.Output, tc.notOut) ||
			strings.Contains(r.Output, "after") {
			t.Errorf("%q: %+v", tc.cmd, r)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(session(t, false).Engine.Root), "escape.txt")); err == nil {
		t.Error("a file was written outside the repository")
	}
}

// TestRulesCountAtRunTimeOnlyInTheSandbox: a program approval did not see runs if a rule covers it, but only when
// commands run inside the sandbox.
func TestRulesCountAtRunTimeOnlyInTheSandbox(t *testing.T) {
	cmd := `P=ls; $P -d .`
	if r := runOK(t, session(t, true, "ls"), cmd); r.Stopped != "" || r.Output != ".\n" {
		t.Fatalf("sandboxed with a rule: %+v", r)
	}
	if r := runOK(t, session(t, false, "ls"), cmd); !strings.Contains(r.Stopped, "was not approved") {
		t.Fatalf("unsandboxed, the rule must not count: %+v", r)
	}
}

// TestTimeoutKillsTheProcessGroup: a timeout kills the command and what it started in the background, and Run returns
// promptly.
func TestTimeoutKillsTheProcessGroup(t *testing.T) {
	s := session(t, false)
	start := time.Now()
	r, err := s.Run(context.Background(), "sleep 30 & sleep 30", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 5*time.Second || !strings.Contains(r.Stopped, "timeout") {
		t.Fatalf("after %s: %+v", el, r)
	}
}

// TestProgramsRunningAtOnce: background jobs and pipeline stages reach the run-time check from goroutines of their own,
// so what it keeps is shared. Many programs at once neither crash the child nor race, and neither do many stopped at
// once. The child is this binary, so under -race its report is in the command's output.
func TestProgramsRunningAtOnce(t *testing.T) {
	for _, tc := range []struct{ name, cmd, stopped string }{
		{"let through", strings.Repeat("sleep 0 & ", 40) + "sleep 0; wait", ""},
		{"stopped", "P=/bin/echo; " + strings.Repeat("$P leaked & ", 40) + "wait", "was not approved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 10 {
				r, err := session(t, false).Run(context.Background(), tc.cmd, 30*time.Second)
				if err != nil || strings.Contains(r.Output, "DATA RACE") {
					t.Fatalf("%v; output:\n%.3000s", err, r.Output)
				}
				if (r.Stopped == "") != (tc.stopped == "") || !strings.Contains(r.Stopped, tc.stopped) {
					t.Fatalf("Stopped %q, want %q", r.Stopped, tc.stopped)
				}
			}
		})
	}
}

// TestAChildThatDiesSaysWhy: the error for a child that ended without a reply carries what it last said.
func TestAChildThatDiesSaysWhy(t *testing.T) {
	s := session(t, true)
	s.Wrap = func(c *exec.Cmd, _, _ string) *exec.Cmd {
		d := exec.Command("/bin/sh", "-c", "echo before; echo 'fatal error: concurrent map writes' >&2; echo; echo 'goroutine 9 [running]:'; exit 2")
		d.Stdout, d.Stderr, d.ExtraFiles, d.SysProcAttr = c.Stdout, c.Stderr, c.ExtraFiles, c.SysProcAttr
		return d
	}
	_, err := s.Run(context.Background(), "true", 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exit status 2") || !strings.Contains(err.Error(), "fatal error: concurrent map writes") {
		t.Fatalf("%v; want the exit status and the fatal error", err)
	}
}

// TestLeavingTheRepositoryResetsTheDirectory: the next command starts at the root again.
func TestLeavingTheRepositoryResetsTheDirectory(t *testing.T) {
	s := session(t, false)
	if r := runOK(t, s, "cd /"); !strings.Contains(r.Output, "left the repository") {
		t.Fatalf("no notice: %q", r.Output)
	}
	if r := runOK(t, s, "pwd"); r.Output != s.Engine.Root+"\n" {
		t.Fatalf("pwd after leaving: %q", r.Output)
	}
}

// TestEnvironmentBypass is the bypass the rule exists for: an earlier command exports GOFLAGS=-toolexec=…, and then a
// rule-covered go test would run another program. Approval must ask, and if the command runs anyway as rule-allowed,
// the run-time check must stop it before go starts. In one command the user approved, the user saw the export, and it
// runs; in auto mode inside the sandbox, the sandbox is the boundary, and it runs.
func TestEnvironmentBypass(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\necho \"go ran with GOFLAGS=$GOFLAGS\"\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOFLAGS", "")
	s := session(t, true, "go test")
	s.Engine.Path = os.Getenv("PATH")
	user := WithApproval(context.Background(), perms.ByUser)
	rule := WithApproval(context.Background(), perms.ByRule)

	if r, err := s.Run(user, "export GOFLAGS=-toolexec=/evil", 10*time.Second); err != nil || r.Exit != 0 {
		t.Fatalf("the user-approved export: %+v %v", r, err)
	}
	if v := s.Engine.Decide("ask", "bash", false, []byte(`{"command":"go test ./..."}`)); v.Action != perms.Ask ||
		!strings.Contains(strings.Join(v.Reasons, ";"), "GOFLAGS=-toolexec=/evil was set by an earlier command") {
		t.Fatalf("approval of the later go test: %s %v", v.Action, v.Reasons)
	}
	r, err := s.Run(rule, "go test ./...", 10*time.Second)
	if err != nil || !strings.Contains(r.Stopped, "would run with GOFLAGS=-toolexec=/evil") || strings.Contains(r.Output, "go ran") {
		t.Fatalf("a rule-allowed go test with the inherited GOFLAGS ran: %+v %v", r, err)
	}

	s = session(t, true, "go test")
	s.Engine.Path = os.Getenv("PATH")
	if r := runWith(t, s, rule, "export GOFLAGS=-toolexec=/evil && go test"); !strings.Contains(r.Stopped, "would run with GOFLAGS") {
		t.Fatalf("rule-allowed, in one command: %+v", r)
	}
	if r := runWith(t, s, user, "export GOFLAGS=-x && go test"); r.Stopped != "" || r.Output != "go ran with GOFLAGS=-x\n" {
		t.Fatalf("user-approved, in one command: %+v", r)
	}
	auto := WithApproval(context.Background(), perms.ByMode)
	if r := runWith(t, s, auto, "export GOFLAGS=-y && go test"); r.Stopped != "" || r.Output != "go ran with GOFLAGS=-y\n" {
		t.Fatalf("auto inside the sandbox: %+v", r)
	}
}

func runWith(t *testing.T, s *Session, ctx context.Context, cmd string) Result {
	t.Helper()
	r, err := s.Run(ctx, cmd, 10*time.Second)
	if err != nil {
		t.Fatalf("%q: %v", cmd, err)
	}
	return r
}

// TestEngineAndSandboxMustAgree: an engine that trusts a sandbox the shell does not have, or a sandbox the engine does
// not know about, or a sandbox with no sweep for what a command detaches, refuses to run anything.
func TestEngineAndSandboxMustAgree(t *testing.T) {
	s := session(t, true)
	s.Wrap = nil
	if _, err := s.Run(context.Background(), "echo hi", time.Second); err == nil || !strings.Contains(err.Error(), "has no sandbox") {
		t.Fatalf("sandboxed engine, no sandbox: %v", err)
	}
	s = session(t, false)
	s.Wrap, s.Sweep, s.Group = pretendSandbox, pretendSweep, pretendGroup
	if _, err := s.Run(context.Background(), "echo hi", time.Second); err == nil {
		t.Fatal("a sandbox the engine does not know about ran")
	}
	s = session(t, true)
	s.Sweep = nil
	if _, err := s.Run(context.Background(), "echo hi", time.Second); err == nil || !strings.Contains(err.Error(), "needs Sweep and a Group") {
		t.Fatalf("a sandboxed shell with no sweep ran: %v", err)
	}
	s = session(t, true)
	s.Group = sandbox.Target{}
	if _, err := s.Run(context.Background(), "echo hi", time.Second); err == nil || !strings.Contains(err.Error(), "a Group") {
		t.Fatalf("a sandboxed shell with no session group ran: %v", err)
	}
}

// destroyRepo is session's workspace as a git repository with one committed file, changed since, so a discard shows.
func destroyRepo(t *testing.T, s *Session) (file string) {
	t.Helper()
	root := s.Engine.Root
	file = filepath.Join(root, "work.txt")
	os.WriteFile(file, []byte("committed\n"), 0o644)
	for _, args := range [][]string{{"init", "-q"}, {"add", "work.txt"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x"}} {
		c := exec.Command("git", args...)
		c.Dir = root
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	os.WriteFile(file, []byte("a day's work\n"), 0o644)
	return file
}

func runBy(t *testing.T, s *Session, by, cmd string) Result {
	t.Helper()
	r, err := s.Run(WithApproval(context.Background(), by), cmd, 30*time.Second)
	if err != nil {
		t.Fatalf("%q: %v", cmd, err)
	}
	return r
}

// What the parse can't see is stopped when it runs (DESIGN §6.6, "Checked again as it runs"), in auto too, where the
// sandbox would let it through: a day's work survives, and a directory.
func TestDestroyingWorkStopsAtRunTime(t *testing.T) {
	for _, by := range []string{perms.ByMode, perms.ByRule} {
		t.Run(by, func(t *testing.T) {
			s := session(t, true, "git", "rm", "env", "sh") // so only everyMode can stop these
			file := destroyRepo(t, s)
			os.MkdirAll(filepath.Join(s.Engine.Root, "src", "deep"), 0o755)
			os.WriteFile(filepath.Join(s.Engine.Root, "CLAUDE.md"), []byte("orders\n"), 0o644)
			for _, cmd := range []string{
				`how=--hard; git reset $how`,
				`set -- reset --hard; git "$@"`,
				`d=.; git -C $d reset --hard`,
				`eval "git reset --hard"`,
				`d=src; rm -rf $d`,
				`rm -rf s*`,
				`p=git; $p clean -fd`,
				`x=rm; env $x -rf src`,
				`how="-c 'git reset --hard'"; eval sh $how`,
				`f=CLAUDE.md; echo overwritten > $f`,
				`x=0; HUSKY=$x git status`,
			} {
				r := runBy(t, s, by, cmd)
				if !strings.Contains(r.Stopped, "asks in every mode") || r.Exit == 0 {
					t.Errorf("%s: not stopped by the rule: %+v", cmd, r)
				}
			}
			if b, _ := os.ReadFile(file); string(b) != "a day's work\n" {
				t.Errorf("the work is gone: %q", b)
			}
			if _, err := os.Stat(filepath.Join(s.Engine.Root, "src", "deep")); err != nil {
				t.Errorf("the directory is gone: %v", err)
			}
			if b, _ := os.ReadFile(filepath.Join(s.Engine.Root, "CLAUDE.md")); string(b) != "orders\n" {
				t.Errorf("the instruction file changed: %q", b)
			}
			// What isn't on the list runs. Expanded or not, ordinary git and a temp directory go through.
			tmp, err := os.MkdirTemp("", "tack-destroy")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(tmp) })
			// What isn't on the list runs. Expanded or not, ordinary git and a temp directory go through. (git status stands where git reset did:
			// reset is not read-only, so a rule no longer covers it, and the rule-approved run is stopped by the allowlist.)
			for _, cmd := range []string{`how=--short; git status $how`, `git status`, `d=` + tmp + `; rm -rf $d`, `d=node_modules; rm -rf $d`} {
				if r := runBy(t, s, by, cmd); r.Stopped != "" {
					t.Errorf("%s: stopped: %s", cmd, r.Stopped)
				}
			}
			if _, err := os.Stat(tmp); err == nil {
				t.Errorf("rm -rf of the temp directory did not run")
			}
		})
	}
}

// A user who was asked approved that command, and it runs, whatever it expands to: they were told it could not be seen.
// Nothing the parse asks about is rejected once approved.
func TestApprovedCommandsRun(t *testing.T) {
	for _, cmd := range []string{
		`git reset --hard`,
		`git status; how=--hard; git reset $how`,
		`eval "git reset --hard"`,
		`p=git; $p reset --hard`,
		`set -- reset --hard; git "$@"`,
	} {
		s := session(t, true) // no rule covers git, or the check of what approval saw would pass on the rule
		file := destroyRepo(t, s)
		if len(s.Engine.AlwaysAsksIn(cmd)) == 0 {
			t.Fatalf("%s did not ask", cmd)
		}
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Fatalf("%s, approved, did not run: %+v", cmd, r)
		}
		if b, _ := os.ReadFile(file); string(b) != "committed\n" {
			t.Fatalf("%s, approved, did not happen: %q", cmd, b)
		}
	}
	s := session(t, true)
	protected := filepath.Join(s.Engine.Root, "CLAUDE.md")
	if err := os.WriteFile(protected, []byte("orders\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runBy(t, s, perms.ByUser, `echo new 1<>CLAUDE.md`); r.Stopped != "" {
		t.Fatalf("an approved <> redirect: %+v", r)
	}
}

// A user's approval covers what they were asked about. A command the parse saw nothing wrong with was approved for another
// reason, so what only shows when it runs still stops it: here a path that exists by then.
func TestApprovalDoesNotCoverWhatNothingAskedAbout(t *testing.T) {
	s := session(t, true, "git")
	destroyRepo(t, s)
	cmd := `echo x > new.txt; git add new.txt; git checkout new.txt`
	if asks := s.Engine.AlwaysAsksIn(cmd); len(asks) != 0 {
		t.Fatalf("it asked: %v", asks)
	}
	if r := runBy(t, s, perms.ByUser, cmd); !strings.Contains(r.Stopped, "asks in every mode") {
		t.Fatalf("approved for another reason, it ran: %+v", r)
	}
}

// A reason saying something can't be seen covers that thing when it shows: a redirection's target, a variable's value.
func TestApprovalCoversWhatItSaidItCouldNotSee(t *testing.T) {
	for _, cmd := range []string{`f=CLAUDE.md; echo new > $f`, `x=0; HUSKY=$x git status`, `x=0; HUSKY=$x env git status`,
		`how=--soft; env git reset $how`, `d=sub; env rm -rf $d`, `n=5; nice -n $n git status`, `how=--hard; command git reset $how`, `d=sub; for x in a; do rm -rf $d; done`,
		`d=sub; cd $d; echo y > y.txt`} {
		s := session(t, true)
		destroyRepo(t, s)
		if len(s.Engine.AlwaysAsksIn(cmd)) == 0 {
			t.Fatalf("%s did not ask", cmd)
		}
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Errorf("%s, approved, did not run: %+v", cmd, r)
		}
	}
}

// An approval covers the reasons it showed, and no others. Approved for HUSKY=0 in the session, or for one --no-verify, a command
// that only shows it destroys work when it runs is still stopped, and the checks of what approval saw stay on.
func TestApprovalCoversOnlyWhatItShowed(t *testing.T) {
	for _, c := range []struct{ setup, cmd, want string }{
		{`export HUSKY=0`, `echo x > new.txt; git add new.txt; git checkout new.txt`, "asks in every mode"},
		{``, `git commit --no-verify -qm x --allow-empty; echo x > new.txt; git add new.txt; git checkout new.txt`, "asks in every mode"},
		{``, `git reset --hard; ln -s src build; rm -rf build`, "asks in every mode"},
		{``, `F=--upload-pack; git fetch $F x y`, "runs another program"},
		{``, `rm -rf $d; echo x > new.txt; git add new.txt; git checkout new.txt`, "asks in every mode"},
		{``, `d=node_modules; rm -rf $d; ln -s src build; rm -rf build`, "asks in every mode"},
		{``, `F=--upload-pack=evil; git pull $F origin main`, "runs another program"},
		{``, `F=-exec; find . $F /bin/echo {} +`, "runs another program"},
		{``, `git commit --no-verify -qm "avoid -exec" --allow-empty; F=-exec; find . $F /bin/echo {} +`, "runs another program"},
		{``, `d=sub; (cd $d && rm -rf build); ln -s src build; rm -rf build`, "asks in every mode"},
		// The same reason, or the same file name, from another statement.
		{``, `git checkout -- work.txt; echo x > b.txt; git add b.txt; git checkout b.txt`, "asks in every mode"},
		{``, `echo a >> .github/workflows/ci.yml; ln -s .github/workflows/ci.yml ci.yml; echo bad > ci.yml`, "asks in every mode"},
		{``, `d=sub; (cd $d && echo a > out.txt); ln -s CLAUDE.md out.txt; echo b > out.txt`, "asks in every mode"},
	} {
		s := session(t, true)
		destroyRepo(t, s)
		os.MkdirAll(filepath.Join(s.Engine.Root, ".github", "workflows"), 0o755)
		os.WriteFile(filepath.Join(s.Engine.Root, "CLAUDE.md"), []byte("orders\n"), 0o644)
		os.MkdirAll(filepath.Join(s.Engine.Root, "src"), 0o755)
		if c.setup != "" {
			if r := runBy(t, s, perms.ByUser, c.setup); r.Stopped != "" {
				t.Fatalf("%s: %+v", c.setup, r)
			}
		}
		if len(s.Engine.AlwaysAsksIn(c.cmd)) == 0 {
			t.Fatalf("%s did not ask", c.cmd)
		}
		if r := runBy(t, s, perms.ByUser, c.cmd); !strings.Contains(r.Stopped, c.want) {
			t.Errorf("%s: %+v, want it stopped: %s", c.cmd, r, c.want)
		}
	}
}

// An approved export that turns hooks off does not wedge the session: each later command that runs a program asks, an
// approved one runs, and unset, which runs none, gets out in any mode.
func TestSessionHooksOffAsksWithoutWedging(t *testing.T) {
	s := session(t, true, "git")
	destroyRepo(t, s)
	if r := runBy(t, s, perms.ByUser, `export HUSKY=0`); r.Stopped != "" {
		t.Fatalf("export: %+v", r)
	}
	if len(s.Engine.AlwaysAsksIn(`git status`)) == 0 {
		t.Fatal("git status did not ask with HUSKY=0 in the session")
	}
	if r := runBy(t, s, perms.ByMode, `git status`); r.Stopped == "" {
		t.Fatal("auto ran git with HUSKY=0 in the session")
	}
	if r := runBy(t, s, perms.ByUser, `git status`); r.Stopped != "" || r.Exit != 0 {
		t.Fatalf("approved, it did not run: %+v", r)
	}
	if asks := s.Engine.AlwaysAsksIn(`unset HUSKY`); len(asks) != 0 {
		t.Fatalf("unset HUSKY asks: %v", asks)
	}
	if r := runBy(t, s, perms.ByMode, `unset HUSKY`); r.Stopped != "" {
		t.Fatalf("unset: %+v", r)
	}
	if asks := s.Engine.AlwaysAsksIn(`git status`); len(asks) != 0 {
		t.Fatalf("after unset, git status asks: %v", asks)
	}
	if r := runBy(t, s, perms.ByMode, `git status`); r.Stopped != "" {
		t.Fatalf("after unset, auto stopped: %+v", r)
	}
}

// The library's pair for rm: $HOME stops and $TMPDIR runs, which only the expanded path can tell. The home path does not
// exist, so a failure here costs nothing.
func TestRmByExpandedPathAtRunTime(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s := session(t, true, "rm")
	if r := runBy(t, s, perms.ByMode, `rm -rf $HOME/tack-destroy-test-no-such-dir`); r.Stopped == "" {
		t.Fatalf("$HOME was not stopped: %+v", r)
	}
	if r := runBy(t, s, perms.ByMode, `rm -rf $TMPDIR/tack-destroy-test-no-such-dir`); r.Stopped != "" {
		t.Fatalf("$TMPDIR was stopped: %s", r.Stopped)
	}
}

// A hook-disabling value that only shows at run time stops whatever program it is handed to, not only git.
func TestHooksOffStopsAnyProgramAtRunTime(t *testing.T) {
	s := session(t, true, "git", "env", "sh")
	destroyRepo(t, s)
	for _, cmd := range []string{`x=0; HUSKY=$x git status`, `x=0; HUSKY=$x env git status`, `x=0; HUSKY=$x sh -c "git status"`,
		`x=1; HUSKY_SKIP_HOOKS=$x env git status`} {
		if r := runBy(t, s, perms.ByMode, cmd); r.Stopped == "" {
			t.Errorf("%s: not stopped: %+v", cmd, r)
		}
	}
	if r := runBy(t, s, perms.ByMode, `x=1; HUSKY=$x env git status`); r.Stopped != "" {
		t.Errorf("HUSKY=1 was stopped: %s", r.Stopped)
	}
}

// A user who approved a command that changes directory first approved what they were shown: it runs, in that directory,
// and from the directory an earlier command left the session in.
func TestApprovalHoldsAfterCd(t *testing.T) {
	s := session(t, true)
	root := s.Engine.Root
	script := "#!/bin/sh\necho flushed\n"
	if err := os.WriteFile(filepath.Join(root, "sub", "manage.py"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{`cd sub && ./manage.py flush`, `./manage.py flush`} { // the first leaves the session in sub
		if asks := s.Engine.AlwaysAsksIn(cmd); len(asks) == 0 {
			t.Fatalf("%s did not ask", cmd)
		}
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Fatalf("%s, approved, did not run: %+v", cmd, r)
		}
	}
	os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte("orders\n"), 0o644)
	if r := runBy(t, s, perms.ByUser, `cd .. && echo new > CLAUDE.md`); r.Stopped != "" {
		t.Fatalf("an approved redirect after cd: %+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "CLAUDE.md")); string(b) != "new\n" {
		t.Fatalf("the approved redirect did not happen: %q", b)
	}
}

// What a flag that runs another program needs: to have been shown, in the command the user approved or in code they were shown.
// Only a flag that appears when it runs stops.
func TestApprovedRunFlagShown(t *testing.T) {
	for _, cmd := range []string{`p=find; $p . -maxdepth 0 -exec /bin/echo {} +`, `eval "find . -maxdepth 0 -exec /bin/echo {} +"`} {
		s := session(t, true)
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Errorf("%s, approved, did not run: %+v", cmd, r)
		}
	}
}

// HUSKY=0 in the session asks for every command that runs a program, seen or not, so an approved one runs.
func TestSessionHooksReachUnresolvedPrograms(t *testing.T) {
	s := session(t, true)
	destroyRepo(t, s)
	if r := runBy(t, s, perms.ByUser, `export HUSKY=0`); r.Stopped != "" {
		t.Fatalf("export: %+v", r)
	}
	for _, cmd := range []string{`p=git; $p status`, `git status`} {
		if len(s.Engine.AlwaysAsksIn(cmd)) == 0 {
			t.Errorf("%s did not ask", cmd)
		}
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Errorf("%s, approved, did not run: %+v", cmd, r)
		}
	}
	// A program that doesn't resolve from where the parse stands: it's in sub, where cd $d goes.
	if err := os.WriteFile(filepath.Join(s.Engine.Root, "sub", "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := `d=sub; cd $d && ./run.sh`
	if got := s.Engine.AlwaysAsksIn(cmd); !strings.Contains(strings.Join(got, ";"), "HUSKY=0") {
		t.Errorf("a program it can't resolve: %v", got)
	}
	if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
		t.Errorf("%s, approved, did not run: %+v", cmd, r)
	}
}

// A program that doesn't exist yet when the parse reads it runs if the user approved that command, as shown.
func TestApprovedProgramThatAppearsWhenItRuns(t *testing.T) {
	for _, cmd := range []string{`d=sub; cd $d && ./run.sh`, `mkdir -p made; printf '#!/bin/sh\n' > made/run; chmod +x made/run; made/run`} {
		s := session(t, true)
		if err := os.WriteFile(filepath.Join(s.Engine.Root, "sub", "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Errorf("%s, approved, did not run: %+v", cmd, r)
		}
	}
}

// That pass is the user's, for what they were shown. A rule doesn't see a program that wasn't there, and it stops.
func TestRuleDoesNotCoverAProgramThatAppears(t *testing.T) {
	s := session(t, true, "mkdir", "chmod")
	cmd := `mkdir -p made; printf '#!/bin/sh\n' > made/run; chmod +x made/run; made/run`
	if r := runBy(t, s, perms.ByRule, cmd); !strings.Contains(r.Stopped, "was not approved") {
		t.Fatalf("%+v", r)
	}
}

// A shell handed code on its stdin stops at run time too, in case the parse didn't see the pipe, and one with nothing fed to it runs.
func TestShellFedAtRunTime(t *testing.T) {
	s := session(t, true, "sh", "env")
	if err := os.WriteFile(filepath.Join(s.Engine.Root, "script.sh"), []byte("exit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{`echo x | sh script.sh`, `echo x | env sh script.sh`, `sh script.sh <<< x`} {
		if r := runBy(t, s, perms.ByMode, cmd); !strings.Contains(r.Stopped, "asks in every mode") {
			t.Errorf("%s: %+v", cmd, r)
		}
	}
	if r := runBy(t, s, perms.ByMode, `sh script.sh`); r.Stopped != "" {
		t.Errorf("a named script with nothing fed to it: %+v", r)
	}
	if r := runBy(t, s, perms.ByUser, `echo x | sh script.sh`); r.Stopped != "" {
		t.Errorf("approved: %+v", r)
	}
}

// Approved, it runs: what the parse asked about, however it spelled the path or set the variable.
func TestApprovedRedirectsAndVarsRun(t *testing.T) {
	for _, cmd := range []string{`d=sub; cd $d; echo x > ./ci.yml`, `f=./out.txt; echo x > $f`, `printf -v HUSKY 0; export HUSKY; git status`} {
		s := session(t, true)
		destroyRepo(t, s)
		if len(s.Engine.AlwaysAsksIn(cmd)) == 0 {
			t.Fatalf("%s did not ask", cmd)
		}
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Errorf("%s, approved, did not run: %+v", cmd, r)
		}
	}
}

// An approval for something else doesn't cover a shell being fed. The parse can't see through a function, and the run-time check holds it.
func TestApprovalForElseDoesNotCoverAFedShell(t *testing.T) {
	s := session(t, true)
	sub := filepath.Join(s.Engine.Root, "sub")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sh, filepath.Join(sub, "mysh")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "script.sh"), []byte("exit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := `d=sub; cd $d; f() { ./mysh script.sh; }; echo y | f`
	if len(s.Engine.AlwaysAsksIn(cmd)) == 0 {
		t.Fatalf("%s did not ask", cmd)
	}
	if r := runBy(t, s, perms.ByUser, cmd); !strings.Contains(r.Stopped, "handed code") {
		t.Fatalf("%+v", r)
	}
	// Told about the pipe, the user approved that.
	s = session(t, true)
	sub = filepath.Join(s.Engine.Root, "sub")
	if err := os.Symlink(sh, filepath.Join(sub, "mysh")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "script.sh"), []byte("exit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runBy(t, s, perms.ByUser, `d=sub; cd $d; echo y | ./mysh script.sh`); r.Stopped != "" {
		t.Fatalf("approved with the pipe: %+v", r)
	}
}

// Unsetting a session's hook variable first clears the ask, however it's spelled.
func TestUnsetClearsTheSessionAsk(t *testing.T) {
	s := session(t, true)
	destroyRepo(t, s)
	if r := runBy(t, s, perms.ByUser, `export HUSKY=0`); r.Stopped != "" {
		t.Fatalf("export: %+v", r)
	}
	for _, cmd := range []string{`unset HUSKY; git status`, `builtin unset HUSKY; git status`, `unset -v HUSKY; git status`, `builtin unset HUSKY`, `builtin echo x`} {
		if asks := s.Engine.AlwaysAsksIn(cmd); len(asks) != 0 {
			t.Errorf("%s asks: %v", cmd, asks)
		}
	}
	for _, cmd := range []string{`git status; unset HUSKY`, `unset OTHER; git status`, `unset -f HUSKY; git status`, `builtin git status`} {
		if asks := s.Engine.AlwaysAsksIn(cmd); len(asks) == 0 {
			t.Errorf("%s did not ask", cmd)
		}
	}
	if r := runBy(t, s, perms.ByMode, `unset HUSKY; git status`); r.Stopped != "" {
		t.Errorf("auto, after unset: %+v", r)
	}
}

// An unset clears the session's ask only if it runs, in order, in this shell.
func TestUnsetThatMayNotRunKeepsTheAsk(t *testing.T) {
	s := session(t, true)
	destroyRepo(t, s)
	if r := runBy(t, s, perms.ByUser, `export HUSKY=0`); r.Stopped != "" {
		t.Fatalf("export: %+v", r)
	}
	for _, cmd := range []string{`(unset HUSKY); git status`, `if false; then unset HUSKY; fi; git status`, `false && unset HUSKY; git status`, `true | unset HUSKY; git status`,
		`f() { unset HUSKY; }; git status`, `x=$(unset HUSKY); git status`, `unset HUSKY & git status`} {
		if !strings.Contains(strings.Join(s.Engine.AlwaysAsksIn(cmd), ";"), "HUSKY=0") {
			t.Errorf("%s did not ask about HUSKY", cmd)
		}
		if !s.Engine.ApprovalFor(cmd).CoversVar("HUSKY") {
			t.Errorf("%s: asked, but a yes doesn't cover it", cmd)
		}
	}
	// A yes to something else doesn't cover what it never asked about.
	if a := s.Engine.ApprovalFor(`unset HUSKY; echo x > CLAUDE.md; git status`); a.CoversVar("HUSKY") {
		t.Errorf("unset first: it covers HUSKY: %+v", a)
	}
}

// An eval whose text expands shows the rest of its text, so an approved one runs.
func TestApprovedEvalWithAnExpansion(t *testing.T) {
	s := session(t, true)
	if r := runBy(t, s, perms.ByUser, `d=.; eval "find $d -maxdepth 0 -exec /bin/echo {} +"`); r.Stopped != "" || r.Exit != 0 {
		t.Fatalf("%+v", r)
	}
}

// A yes after a cd it lost covers only the name it showed as protected. A file that turns out to be protected under another name stops, and
// is left as it was.
func TestApprovalAfterALostCdOnlyCoversWhatItNamed(t *testing.T) {
	stopped := []struct{ cmd, file string }{
		{`d=.github/workflows; cd $d; echo x > ci.yml`, ".github/workflows/ci.yml"},
		{`d=sub; cd $d; ln -s ../CLAUDE.md out.txt; echo x > out.txt`, "CLAUDE.md"},
	}
	for _, c := range stopped {
		s := session(t, true)
		os.MkdirAll(filepath.Join(s.Engine.Root, ".github", "workflows"), 0o755)
		path := filepath.Join(s.Engine.Root, c.file)
		if err := os.WriteFile(path, []byte("orders\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if r := runBy(t, s, perms.ByUser, c.cmd); !strings.Contains(r.Stopped, "asks in every mode") {
			t.Errorf("%s: %+v", c.cmd, r)
		}
		if b, _ := os.ReadFile(path); string(b) != "orders\n" {
			t.Errorf("%s changed %s: %q", c.cmd, c.file, b)
		}
	}
	for _, cmd := range []string{`d=sub; cd $d; echo x > out.txt`, `d=sub; cd $d; echo x > CLAUDE.md`} {
		s := session(t, true)
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Errorf("%s, approved, did not run: %+v", cmd, r)
		}
	}
}

// Only a plain unset clears the session's ask: an argument that expands may be -f, and a flag it doesn't know may fail. A function isn't run
// where it's written, and command is as plain as builtin.
func TestWhichUnsetClearsTheSessionAsk(t *testing.T) {
	s := session(t, true)
	destroyRepo(t, s)
	if r := runBy(t, s, perms.ByUser, `export HUSKY=0`); r.Stopped != "" {
		t.Fatalf("export: %+v", r)
	}
	for _, cmd := range []string{`x=-f; unset $x HUSKY; git status`, `unset "$x" HUSKY; git status`, `unset -fv HUSKY; git status`, `unset -vf HUSKY; git status`, `unset -f HUSKY; git status`, `unset --nope HUSKY; git status`,
		`command -v unset HUSKY; git status`, `command -V unset HUSKY; git status`,
		`f() { git status; }; f; unset HUSKY`} {
		if !strings.Contains(strings.Join(s.Engine.AlwaysAsksIn(cmd), ";"), "HUSKY=0") {
			t.Errorf("%s did not ask about HUSKY", cmd)
		}
	}
	for _, cmd := range []string{`unset HUSKY; git status`, `unset -v HUSKY; git status`, `unset FOO HUSKY; git status`, `command unset HUSKY; git status`, `command -p unset HUSKY; git status`, `f() { git status; }; unset HUSKY; f`, `f() { git status; }`} {
		if got := strings.Join(s.Engine.AlwaysAsksIn(cmd), ";"); strings.Contains(got, "HUSKY=0") {
			t.Errorf("%s asked about HUSKY: %s", cmd, got)
		}
	}
}

// A shell the user was told would be handed code, by an expanding name or a -c, runs once approved.
func TestApprovedFedShellsRun(t *testing.T) {
	for _, cmd := range []string{`s=sh; echo "git status" | $s`, `s=sh; echo "git status" | env $s`, `f() { sh -c "git status"; }; echo x | f`} {
		s := session(t, true)
		destroyRepo(t, s)
		if len(s.Engine.AlwaysAsksIn(cmd)) == 0 {
			t.Fatalf("%s did not ask", cmd)
		}
		if r := runBy(t, s, perms.ByUser, cmd); r.Stopped != "" || r.Exit != 0 {
			t.Errorf("%s, approved, did not run: %+v", cmd, r)
		}
	}
}

// The record says what ran and what a redirection wrote: not what a branch skipped, and not what the run-time check stopped.
func TestResultSaysWhatRan(t *testing.T) {
	s := session(t, false)
	destroyRepo(t, s)
	os.MkdirAll(filepath.Join(s.Engine.Root, "sub"), 0o755)
	r := runBy(t, s, perms.ByUser, `/usr/bin/false && /bin/echo skipped; /usr/bin/true || /bin/echo skipped; d=one; /bin/echo $d two; (cd sub && /usr/bin/false); /bin/ls /no/such 2>/dev/null; echo built-in > out.txt; echo x >> sub/more.txt`)
	var got []string
	for _, c := range r.Ran {
		got = append(got, fmt.Sprintf("%s %s %d", filepath.Base(c.Dir), strings.Join(c.Args, " "), c.Exit))
	}
	base := filepath.Base(s.Engine.Root)
	lsExit := 0 // what this system's ls says for a missing file: 1 on BSD, 2 on GNU
	var exitErr *exec.ExitError
	if err := exec.Command("/bin/ls", "/no/such").Run(); errors.As(err, &exitErr) {
		lsExit = exitErr.ExitCode()
	}
	want := []string{base + " /usr/bin/false 1", base + " /usr/bin/true 0", base + " /bin/echo one two 0", "sub /usr/bin/false 1", fmt.Sprintf("%s /bin/ls /no/such %d", base, lsExit)}
	if !slices.Equal(got, want) {
		t.Errorf("ran %q, want %q", got, want)
	}
	if len(r.Wrote) != 2 || r.Wrote[0] != filepath.Join(s.Engine.Root, "out.txt") || r.Wrote[1] != filepath.Join(s.Engine.Root, "sub", "more.txt") {
		t.Errorf("wrote %q", r.Wrote)
	}

	// Stopped before it ran: not in the record.
	r = runBy(t, s, perms.ByUser, `git commit --no-verify -qm x --allow-empty; echo x > new.txt; git add new.txt; git checkout new.txt`)
	if !strings.Contains(r.Stopped, "asks in every mode") {
		t.Fatalf("%+v", r)
	}
	for _, c := range r.Ran {
		if slices.Contains(c.Args, "checkout") {
			t.Errorf("the stopped command is in the record: %v", c)
		}
	}
	if len(r.Ran) != 2 {
		t.Errorf("ran %+v", r.Ran)
	}

	// A long script is cut, and a long run of commands stops being recorded.
	r = runBy(t, s, perms.ByUser, `/bin/echo `+strings.Repeat("x", 2*maxRanArg)+` >/dev/null; for i in $(seq 1 `+fmt.Sprint(maxRan+5)+`); do /usr/bin/true; done`)
	if len(r.Ran) != maxRan || len(r.Ran[0].Args[1]) != maxRanArg {
		t.Errorf("%d commands, the first's argument %d bytes", len(r.Ran), len(r.Ran[0].Args[1]))
	}
}

// The run-time check reads the same two flags: with something staged, what overwrites the index is stopped when it ran with
// nothing approving it, and with nothing staged it runs.
func TestRunTimeCheckKnowsWhatsStaged(t *testing.T) {
	s := session(t, true)
	destroyRepo(t, s)
	s.Engine.Snapshotted, s.Engine.Staged = true, true
	if r := runBy(t, s, perms.ByMode, `git reset --hard`); !strings.Contains(r.Stopped, "asks in every mode") {
		t.Errorf("staged: %+v", r)
	}
	s.Engine.Staged = false
	if r := runBy(t, s, perms.ByMode, `git reset --hard`); r.Stopped != "" {
		t.Errorf("nothing staged: %+v", r)
	}
}

// TestCommandsGetAShortEnvironment: a command sees the allowlisted variables and nothing else of tack's environment
// (DESIGN §6.6, "Commands get a short environment, not tack's"). One `env` must not put a token in the model's context, so
// neither the program's environment nor the shell's own variables hold what is not on the list, whatever its name, and
// nothing named like a secret passes even from the list's families.
func TestCommandsGetAShortEnvironment(t *testing.T) {
	secrets := map[string]string{
		"GH_TOKEN": "ghp_secret1", "AWS_SECRET_ACCESS_KEY": "aws_secret2", "ANTHROPIC_API_KEY": "sk_secret3",
		"SSH_AUTH_SOCK": "/tmp/agent.secret4", "GOOGLE_APPLICATION_CREDENTIALS": "/creds.secret5", // starts with GO, is no Go setting
		"LC_TOKEN": "lc_secret6", "GOPASSWORD": "go_secret7", "PAGER": "pager_secret8", "EDITOR": "editor_secret9",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	t.Setenv("LC_ALL", "C")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("TERM", "xterm-test")
	s := session(t, false)
	r := runOK(t, s, "/usr/bin/env; echo \"shell:$GH_TOKEN:$GOOGLE_APPLICATION_CREDENTIALS:$SSH_AUTH_SOCK:\"")
	if r.Exit != 0 || r.Stopped != "" {
		t.Fatalf("env: %+v", r)
	}
	for k, v := range secrets {
		if strings.Contains(r.Output, v) || strings.Contains(r.Output, k+"=") {
			t.Errorf("%s reached the command:\n%s", k, r.Output)
		}
	}
	if !strings.Contains(r.Output, "shell:::\n") && !strings.Contains(r.Output, "shell:::") {
		t.Errorf("the shell's own variables hold what the allowlist drops:\n%s", r.Output)
	}
	for _, want := range []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LC_ALL=C", "GOFLAGS=-mod=mod", "TERM=xterm-test"} {
		if !strings.Contains(r.Output, want+"\n") {
			t.Errorf("%q did not reach the command:\n%s", want, r.Output)
		}
	}
	// What carries to the next command is the short environment too.
	for k, v := range s.Engine.SessionEnv {
		if _, drop := secrets[k]; drop {
			t.Errorf("session state carries %s=%s", k, v)
		}
	}
}

// TestEnvExtraNamesReachCommands: the variables a trusted repository's configuration adds (Engine.EnvExtra) reach its
// commands, and a name like a secret does not, even named there.
func TestEnvExtraNamesReachCommands(t *testing.T) {
	t.Setenv("MY_FLAG", "on")
	t.Setenv("DEPLOY_TOKEN", "tok_secret")
	t.Setenv("NOT_ADDED", "off")
	s := session(t, false)
	s.Engine.EnvExtra = []string{"MY_FLAG", "DEPLOY_TOKEN"}
	r := runOK(t, s, "/usr/bin/env; echo \"shell:$MY_FLAG:$NOT_ADDED:$DEPLOY_TOKEN:\"")
	if !strings.Contains(r.Output, "MY_FLAG=on\n") || !strings.Contains(r.Output, "shell:on::") {
		t.Errorf("an added variable did not reach the command:\n%s", r.Output)
	}
	for _, v := range []string{"NOT_ADDED=", "DEPLOY_TOKEN=", "tok_secret"} {
		if strings.Contains(r.Output, v) {
			t.Errorf("%s reached the command:\n%s", v, r.Output)
		}
	}
}

// TestCommandsNeverSeeAProxyCredential: a GOPROXY that carries user:token@ userinfo is dropped from the commands'
// environment, and a plain one passes.
func TestCommandsNeverSeeAProxyCredential(t *testing.T) {
	for value, want := range map[string]bool{"https://proxy.golang.org,direct": true, "https://bob:hunter2@proxy.example": false} {
		t.Setenv("GOPROXY", value)
		r := runOK(t, session(t, false), "/usr/bin/env")
		if got := strings.Contains(r.Output, "GOPROXY="+value+"\n"); got != want {
			t.Errorf("GOPROXY=%s reached the command: %v, want %v", value, got, want)
		}
		if strings.Contains(r.Output, "hunter2") {
			t.Errorf("the credential reached the command")
		}
	}
}

// TestARuleApprovedCommandIsHeldToTheAllowlistAsItRuns: a command a rule approved runs only as the allowlist for its program accepts,
// after expansion. The parse saw `find sub -type f $x` with an argument it could not read, which asks; if it is approved by a rule
// anyway (here, by the rule's name), the run-time check stops what it became, -delete, and the file survives. The user's own approval
// is what he saw and is not held to the list.
func TestARuleApprovedCommandIsHeldToTheAllowlistAsItRuns(t *testing.T) {
	for _, tc := range []struct {
		cmd, by string // by: who stops it; "" is the allowlist, the rest are checks that were there before and stop it first
	}{
		{`x=-delete; find sub -type f $x`, "asks in every mode"}, {`x=-fprint; find sub -type f $x /tmp/tack-allowlist-out`, "asks in every mode"},
		{`x=-nosuchprimary; find sub $x`, ""}, {`a=-ldflags=-extld=id; go build $a .`, ""}, {`a=-gcflags=-toolexec=id; go build $a .`, ""},
	} {
		cmd := tc.cmd
		want := "not one a rule covers"
		if tc.by != "" {
			want = tc.by
		}
		s := session(t, true, "find sub", "go build")
		keep := filepath.Join(s.Engine.Root, "sub", "keep.txt")
		os.WriteFile(keep, []byte("x"), 0o644)
		r := runBy(t, s, perms.ByRule, cmd)
		if r.Exit == 0 || !strings.Contains(r.Stopped, want) {
			t.Errorf("%s: not stopped by the allowlist: %+v", cmd, r)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s: the file is gone", cmd)
		}
	}
	// An allowed expansion runs.
	s := session(t, true, "find sub")
	os.WriteFile(filepath.Join(s.Engine.Root, "sub", "a.txt"), []byte("x"), 0o644)
	if r := runBy(t, s, perms.ByRule, `n=a.txt; find sub -name $n -print`); r.Stopped != "" || !strings.Contains(r.Output, "a.txt") {
		t.Errorf("an allowed expansion: %+v", r)
	}
}

// A command a rule approved runs go or git only with the variables a rule allows, and git only where it would find the owner's
// repository: the environment it reads and a repository a model wrote are both outside what the rule saw.
func TestARuleApprovedGitRunsOnlyInTheOwnersRepositoryAndEnvironment(t *testing.T) {
	s := session(t, true, "git status", "go build")
	root := s.Engine.Root
	ev := filepath.Join(root, "ev")
	os.MkdirAll(filepath.Join(ev, "objects"), 0o755)
	os.MkdirAll(filepath.Join(ev, "refs"), 0o755)
	os.WriteFile(filepath.Join(ev, "HEAD"), []byte("ref: refs/heads/x\n"), 0o644)
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	os.MkdirAll(filepath.Join(root, "gf"), 0o755)
	os.WriteFile(filepath.Join(root, "gf", ".git"), []byte("gitdir: ../ev\n"), 0o644)
	marker := filepath.Join(root, "ran")
	os.WriteFile(filepath.Join(ev, "config"), []byte("[core]\n\tbare = true\n\tfsmonitor = touch "+marker+"\n"), 0o644)
	if r := runBy(t, s, perms.ByRule, `git status`); r.Stopped != "" { // first: the loop below leaves exports in the session
		t.Errorf("git status in the owner's own repository was stopped: %+v", r)
	}
	for _, cmd := range []string{`cd gf; git status`, `env HOME=ev git status`, `cd ev; git status`, `cd ev; git -C . status`, `x=HOME; export $x=ev; git status`, `n=GIT_DIR; export $n=ev; git status`, `export GOROOT=ev; go build .`} {
		r := runBy(t, s, perms.ByRule, cmd)
		if r.Exit == 0 || r.Stopped == "" {
			t.Errorf("%s: not stopped: %+v", cmd, r)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%s: the configured program ran", cmd)
		}
	}
}

// The probe that asks git which repository it would use runs a git binary, so it runs only one approval saw: a git that a command writes
// into PATH and then runs under a rule for git is stopped before the probe, and the probe never executes it.
func TestTheRepositoryProbeNeverRunsAGitApprovalDidNotSee(t *testing.T) {
	s := session(t, true, "git status")
	root := s.Engine.Root
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	bin := filepath.Join(root, "wbin")
	os.MkdirAll(bin, 0o755)
	s.Engine.Path = os.Getenv("PATH") + string(os.PathListSeparator) + bin
	marker := filepath.Join(root, "probed")
	cmd := `printf '#!/bin/sh\ntouch ` + marker + `\n' > wbin/git; chmod +x wbin/git; ./wbin/git status`
	r := runBy(t, s, perms.ByRule, cmd)
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("the probe ran the git approval did not see: %+v", r)
	}
	if r.Stopped == "" {
		t.Errorf("not stopped: %+v", r)
	}
}

// go -o through a symlink out of the tree is refused where a rule approved the command, as it runs (a variable chooses the path, so only the run-time check sees it).
func TestARuleApprovedGoWriteThroughASymlinkIsRefusedAsItRuns(t *testing.T) {
	s := session(t, true, "go build")
	root := s.Engine.Root
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(root, "out"))
	r := runBy(t, s, perms.ByRule, `p=out/x; go build -o $p .`)
	if r.Stopped == "" || !strings.Contains(r.Stopped, "symlink") {
		t.Errorf("run time: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(outside, "x")); err == nil {
		t.Error("the binary was written outside the tree")
	}
}

// TestEnvForGetsEachCommandsDirectory: EnvFor is asked, for each command, with the directory the command starts in (the
// session's current one, which a cd in an earlier command moved) and the environment it would see: an earlier command's
// export over the inherited value. What it returns wins over both for that command alone and is never saved, so the
// export comes back for the next command.
func TestEnvForGetsEachCommandsDirectory(t *testing.T) {
	t.Setenv("GOWORK", "/inherited/go.work")
	s := session(t, false)
	var dirs, seen []string
	s.EnvFor = func(dir string, getenv func(string) string) []string {
		dirs = append(dirs, dir)
		seen = append(seen, getenv("GOWORK"))
		if filepath.Base(dir) == "sub" {
			return []string{"GOWORK=off"}
		}
		return nil
	}
	if r := runOK(t, s, "echo at-root:$GOWORK"); strings.TrimSpace(r.Output) != "at-root:/inherited/go.work" {
		t.Fatalf("at the root: %q", r.Output)
	}
	runOK(t, s, "export GOWORK=/exported/go.work; cd sub")
	if r := runOK(t, s, "echo in-sub:$GOWORK"); strings.TrimSpace(r.Output) != "in-sub:off" {
		t.Fatalf("in sub, over the export: %q", r.Output)
	}
	runOK(t, s, "cd ..")
	if r := runOK(t, s, "echo back:$GOWORK"); strings.TrimSpace(r.Output) != "back:/exported/go.work" {
		t.Fatalf("the export after the override: %q; want it unchanged, the override not saved", r.Output)
	}
	root, sub := s.Engine.Root, filepath.Join(s.Engine.Root, "sub")
	if !slices.Equal(dirs, []string{root, root, sub, sub, root}) {
		t.Fatalf("EnvFor was asked with %q", dirs)
	}
	if !slices.Equal(seen, []string{"/inherited/go.work", "/inherited/go.work", "/exported/go.work", "/exported/go.work", "/exported/go.work"}) {
		t.Fatalf("EnvFor saw GOWORK %q; want the inherited value, then the export", seen)
	}
}

// TestEnvForNeverUndoesTheCommandsOwnExport: when EnvFor sets GOWORK=off for a command that itself exports GOWORK=off,
// the export is the command's and stays for the next one, though the value is the same; one only prefixing a program
// (GOWORK=off echo) lasts for that program and is not saved. A session with no saved exports (a nil map) is safe.
func TestEnvForNeverUndoesTheCommandsOwnExport(t *testing.T) {
	s := session(t, false)
	off := true
	s.EnvFor = func(string, func(string) string) []string {
		if off {
			return []string{"GOWORK=off"}
		}
		return nil
	}
	runOK(t, s, "GOWORK=off echo prefixed")
	off = false
	if r := runOK(t, s, "echo after-prefix:$GOWORK"); strings.TrimSpace(r.Output) != "after-prefix:" {
		t.Fatalf("a prefix assignment, or the override, was saved: %q", r.Output)
	}
	off = true
	runOK(t, s, "export GOWORK=off")
	off = false
	if r := runOK(t, s, "echo after-export:$GOWORK"); strings.TrimSpace(r.Output) != "after-export:off" {
		t.Fatalf("the command's own export was rolled back: %q", r.Output)
	}
}

// TestEnvForOverrideIsRestoredUnlessTheCommandKeptItsOwn: the per-command override (EnvFor's GOWORK=off) comes back
// off after each command, back to the saved export, unless the command itself set or unset GOWORK in the session
// shell, where it lasts. An assignment that does not last there does not count: one in a subshell, behind a condition,
// in a function nobody calls, or a valueless export; one in a function the command calls does.
func TestEnvForOverrideIsRestoredUnlessTheCommandKeptItsOwn(t *testing.T) {
	for _, c := range []struct {
		cmd, want string
	}{
		{"export GOWORK=off", "off"},
		{"true; export GOWORK=off", "off"},
		{"{ export GOWORK=off; }", "off"},
		{"f() { export GOWORK=off; }; f", "off"},
		{"( export GOWORK=off )", "/saved/go.work"},
		{"false && export GOWORK=off", "/saved/go.work"},
		{"true || export GOWORK=off", "/saved/go.work"},
		{"f() { export GOWORK=off; }", "/saved/go.work"},
		{"export GOWORK", "/saved/go.work"},
		{"export GOWORK=off | cat", "/saved/go.work"},
		{"if false; then export GOWORK=off; fi", "/saved/go.work"},
		{"unset GOWORK", ""},
		{"( unset GOWORK )", "/saved/go.work"},
		{"unset -f GOWORK", "/saved/go.work"},
		{"echo plain", "/saved/go.work"},
	} {
		s := session(t, false)
		off := false
		s.EnvFor = func(string, func(string) string) []string {
			if off {
				return []string{"GOWORK=off"}
			}
			return nil
		}
		runOK(t, s, "export GOWORK=/saved/go.work")
		off = true
		s.Run(context.Background(), c.cmd, time.Minute)
		off = false
		if r := runOK(t, s, "echo after:$GOWORK"); strings.TrimSpace(r.Output) != "after:"+c.want {
			t.Errorf("%q: %q, want after:%s", c.cmd, strings.TrimSpace(r.Output), c.want)
		}
	}
}

// TestTimeoutSaysHowLongItWasQuiet: a command killed at its timeout says so, with how long it had printed nothing: most
// of the timeout when it went silent early, little when it printed until the end. One that ends in time says neither.
func TestTimeoutSaysHowLongItWasQuiet(t *testing.T) {
	const limit = 2 * time.Second
	for _, c := range []struct {
		name, cmd       string
		timedOut, quiet bool
	}{
		{"printed, then silent", "echo start; sleep 30", true, true},
		{"never printed", "sleep 30", true, true},
		{"printed to the end", "while true; do echo tick; sleep 0.1; done", true, false},
		{"ended in time", "echo done", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, err := session(t, false).Run(context.Background(), c.cmd, limit)
			if err != nil {
				t.Fatal(err)
			}
			if r.TimedOut != c.timedOut || (2*r.Quiet > limit) != c.quiet {
				t.Errorf("timed out %v, quiet %s of %s: %+v", r.TimedOut, r.Quiet, limit, r.Stopped)
			}
		})
	}
}
