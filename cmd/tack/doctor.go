package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/kensearch"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/tools"
	"github.com/townsendmerino/tack/internal/trust"
	"github.com/townsendmerino/tack/internal/window"
)

// errNA marks a check that does not apply here: it is reported, and is neither a pass nor a failure.
var errNA = errors.New("n/a")

// doctorCheck is one line of `tack doctor`: run returns what it found, an error wrapping errNA when the check does not
// apply, or another error when it fails.
type doctorCheck struct {
	name string
	run  func(context.Context) (string, error)
}

func doctorUsage(w io.Writer) {
	fmt.Fprint(w, `usage: tack doctor [-workspace DIR] [-load] [-cap 2m] [-config FILE]

Check whether tack can work in a workspace: config, halt, daemon, servers, ken, trust, instructions, sandbox and build check.

Flags:
  -workspace DIR    repository to check (default: git root of the current directory)
  -load             start each goinfer-child server and load its model to read goinfer's fit line
  -cap DURATION     maximum time for the build check and ken's index (default 2m0s)
  -config FILE      config file (default ~/.config/tack/config.toml)
`)
}

// doctorCmd is `tack doctor`: whether tack can work in a workspace, one line per check, before a session finds out. It
// reports the config, the halt file, the daemon, each configured server, ken's index, repository trust, instructions,
// the sandbox and the workspace's build check in the sandbox. It changes nothing but ken's index under the workspace
// (as a session's first search would) and loads no model unless -load is given. It exits 0 when no check failed and 1
// when one did.
func doctorCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	cfgPath := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fl.String("workspace", "", "repository to check (default: the git root of the current directory)")
	load := fl.Bool("load", false, "start each goinfer-child server and load its model, to read goinfer's fit line; this takes the machine's memory while it lasts")
	limit := fl.Duration("cap", 2*time.Minute, "the most time the build check and ken's index may each take")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			doctorUsage(stdout)
			return exitOK
		}
		doctorUsage(stderr)
		return exitUsage
	}
	if fl.NArg() != 0 {
		fmt.Fprintf(stderr, "tack doctor: unexpected argument %q (use -workspace DIR)\n", fl.Arg(0))
		doctorUsage(stderr)
		return exitUsage
	}
	ws := *wsFlag
	if ws == "" {
		ws = gitRoot() // the current directory outside a repository, never ""
	}
	ws, err := filepath.Abs(ws) // one absolute root for ken, the sandbox and the build check alike
	if err != nil {
		fmt.Fprintln(stderr, "tack doctor:", err)
		return exitError
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	cfg, path, stateDir, err := daemonConfig(*cfgPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			missingPath, createHint := *cfgPath, "it"
			if missingPath == "" {
				missingPath, _ = config.Path()
				createHint = "~/.config/tack/config.toml"
			} else if abs, aerr := filepath.Abs(missingPath); aerr == nil {
				missingPath = abs
			}
			fallbackState, serr := config.StateDir()
			if serr == nil && missingPath != "" {
				checks := []doctorCheck{{"config", func(context.Context) (string, error) {
					return "", fmt.Errorf("%s not found; run \"tack servers add ...\" or create %s; see README.md", missingPath, createHint)
				}}}
				checks = append(checks, doctorWorkspaceChecks(nil, filepath.Dir(missingPath), fallbackState, ws, *limit)...)
				return runDoctor(ctx, checks, stdout)
			}
		}
		fmt.Fprintf(stdout, "FAIL  config: %v\n", err)
		fmt.Fprintln(stdout, "tack doctor: the config does not load; nothing else was checked")
		return exitError
	}
	checks := []doctorCheck{{"config", func(context.Context) (string, error) {
		return fmt.Sprintf("%s: main server %s", path, cfg.Main), nil
	}}}
	checks = append(checks, doctorChecks(cfg, filepath.Dir(path), stateDir, ws, *load, *limit)...)
	return runDoctor(ctx, checks, stdout)
}

// doctorChecks are every check after the config's, in the order they print.
func doctorChecks(cfg *config.Config, configDir, stateDir, ws string, load bool, limit time.Duration) []doctorCheck {
	checks := []doctorCheck{
		{"halt", func(context.Context) (string, error) {
			h, err := halt.Check(stateDir)
			if err != nil {
				return "", err
			}
			if h != nil {
				return "", fmt.Errorf("tack is halted (%s); tack resume lifts it", halt.Path(stateDir))
			}
			return "not halted", nil
		}},
		{"daemon", func(context.Context) (string, error) { return doctorDaemon(stateDir, cfg.Run.AppliedProfile()) }},
	}
	names := slices.Sorted(maps.Keys(cfg.Servers))
	for _, name := range names {
		checks = append(checks, doctorCheck{"server " + name, func(ctx context.Context) (string, error) {
			if load && cfg.Servers[name].Kind == config.KindChild {
				if why := daemonUp(stateDir); why != "" { // its child may hold the model, and a second load would clash with it
					return "", fmt.Errorf("-load starts no model beside a daemon's: %s; stop it (tack daemon stop) or drop -load", why)
				}
			}
			line, err := models.Probe(ctx, cfg, name, stateDir, load, nil, nil)
			if err != nil {
				return "", err
			}
			s := cfg.Servers[name]
			if strings.Contains(line, "window unknown: it does not report one") {
				if s.Ctx > 0 {
					line = strings.Replace(line, "window unknown: it does not report one", fmt.Sprintf("window %d tokens (from config ctx)", s.Ctx), 1)
				} else {
					line += fmt.Sprintf(" (window fitting and compaction are inactive until ctx is set on [servers.%s])", name)
				}
			}
			return line, nil
		}})
	}
	checks = append(checks, doctorCheck{"ken", func(ctx context.Context) (string, error) { return doctorKen(ctx, cfg.Ken, ws, limit) }})
	checks = append(checks, doctorWorkspaceChecks(cfg, configDir, stateDir, ws, limit)...)
	return checks
}

// doctorWorkspaceChecks are the workspace checks that can run with or without a loaded config.toml.
func doctorWorkspaceChecks(cfg *config.Config, configDir, stateDir, ws string, limit time.Duration) []doctorCheck {
	var read []string
	var declared string
	if cfg != nil {
		read = cfg.Sandbox.Read
		declared = cfg.VerifyBuild(ws)
	}
	nearMiss := verifyNearMiss(cfg, ws)
	edit := editKit(stateDir, configDir, read)
	return []doctorCheck{
		{"trust", func(context.Context) (string, error) { return doctorTrust(ws, stateDir, configDir, read) }},
		{"instructions", func(context.Context) (string, error) { return doctorInstructions(ws, cfg) }},
		{"sandbox", func(ctx context.Context) (string, error) {
			res, err := sandboxRun(ctx, edit, ws, "true", 30*time.Second)
			if err != nil {
				return "", err
			}
			if res.Exit != 0 || res.Stopped != "" {
				return "", fmt.Errorf("a command that does nothing failed in it: exit %d %s%s", res.Exit, res.Stopped, oneLine(res.Output))
			}
			return "a command runs in it", nil
		}},
		{"build check", func(ctx context.Context) (string, error) {
			line, err := doctorBuild(ctx, edit, ws, declared, limit)
			if nearMiss == "" {
				return line, err
			}
			if err != nil {
				if errors.Is(err, errNA) {
					base := strings.TrimSuffix(err.Error(), ": "+errNA.Error())
					return "", fmt.Errorf("%s; %s: %w", base, nearMiss, errNA)
				}
				return "", fmt.Errorf("%w; %s", err, nearMiss)
			}
			return line + "; " + nearMiss, nil
		}},
	}
}

// doctorTrust checks ws's .tack/config.toml against the trust store, verifies linked git worktree trust before the
// build check runs in the sandbox, and surfaces go.work GOWORK=off notes naming the required [sandbox] read root.
func doctorTrust(ws, stateDir, configDir string, read []string) (string, error) {
	st := trust.Open(stateDir)
	repo, digest, rerr := trust.ReadRepo(ws)
	if rerr != nil {
		return "", rerr
	}
	if err := trust.CheckRepo(repo); err != nil {
		return "", err
	}
	if err := perms.CheckExtraEnv(repo.Commands.Env); err != nil {
		return "", fmt.Errorf("%s: %w", trust.ConfigPath, err)
	}
	if _, _, lerr := st.Lookup(ws); lerr != nil {
		return "", lerr
	}
	if _, _, wtNote := linkedWorktreeGit(ws, st, []string{stateDir, configDir}); wtNote != "" {
		if before, ok := strings.CutSuffix(wtNote, " -yes none"); ok {
			wtNote = strings.Replace(before, "run: tack trust ", "run: tack trust -yes none ", 1)
		}
		return "", errors.New(wtNote)
	}
	var notes []string
	chk := st.Check(ws)
	switch {
	case chk.Applied:
		notes = append(notes, trust.ConfigPath+" trusted and applied")
	case chk.Notice != "":
		notes = append(notes, chk.Notice)
	case digest == "" && st.Trusted(ws):
		notes = append(notes, "repository root trusted (no "+trust.ConfigPath+")")
	default:
		notes = append(notes, "no "+trust.ConfigPath)
	}
	var envExtra []string
	if chk.Applied {
		envExtra = chk.Repo.Commands.Env
	}
	if _, gwNote := goWorkEnv(ws, read, perms.InheritedEnv("GOWORK", envExtra)); gwNote != "" {
		notes = append(notes, gwNote)
	}
	return strings.Join(notes, "; "), nil
}

// verifyNearMiss reports an informative note when [[verify]] has no exact match for ws but names an ancestor or
// descendant directory of ws.
func verifyNearMiss(cfg *config.Config, ws string) string {
	if cfg == nil || len(cfg.Verify) == 0 {
		return ""
	}
	root := realPath(ws)
	for _, v := range cfg.Verify {
		if realPath(v.Workspace) == root {
			return ""
		}
	}
	for _, v := range cfg.Verify {
		vw := realPath(v.Workspace)
		if within(vw, root) || within(root, vw) {
			return fmt.Sprintf("note: [[verify]] names %s, not %s ([[verify]] matches exact workspace roots)", vw, root)
		}
	}
	return ""
}

// runDoctor runs the checks in order and prints one line each, then a count; it returns the exit code.
func runDoctor(ctx context.Context, checks []doctorCheck, w io.Writer) int {
	var pass, fail, na int
	for _, c := range checks {
		detail, err := c.run(ctx)
		switch {
		case errors.Is(err, errNA):
			na++
			fmt.Fprintf(w, "n/a   %s: %s\n", c.name, oneLine(strings.TrimSuffix(err.Error(), ": "+errNA.Error())))
		case err != nil:
			fail++
			fmt.Fprintf(w, "FAIL  %s: %s\n", c.name, oneLine(err.Error()))
		default:
			pass++
			fmt.Fprintf(w, "ok    %s: %s\n", c.name, oneLine(detail))
		}
	}
	fmt.Fprintf(w, "tack doctor: %d passed, %d failed, %d n/a\n", pass, fail, na)
	if fail > 0 {
		return exitError
	}
	return exitOK
}

// oneLine is s with its whitespace runs, newlines included, made single spaces, cut to at most 300 bytes at a rune
// boundary.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= 300 {
		return s
	}
	cut := 300
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// fromFirstError is a command's output from its first line that reports something: the "# package" headers go build
// prints before a package's errors and Go's non-fatal Seatbelt telemetry upload-token warning are dropped, so the line
// oneLine keeps is the first real compiler or command error.
func fromFirstError(out string) string {
	var filtered []string
	for l := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if strings.Contains(l, "error acquiring upload token:") {
			continue
		}
		filtered = append(filtered, l)
	}
	for i, l := range filtered {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "# ") {
			return strings.Join(filtered[i:], "\n")
		}
	}
	return out
}

// doctorBuild runs ws's build check (tools.BuildCheck: the [[verify]] build declared for it, else Go's build; never its tests) in the
// sandbox within limit. A failure says whether it is the environment's (shell.EnvironmentFailure), a command that ran
// to the cap, or the code's.
func doctorBuild(ctx context.Context, edit func(string, sandbox.Target) (core.EditKit, error), ws, declared string, limit time.Duration) (string, error) {
	cmd := tools.BuildCheck(ws, declared)
	if cmd == "" {
		return "", fmt.Errorf("tack knows no build check for %s (declare one as build in [[verify]]): %w", ws, errNA)
	}
	start := time.Now()
	res, err := sandboxRun(ctx, edit, ws, cmd, limit)
	out := fromFirstError(res.Output)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", cmd, err)
	case res.Exit == 0 && res.Stopped == "":
		return fmt.Sprintf("%s passed in the sandbox in %s", cmd, time.Since(start).Round(100*time.Millisecond)), nil
	}
	if why := shell.EnvironmentFailure(res); why != "" {
		return "", fmt.Errorf("%s: the environment: %s: %s", cmd, why, out)
	}
	if res.Stopped != "" {
		return "", fmt.Errorf("%s did not finish within %s (-cap): %s", cmd, limit, out)
	}
	return "", fmt.Errorf("%s: the workspace does not build (exit %d): %s", cmd, res.Exit, out)
}

// doctorDaemon reports the daemon without starting one. None running is fine: a client starts it when it needs one.
func doctorDaemon(stateDir, profile string) (string, error) {
	if err := daemon.CheckSocketPath(daemon.SocketPath(stateDir)); err != nil { // connect would say only "invalid argument"
		return "", err
	}
	c, err := daemon.Dial(stateDir, cliClient, nil, 0)
	if errors.Is(err, daemon.ErrNotRunning) {
		switch h, held := lockHolder(stateDir); {
		case h.PID != 0:
			return "", errors.New(holderLine(h))
		case held:
			return "", errors.New("a daemon holds the lock but does not serve; is one starting?")
		}
		return notRunningLine(profile), nil
	}
	if err != nil {
		return "", err
	}
	defer c.Close()
	var st proto.DaemonStatusResult
	if err := c.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err != nil {
		return "", err
	}
	if c.Warning != "" {
		return "", errors.New(c.Warning)
	}
	return daemonStatusLine(st)
}

// daemonStatusLine is the doctor's daemon line from its status: a failure when it is halted, shutting down, or running
// with an older config than the file's.
func daemonStatusLine(st proto.DaemonStatusResult) (string, error) {
	line := fmt.Sprintf("%s (protocol %d), pid %d, %d sessions", st.Version, st.Protocol, st.PID, st.Sessions)
	if st.Profile != "" {
		line += ", profile " + st.Profile
	}
	var wrong []string
	if st.Halted || st.Draining {
		wrong = append(wrong, fmt.Sprintf("halted %v, shutting down %v", st.Halted, st.Draining))
	}
	if st.ConfigStale {
		wrong = append(wrong, "daemon running with an older config: the config file changed since it started; restart it: tack daemon stop")
	}
	if len(wrong) > 0 {
		return "", fmt.Errorf("%s; %s", line, strings.Join(wrong, "; "))
	}
	return line, nil
}

// doctorInstructions reports the workspace's instruction file (AGENTS.md, CLAUDE.md or CONTEXT.md) and its approximate
// token size against the instruction budget for the main server's configured window (or loop.DesignWindow when unset).
// Invisible or bidirectional characters fail the check.
func doctorInstructions(ws string, cfg *config.Config) (string, error) {
	if cfg != nil && cfg.Run.NoInstructions {
		return "", fmt.Errorf("disabled by [run] no_instructions: %w", errNA)
	}
	name, content, notice := core.ReadInstructionFile(ws)
	if name == "" {
		return "", fmt.Errorf("no AGENTS.md, CLAUDE.md or CONTEXT.md in %s: %w", ws, errNA)
	}
	if notice != "" {
		return "", errors.New(notice)
	}
	win := loop.DesignWindow
	if cfg != nil {
		if srv, ok := cfg.Servers[cfg.Main]; ok && srv.Ctx > 0 {
			win = srv.Ctx
		}
	}
	tokens := window.SectionTokens(content)
	budget := window.NewBudget(win).Limit
	if tokens <= budget {
		return fmt.Sprintf("%s: ~%d tokens (fits %d%% budget of ~%d for %d window)", name, tokens, window.SectionShare, budget, win), nil
	}
	mode := "section"
	if cfg != nil && cfg.Run.InstructionsHead {
		mode = "head"
	}
	return fmt.Sprintf("%s: ~%d tokens (over %d%% budget of ~%d for %d window; loaded in %s mode)", name, tokens, window.SectionShare, budget, win, mode), nil
}

// doctorKen opens ken's index over ws as a session does, within limit. Without [ken] the search and symbol tools are off,
// which is a choice, not a failure.
func doctorKen(ctx context.Context, k *config.Ken, ws string, limit time.Duration) (string, error) {
	if k == nil {
		return "", fmt.Errorf("no [ken] in the config: the search and symbol tools are off: %w", errNA)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	start := time.Now()
	s, err := kensearch.Open(ctx, ws, kensearch.Options{Mode: k.Mode, ModelDir: k.ModelDir,
		DenseRetriever: k.DenseRetriever, Snapshot: true})
	if err != nil {
		if k.Mode != "bm25" {
			return "", fmt.Errorf("cannot load embedding weights from %s (or set mode = \"bm25\" in [ken] to run without embedding weights): %w", k.ModelDir, err)
		}
		return "", err
	}
	defer s.Close()
	return fmt.Sprintf("%s over %s: %d chunks in %s", k.Mode, ws, s.Chunks(), time.Since(start).Round(100*time.Millisecond)), nil
}

// daemonUp says why a daemon counts as up for -load, or "" when none is: one serving, or one holding the lock while it
// starts or drains.
func daemonUp(stateDir string) string {
	if c, err := daemon.Dial(stateDir, cliClient, nil, 0); err == nil {
		c.Close()
		return "a daemon is running"
	}
	if h, held := lockHolder(stateDir); held {
		if h.PID != 0 {
			return holderLine(h)
		}
		return "a daemon holds the lock"
	}
	return ""
}

// notRunningLine is the doctor's daemon line with no daemon: the profile one started now would apply, from this config,
// when there is one to name.
func notRunningLine(profile string) string {
	line := "not running; a client starts it when it needs one"
	if profile != "" {
		line += ", with profile " + profile
	}
	return line
}
