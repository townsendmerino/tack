package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/kensearch"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/shell"
)

// errNA marks a check that does not apply here: it is reported, and is neither a pass nor a failure.
var errNA = errors.New("n/a")

// doctorCheck is one line of `tack doctor`: run returns what it found, an error wrapping errNA when the check does not
// apply, or another error when it fails.
type doctorCheck struct {
	name string
	run  func(context.Context) (string, error)
}

// doctorCmd is `tack doctor`: whether tack can work in a workspace, one line per check, before a session finds out. It
// reports the config, the halt file, the daemon, each configured server, ken's index, the sandbox and the workspace's
// build check in the sandbox. It changes nothing but ken's index under the workspace (as a session's first search
// would) and loads no model unless -load is given. It exits 0 when no check failed and 1 when one did.
func doctorCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fs.String("workspace", "", "repository to check (default: the git root of the current directory)")
	load := fs.Bool("load", false, "start each goinfer-child server and load its model, to read goinfer's fit line; this takes the machine's memory while it lasts")
	limit := fs.Duration("cap", 2*time.Minute, "the most time the build check and ken's index may each take")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	ws := *wsFlag
	if ws == "" {
		ws = gitRoot()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	cfg, path, stateDir, err := loadConfig(*cfgPath)
	if err != nil {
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
		{"daemon", func(context.Context) (string, error) { return doctorDaemon(stateDir) }},
	}
	names := slices.Sorted(maps.Keys(cfg.Servers))
	for _, name := range names {
		checks = append(checks, doctorCheck{"server " + name, func(ctx context.Context) (string, error) {
			if !load { // a model load may take minutes; an interrupt still stops it
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
			}
			return models.Probe(ctx, cfg, name, stateDir, load, nil)
		}})
	}
	edit := editKit(stateDir, configDir, cfg.Sandbox.Read)
	checks = append(checks,
		doctorCheck{"ken", func(ctx context.Context) (string, error) { return doctorKen(ctx, cfg.Ken, ws, limit) }},
		doctorCheck{"sandbox", func(ctx context.Context) (string, error) {
			res, err := sandboxRun(ctx, edit, ws, "true", 30*time.Second)
			if err != nil {
				return "", err
			}
			if res.Exit != 0 || res.Stopped != "" {
				return "", fmt.Errorf("a command that does nothing failed in it: exit %d %s%s", res.Exit, res.Stopped, oneLine(res.Output))
			}
			return "a command runs in it", nil
		}},
		doctorCheck{"build check", func(ctx context.Context) (string, error) { return doctorBuild(ctx, edit, ws, limit) }},
	)
	return checks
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

// oneLine is s with its whitespace runs, newlines included, made single spaces, cut at 300 bytes.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// doctorDaemon reports the daemon without starting one. None running is fine: a client starts it when it needs one.
func doctorDaemon(stateDir string) (string, error) {
	c, err := daemon.Dial(stateDir, cliClient, nil, 0)
	if errors.Is(err, daemon.ErrNotRunning) {
		switch h, held := lockHolder(stateDir); {
		case h.PID != 0:
			return "", errors.New(holderLine(h))
		case held:
			return "", errors.New("a daemon holds the lock but does not serve; is one starting?")
		}
		return "not running; a client starts it when it needs one", nil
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
	line := fmt.Sprintf("%s (protocol %d), pid %d, %d sessions", st.Version, st.Protocol, st.PID, st.Sessions)
	if st.Halted || st.Draining {
		return "", fmt.Errorf("%s; halted %v, shutting down %v", line, st.Halted, st.Draining)
	}
	return line, nil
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
	s, err := kensearch.Open(ctx, ws, kensearch.Options{Mode: k.Mode, ModelDir: k.ModelDir, Snapshot: true})
	if err != nil {
		return "", err
	}
	defer s.Close()
	return fmt.Sprintf("%s over %s: %d chunks in %s", k.Mode, ws, s.Chunks(), time.Since(start).Round(100*time.Millisecond)), nil
}

// buildCheck is the command that checks ws builds, or "" when tack knows none for it: Go's build where there is a
// go.mod at the root.
func buildCheck(ws string) string {
	if _, err := os.Stat(filepath.Join(ws, "go.mod")); err == nil {
		return "go build ./..."
	}
	return ""
}

// doctorBuild runs ws's build check in the sandbox within limit. A failure says whether it is the environment's
// (shell.EnvironmentFailure) or the code's.
func doctorBuild(ctx context.Context, edit func(string, sandbox.Target) (core.EditKit, error), ws string, limit time.Duration) (string, error) {
	cmd := buildCheck(ws)
	if cmd == "" {
		return "", fmt.Errorf("tack knows no build check for %s: %w", ws, errNA)
	}
	start := time.Now()
	res, err := sandboxRun(ctx, edit, ws, cmd, limit)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", cmd, err)
	case res.Exit == 0 && res.Stopped == "":
		return fmt.Sprintf("%s passed in the sandbox in %s", cmd, time.Since(start).Round(100*time.Millisecond)), nil
	}
	if why := shell.EnvironmentFailure(res); why != "" {
		return "", fmt.Errorf("%s: the environment: %s: %s", cmd, why, res.Output)
	}
	return "", fmt.Errorf("%s: the workspace does not build (exit %d): %s", cmd, res.Exit, res.Output)
}
