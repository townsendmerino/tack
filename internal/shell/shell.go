// Package shell is tack's own shell (DESIGN §6.6, "What is approved is what runs"). One command line is parsed and run
// by mvdan.cc/sh's interpreter in a child process, `tack shell`, so that the sandbox can confine it (P1 step 2c) and a
// timeout or cancel can kill everything it started: its process group, and anything that left the group, found by its
// sandbox (Session.Sweep).
//
// The child checks again, at the moment it happens, every program the interpreter executes and every file a
// redirection opens, against what was approved: the programs approval saw, plus rules when commands run inside the
// sandbox. A program, a run-program flag (go test -exec) or a redirection that approval did not see stops the whole
// command. That check covers the shell's own redirections only; where the programs write is the sandbox's to enforce.
//
// The working directory and exported variables carry from one command to the next; aliases and functions do not.
package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/sandbox"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// State is what carries from one command to the next: the working directory and the exported variables set by
// earlier commands.
type State struct {
	Dir string            `json:"dir"`
	Env map[string]string `json:"env,omitempty"`
}

// request is what the session sends the child on stdin.
type request struct {
	Command     string         `json:"command"`
	State       State          `json:"state"`
	EnvAfter    []string       `json:"env_after,omitempty"` // NAME=value for this command, over State.Env; never saved in it
	Root        string         `json:"root"`
	Approved    []string       `json:"approved"`    // programs approval saw, absolute and resolved
	RunFlags    []string       `json:"run_flags"`   // "<program> <flag>" for run-program flags approval saw literally
	Scope       perms.Approval `json:"scope"`       // what a user's yes to this command covers
	Rules       []string       `json:"rules"`       // the engine's rules, as written
	Path        string         `json:"path"`        // the PATH the engine resolves rules on
	Sandboxed   bool           `json:"sandboxed"`   // rules allow a program approval did not see only inside the sandbox
	Snapshotted bool           `json:"snapshotted"` // a snapshot of the tree was taken for this command (perms.Engine.Snapshotted)
	Staged      bool           `json:"staged"`      // the index differs from HEAD (perms.Engine.Staged)
	ApprovedBy  string         `json:"approved_by"` // perms.ByUser, ByRule or ByMode: who allowed the command
}

// reply is what the child writes to fd 3 when the command ends.
type reply struct {
	State   State    `json:"state"`
	Exit    int      `json:"exit"`
	Stopped string   `json:"stopped,omitempty"`
	Ran     []Ran    `json:"ran,omitempty"`
	Wrote   []string `json:"wrote,omitempty"`
}

// Ran is one program a command line actually ran: where, with what it expanded to, and how it ended (-1 for no exit
// status). Builtins aren't in it, since they run in the shell. What a branch skipped or the run-time check stopped isn't
// either. Only the first maxRan are kept, each argument to maxRanArg bytes, since a record is for reading what ran, not a
// transcript of it.
type Ran struct {
	Dir  string   `json:"dir"`
	Args []string `json:"args"`
	Exit int      `json:"exit"`
}

const (
	maxRan    = 256
	maxRanArg = 4096
)

// Result is one command's outcome. Stopped says why the run-time check stopped it, or is empty.
type Result struct {
	Output  string
	Exit    int
	Stopped string
	Ran     []Ran    // the programs that ran
	Wrote   []string // the files the shell's redirections opened for writing, absolute; the first maxRan
	// TimedOut says the command was killed at its timeout, and Quiet is how long it had then printed nothing: since its
	// last output, or since it started.
	TimedOut bool
	Quiet    time.Duration
}

// maxOutput caps what a command's output keeps in memory; the loop truncates further for the model and stores the
// rest as a blob.
const maxOutput = 4 << 20

// Session is one session's shell. It is safe for concurrent use, though the loop runs one command at a time.
type Session struct {
	// Exe and Args start the child: tack's own binary and "shell".
	Exe  string
	Args []string
	// Engine supplies the analysis, the rules and whether commands run inside the sandbox.
	Engine *perms.Engine
	// Wrap puts the child inside the sandbox with the session's mark, group, and the command's own, mark
	// (internal/sandbox.Wrap with Config.Group and Config.Mark, on macOS). Group is the session's sweep target, made
	// with sandbox.NewMark when the session begins; halt sweeps it. Sweep kills what is still inside the sandbox for a
	// target (internal/sandbox.Sweep): when Run kills a command it sweeps the command's mark from when the command
	// started, so a process that left the process group (setsid, setpgid) dies with it. Env adds what the sandbox
	// expects: tack's own GOCACHE and the session's TMPDIR. Engine.Sandboxed must be true exactly when Wrap is set, and
	// Wrap needs Sweep and Group.
	Wrap  func(cmd *exec.Cmd, group, mark string) *exec.Cmd
	Sweep func(sandbox.Target) (sandbox.Report, error)
	Group sandbox.Target
	Env   []string
	// EnvFor, when set, sets environment for one command, given the directory it starts in (the session's current
	// directory) and getenv, the value of a name as the command would see it without EnvFor: an earlier command's
	// export, else the command environment. Its NAME=value pairs win over both, for that command alone; they are not
	// carried to the next. It is cmd/tack's GOWORK decision, which depends on both as Go's own go.work lookup does.
	EnvFor func(dir string, getenv func(name string) string) []string

	mu    sync.Mutex
	state State
}

// Run runs one command line that the permission engine has already allowed, with its run-time check, killing its
// process group when ctx ends or timeout passes.
func (s *Session) Run(ctx context.Context, command string, timeout time.Duration) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before, scanned := nestedGits(s.Engine.Root)
	res, err := s.run(ctx, command, timeout)
	// Whatever ended the command, a repository it made inside the workspace is reported (gitwatch.go); nothing is removed.
	if !scanned {
		res.Output += "\n[tack did not check this command for a repository it made inside the workspace: the tree is too large]\n"
	} else if added := newGits(s.Engine.Root, before); len(added) > 0 {
		res.Output += "\n[tack found a .git this command added inside the workspace, which the sandbox should have refused: " + strings.Join(added, ", ") + "]\n"
	}
	return res, err
}

func (s *Session) run(ctx context.Context, command string, timeout time.Duration) (Result, error) {
	if s.Engine.Sandboxed != (s.Wrap != nil) { // the engine's rules trust the sandbox: never without one
		return Result{}, fmt.Errorf("shell: the engine says sandboxed=%v, but the shell %s sandbox", s.Engine.Sandboxed,
			map[bool]string{true: "has a", false: "has no"}[s.Wrap != nil])
	}
	if s.Wrap != nil && (s.Sweep == nil || s.Group.Mark == "" || s.Group.Since.IsZero()) {
		return Result{}, errors.New("shell: a sandboxed shell needs Sweep and a Group, or a cancel or halt would miss detached processes")
	}
	if s.state.Dir == "" {
		s.state.Dir = s.Engine.Root
	}
	req := request{Command: command, State: s.state, Root: s.Engine.Root, Path: s.Engine.Path, Sandboxed: s.Engine.Sandboxed, Snapshotted: s.Engine.Snapshotted, Staged: s.Engine.Staged,
		ApprovedBy: ApprovedBy(ctx)}
	for _, c := range s.Engine.Analyze(command) {
		if c.Program == "" {
			continue
		}
		req.Approved = append(req.Approved, c.Program)
		for i, a := range c.Args {
			if c.Literal[i] && perms.RunFlag(c.Program, a) != "" {
				req.RunFlags = append(req.RunFlags, c.Program+" "+perms.RunFlag(c.Program, a))
			}
		}
	}
	// The child, and so every command, starts with the short environment (perms.CommandEnv), not tack's; s.Env is tack's own
	// additions for the sandbox.
	env := append(perms.CommandEnv(os.Environ(), s.Engine.EnvExtra), s.Env...)
	if s.Engine.Sandboxed {
		env = perms.SandboxCacheEnv(env)
	}
	if s.EnvFor != nil {
		req.EnvAfter = s.EnvFor(s.state.Dir, func(name string) string {
			if v, ok := s.state.Env[name]; ok {
				return v
			}
			v := ""
			for _, kv := range env { // the last wins, as in the child
				if n, val, ok := strings.Cut(kv, "="); ok && n == name {
					v = val
				}
			}
			return v
		})
	}
	req.Scope = s.Engine.ApprovalFor(command)
	for _, r := range s.Engine.Rules {
		req.Rules = append(req.Rules, r.String())
	}
	in, err := json.Marshal(req)
	if err != nil {
		return Result{}, err
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		return Result{}, err
	}
	defer rd.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.Command(s.Exe, s.Args...)
	cmd.Stdin = bytes.NewReader(in)
	out := &capped{max: maxOutput}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.ExtraFiles = []*os.File{wr}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = env
	target := sandbox.Target{Mark: sandbox.NewMark("c"), Since: time.Now()} // before the child exists
	if s.Wrap != nil {
		cmd = s.Wrap(cmd, s.Group.Mark, target.Mark)
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		wr.Close()
		return Result{}, fmt.Errorf("shell: starting the child: %w", err)
	}
	wr.Close()
	done := make(chan struct{})
	killed := make(chan string, 1) // what the kill adds to Stopped
	var quiet time.Duration        // set before killed is sent on, when ctx ends
	go func() {
		select {
		case <-ctx.Done():
			quiet = time.Since(out.lastWrite(started))          // before the kill: what it flushes dying is not the command talking
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // the whole process group
			note := ""
			if s.Sweep != nil {
				// A detached process may hold the reply pipe or the output open, so this sweep is also what lets the
				// reads below finish.
				switch r, err := s.Sweep(target); {
				case err != nil:
					note = "; killing what it left running failed: " + err.Error()
				case r.Refused != "":
					note = "; killing what it left running was refused: " + r.Refused
				case r.Killed > 0:
					note = fmt.Sprintf("; %d process(es) it had detached from its process group were killed too", r.Killed)
				}
			}
			killed <- note
		case <-done:
			killed <- ""
		}
	}()
	b, _ := io.ReadAll(rd)
	werr := cmd.Wait()
	close(done)
	note := <-killed
	res := Result{Output: out.String()}
	var rep reply
	if err := json.Unmarshal(b, &rep); err != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			res.Stopped = fmt.Sprintf("the command ran past its timeout (%s) and was killed", timeout) + note
			res.TimedOut, res.Quiet = true, quiet
		case ctx.Err() != nil:
			res.Stopped = "the command was cancelled and killed" + note
		default:
			return res, fmt.Errorf("shell: the child ended without a reply: %v%s", werr, lastWords(res.Output))
		}
		res.Exit = -1
		return res, nil
	}
	s.state = rep.State
	s.Engine.SessionEnv = maps.Clone(rep.State.Env) // approval sees what later commands inherit
	s.Engine.SessionDir = rep.State.Dir             // and where they start
	res.Exit, res.Stopped, res.Ran, res.Wrote = rep.Exit, rep.Stopped, rep.Ran, rep.Wrote
	if out.dropped > 0 {
		res.Output += fmt.Sprintf("\n[… %d more bytes of output were not kept …]\n", out.dropped)
	}
	return res, nil
}

// lastWords is what a child that ended without a reply said, for the error: the line Go's runtime ends a crashed process
// with, or else the output's last line. It is "" for a child that said nothing.
func lastWords(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	said := lines[len(lines)-1]
	for _, l := range lines {
		if strings.HasPrefix(l, "fatal error: ") || strings.HasPrefix(l, "panic: ") {
			said = l
		}
	}
	if said == "" {
		return ""
	}
	return ": " + said[:min(len(said), 300)]
}

// capped keeps the first max bytes written to it and counts the rest.
type capped struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	max     int
	dropped int
	wrote   time.Time // when output last arrived, kept or not
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	keep := min(len(p), max(c.max-c.buf.Len(), 0))
	c.buf.Write(p[:keep])
	c.dropped += len(p) - keep
	if len(p) > 0 {
		c.wrote = time.Now()
	}
	return len(p), nil
}

// lastWrite is when output last arrived, or since when none ever did.
func (c *capped) lastWrite(since time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wrote.IsZero() {
		return since
	}
	return c.wrote
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// Child is `tack shell`: it reads a request from stdin, runs the command with the run-time check, writing the command's
// output to out, and writes its reply to replyTo (fd 3). It returns the process exit code.
func Child(stdin io.Reader, out io.Writer, replyTo io.Writer) int {
	var req request
	if err := json.NewDecoder(stdin).Decode(&req); err != nil {
		fmt.Fprintln(out, "tack shell: bad request:", err)
		return 2
	}
	rep := run(req, out)
	if err := json.NewEncoder(replyTo).Encode(rep); err != nil {
		return 2
	}
	return 0
}

func run(req request, out io.Writer) reply {
	rep := reply{State: req.State}
	file, err := syntax.NewParser().Parse(strings.NewReader(req.Command), "")
	if err != nil {
		fmt.Fprintln(out, "tack shell:", err)
		rep.Exit = 2
		return rep
	}
	ck := newChecker(req)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ck.cancel = cancel
	env := os.Environ()
	for k, v := range req.State.Env {
		env = append(env, k+"="+v)
	}
	env = append(env, req.EnvAfter...)
	r, err := interp.New(
		interp.Dir(req.State.Dir),
		interp.Env(expand.ListEnviron(env...)),
		interp.StdIO(nil, out, out),
		interp.ExecHandlers(ck.exec, ck.record),
		interp.OpenHandler(ck.open),
	)
	if err != nil {
		fmt.Fprintln(out, "tack shell:", err)
		rep.Exit = 2
		return rep
	}
	err = r.Run(ctx, file)
	ck.mu.Lock()
	rep.Ran, rep.Wrote = ck.ran, ck.wrote
	stopped := ck.stopped
	ck.mu.Unlock()
	var st interp.ExitStatus
	switch {
	case stopped != "":
		rep.Stopped, rep.Exit = stopped, 126
	case errors.As(err, &st):
		rep.Exit = int(st)
	case err != nil:
		fmt.Fprintln(out, "tack shell:", err)
		rep.Exit = 1
	}
	rep.State.Dir = r.Dir
	if perms.Outside(req.Root, r.Dir) { // a session's shell starts inside the repository each time
		rep.State.Dir = req.Root
		fmt.Fprintln(out, "tack shell: the working directory left the repository; the next command starts at its root")
	}
	rep.State.Env = map[string]string{}
	maps.Copy(rep.State.Env, req.State.Env)
	names := make([]string, 0, len(r.Vars))
	for k := range r.Vars {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		switch v := r.Vars[k]; {
		case !v.IsSet(): // unset carries too, or an export could never be undone
			delete(rep.State.Env, k)
		case v.Exported && v.Kind == expand.String:
			rep.State.Env[k] = v.Str
		}
	}
	for _, kv := range req.EnvAfter { // this command's alone: what it did not change itself goes back to what was saved
		k, val, _ := strings.Cut(kv, "=")
		if assigns(file, k) { // the command set it itself (export GOWORK=off): keep what it set, even the same value
			continue
		}
		if rep.State.Env == nil {
			rep.State.Env = map[string]string{}
		}
		if v := r.Vars[k]; v.IsSet() && v.Kind == expand.String && v.Str == val {
			if old, ok := req.State.Env[k]; ok {
				rep.State.Env[k] = old
			} else {
				delete(rep.State.Env, k)
			}
		}
	}
	return rep
}

// assigns reports whether the command assigns name for the rest of the session shell: an export, declare or bare
// NAME=value that runs there whatever happens, so its value is the command's own and lasts. It follows what always
// runs in the session shell: the file's statements in order, a { } block, the left side of && and ||, and the body of
// a function the file declares and then calls that way. It does not count an assignment in a subshell, a pipeline or
// a background job (which do not touch the session shell), behind a condition (the right of && or ||, an if, a loop,
// a case), in a function the command does not call, or a valueless export (which keeps the value it found, here the
// override's). An assignment prefixing a command that runs (NAME=value cmd) lasts only for it and does not count.
// One it does not count that did run and set the override's own value is put back to the saved value: the override is
// for one command, so erring that way never lets it leak into the next. An unset needs no count: a variable the command
// unset is gone after it, and stays gone (Run's copy of the session's variables).
func assigns(f *syntax.File, name string) bool {
	funcs := map[string]*syntax.Stmt{}
	called := map[string]bool{}
	var stmts func([]*syntax.Stmt) bool
	var stmt func(*syntax.Stmt) bool
	stmt = func(s *syntax.Stmt) bool {
		if s == nil || s.Background || s.Coprocess {
			return false
		}
		switch x := s.Cmd.(type) {
		case *syntax.DeclClause:
			if v := x.Variant.Value; v == "local" || v == "nameref" { // local lasts only for its function
				return false
			}
			for _, a := range x.Args {
				if a.Name != nil && a.Name.Value == name && !a.Naked {
					return true
				}
			}
		case *syntax.CallExpr:
			if len(x.Args) == 0 {
				return slices.ContainsFunc(x.Assigns, func(a *syntax.Assign) bool { return a.Name != nil && a.Name.Value == name })
			}
			if fn := x.Args[0].Lit(); funcs[fn] != nil && !called[fn] {
				called[fn] = true // a recursive function is followed once
				return stmt(funcs[fn])
			}
		case *syntax.Block:
			return stmts(x.Stmts)
		case *syntax.BinaryCmd:
			if x.Op == syntax.AndStmt || x.Op == syntax.OrStmt {
				return stmt(x.X) // the right side runs only on the left's outcome
			}
		case *syntax.FuncDecl:
			funcs[x.Name.Value] = x.Body
		}
		return false
	}
	stmts = func(ss []*syntax.Stmt) bool {
		return slices.ContainsFunc(ss, stmt)
	}
	return stmts(f.Stmts)
}

// checker is the child's run-time check.
type checker struct {
	req      request
	engine   *perms.Engine
	approved map[string]bool
	runFlags map[string]bool
	cancel   func()

	mu      sync.Mutex     // guards what follows: pipeline stages and background jobs run concurrently
	runs    map[string]int // how many times each text has run (perms.Approval.CoversAt)
	stopped string
	ran     []Ran
	wrote   []string
}

func newChecker(req request) *checker {
	ck := &checker{req: req, approved: map[string]bool{}, runFlags: map[string]bool{}, runs: map[string]int{},
		engine: &perms.Engine{Root: req.Root, Path: req.Path, Sandboxed: req.Sandboxed, Snapshotted: req.Snapshotted, Staged: req.Staged}}
	for _, p := range req.Approved {
		ck.approved[p] = true
	}
	for _, f := range req.RunFlags {
		ck.runFlags[f] = true
	}
	for _, s := range req.Rules {
		if r, err := perms.ParseRule(s); err == nil {
			ck.engine.Rules = append(ck.engine.Rules, r)
		}
	}
	return ck
}

// stop ends the whole command line: the message is the reason, and the interpreter's context is cancelled.
func (ck *checker) stop(format string, args ...any) error {
	ck.mu.Lock()
	if ck.stopped == "" {
		ck.stopped = fmt.Sprintf(format, args...)
	}
	ck.mu.Unlock()
	ck.cancel()
	return interp.ExitStatus(126)
}

// everyMode stops the command for a reason that asks in every mode (perms.AlwaysAsks, PathAsks). It is the second layer, behind
// the parse. A user's yes covers what it asked about (covered, perms.Approval), and nothing else. It returns the stop's error, or
// nil.
func (ck *checker) everyMode(why []string, ran string, covered bool) error {
	for _, w := range why {
		if ck.byUser() && covered {
			continue
		}
		return ck.stop("%s; it asks in every mode, and nothing approved it (%s)", w, ran)
	}
	return nil
}

func (ck *checker) byUser() bool { return ck.req.ApprovedBy == perms.ByUser }

// record notes a program that ck.exec let through, once it has ended.
func (ck *checker) record(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(ctx context.Context, args []string) error {
		err := next(ctx, args)
		exit := 0
		var st interp.ExitStatus
		switch {
		case errors.As(err, &st):
			exit = int(st)
		case err != nil:
			exit = -1
		}
		ck.mu.Lock()
		defer ck.mu.Unlock()
		if len(ck.ran) < maxRan {
			kept := make([]string, len(args))
			for i, a := range args {
				kept[i] = a[:min(len(a), maxRanArg)]
			}
			ck.ran = append(ck.ran, Ran{Dir: interp.HandlerCtx(ctx).Dir, Args: kept, Exit: exit})
		}
		return err
	}
}

// exec checks a program as the interpreter is about to run it, after expansion.
func (ck *checker) exec(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(ctx context.Context, args []string) error {
		hc := interp.HandlerCtx(ctx)
		path, err := interp.LookPathDir(hc.Dir, hc.Env, args[0])
		if err != nil {
			return next(ctx, args) // not found: the interpreter reports it, and nothing runs
		}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		expanded := perms.Simple{Program: path, Name: args[0], Args: args[1:], Literal: make([]bool, len(args)-1)}
		for i := range expanded.Literal {
			expanded.Literal[i] = true // expanded already: these are the real arguments
		}
		why := ck.engine.AlwaysAsks(expanded, hc.Dir)
		if hc.Stdin != nil { // something is fed to it: the parse read the pipe, and this holds if it didn't
			if r := ck.engine.ShellFed(args, hc.Dir); r != "" {
				if err := ck.everyMode([]string{r}, strings.Join(args, " "), ck.req.Scope.CoversFed(args)); err != nil {
					return err
				}
			}
		}
		// Whatever the program, since it may be the one that runs git: env, or a shell.
		ran := strings.Join(args, " ")
		for _, name := range []string{"HUSKY", "HUSKY_SKIP_HOOKS"} {
			if v := hc.Env.Get(name).String(); v != os.Getenv(name) {
				if r := perms.HooksOff(name, v); r != "" {
					if err := ck.everyMode([]string{r}, ran, ck.req.Scope.CoversVar(name)); err != nil {
						return err
					}
				}
			}
		}
		text := strings.Join(args, "\x00")
		ck.mu.Lock()
		n := ck.runs[text] // read and counted as one step: no two runs of a text are the same run
		ck.runs[text]++
		ck.mu.Unlock()
		covered := ck.byUser() && ck.req.Scope.CoversAt(args, n)
		if err := ck.everyMode(why, ran, covered); err != nil {
			return err
		}
		if ck.req.ApprovedBy == perms.ByMode && ck.req.Sandboxed { // auto mode, inside the sandbox: the sandbox is the boundary
			return next(ctx, args)
		}
		for _, a := range args[1:] {
			if f := perms.RunFlag(path, a); f != "" && !ck.runFlags[path+" "+f] && !(ck.byUser() && ck.req.Scope.ShowsIn(args, a)) {
				return ck.stop("%s %s runs another program, and approval did not see it (the command expanded to: %s)",
					filepath.Base(path), f, strings.Join(args, " "))
			}
		}
		// A command a rule approved runs only as the allowlist for its program accepts, as it expanded here: what approval saw as a
		// rule's command and what runs are held to the same list. A command the user approved is what he saw.
		if ck.req.ApprovedBy == perms.ByRule {
			if r := perms.UnsafeInvocation(path, args[1:]); r != "" {
				return ck.stop("%s (the command expanded to: %s)", r, strings.Join(args, " "))
			}
			if filepath.Base(path) == "env" {
				if r := perms.EnvInvocationUnsafe(args[1:]); r != "" {
					return ck.stop("%s (the command expanded to: %s)", r, strings.Join(args, " "))
				}
			}
			if perms.EnvSensitive(path) {
				if v := ruleEnvChanged(hc.Env); v != "" {
					return ck.stop("%s would run with %s, which a rule does not cover", filepath.Base(path), v)
				}
			}
			if filepath.Base(path) == "go" {
				if r := perms.GoOutputEscapes(ck.req.Root, hc.Dir, args[1:]); r != "" {
					return ck.stop("%s (the command expanded to: %s)", r, strings.Join(args, " "))
				}
			}
			if filepath.Base(path) == "git" {
				// The probe runs this binary, so it runs only one approval saw (as the check below requires of any program).
				if !ck.approved[path] && !ck.engine.Covers(expanded) {
					return ck.stop("%s was not approved: it appeared only when the command ran (%s)", path, strings.Join(args, " "))
				}
				if !perms.GitFindsOwnersRepo(path, hc.Dir, ck.req.Root) {
					return ck.stop("git would not use this workspace's own repository here, which a rule does not cover")
				}
			}
		}
		// The parse told the user it couldn't see what this runs, and they approved it: what it became is what they approved, so the
		// checks below, of what approval saw, don't apply. The check above does, whatever they approved.
		if covered {
			return next(ctx, args)
		}
		if !ck.approved[path] && !(ck.byUser() && ck.req.Scope.Saw(args)) { // a program that didn't exist yet when the parse read it
			if !ck.engine.Covers(expanded) {
				return ck.stop("%s was not approved: it appeared only when the command ran (%s)",
					path, strings.Join(args, " "))
			}
		}
		// A program runs with the variables that change what programs run (perms.ChangesPrograms) as approved: as in
		// tack's own environment, unless the user approved this command and saw this program in it.
		if !(ck.req.ApprovedBy == perms.ByUser && ck.approved[path]) {
			if changed := changedEnv(hc.Env); changed != "" {
				return ck.stop("%s would run with %s, which approval did not see; a variable that changes what "+
					"programs run is approved only by the user, for the command that sets it", filepath.Base(path), changed)
			}
		}
		return next(ctx, args)
	}
}

// open checks a file the shell itself opens for a redirection: writes must stay inside the repository, and the
// secrets deny-list is never read. Programs' own file access is the sandbox's to enforce.
func (ck *checker) open(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	hc := interp.HandlerCtx(ctx)
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(hc.Dir, p)
	}
	write := flag&(os.O_WRONLY|os.O_RDWR|os.O_APPEND|os.O_CREATE|os.O_TRUNC) != 0
	if write && p != "/dev/null" {
		if err := ck.everyMode(ck.engine.PathAsks(p), "a redirection to "+path, ck.req.Scope.CoversRedirect(path, filepath.Clean(p))); err != nil {
			return nil, err
		}
	}
	switch {
	case p == "/dev/null":
	case write && perms.Outside(ck.req.Root, p):
		return nil, ck.stop("a redirection writes outside the repository: %s (this checks the shell's redirections "+
			"only; the sandbox enforces where programs write)", path)
	case perms.IsSecret(p):
		return nil, ck.stop("a redirection opens %s, which is on the secrets deny-list", path)
	}
	f, err := interp.DefaultOpenHandler()(ctx, path, flag, perm)
	if err == nil && write && p != "/dev/null" {
		ck.mu.Lock()
		if len(ck.wrote) < maxRan {
			ck.wrote = append(ck.wrote, p)
		}
		ck.mu.Unlock()
	}
	return f, err
}

// changedEnv returns, as NAME=value, the first exported variable that changes what programs run and differs from
// tack's own environment (the child's, which it inherits from the daemon), or "".
func changedEnv(env expand.Environ) string {
	var out string
	env.Each(func(name string, vr expand.Variable) bool {
		if vr.Exported && vr.Kind == expand.String && perms.ChangesPrograms(name) && vr.Str != os.Getenv(name) {
			out = name + "=" + vr.Str
			return false
		}
		return true
	})
	return out
}

// ruleEnvChanged returns, as NAME=value, the first exported variable outside perms.RuleEnvOK that differs from tack's own environment,
// or "": what go or git run with under a rule is tack's environment plus the variables that choose a target.
func ruleEnvChanged(env expand.Environ) string {
	var out string
	env.Each(func(name string, vr expand.Variable) bool {
		if vr.Exported && vr.Kind == expand.String && !perms.RuleEnvOK(name) && vr.Str != os.Getenv(name) {
			out = name + "=" + vr.Str
			return false
		}
		return true
	})
	return out
}

type approvalKey struct{}

// WithApproval tells Run who allowed the command: perms.ByUser, perms.ByRule or perms.ByMode. Without it Run treats
// the command as allowed by a rule, the strictest.
func WithApproval(ctx context.Context, by string) context.Context {
	return context.WithValue(ctx, approvalKey{}, by)
}

// ApprovedBy is who allowed the call ctx carries (WithApproval): perms.ByRule when it says nothing, the strictest.
func ApprovedBy(ctx context.Context) string {
	if by, ok := ctx.Value(approvalKey{}).(string); ok && by != "" {
		return by
	}
	return perms.ByRule
}
