package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
	usagetable "github.com/townsendmerino/tack/internal/usage"
)

// Exit codes for tack daemon status: 0 a daemon answered; 3 none is running; 4 one holds the lock but does not serve,
// as while it starts or shuts down (it takes its socket away first).
const (
	exitNotRunning = 3
	exitNotServing = 4
)

// drainWait is how long a client waits on a daemon that shuts down with grace (daemon.DrainWait). tack daemon stop
// waits this long for the lock; a client that starts a daemon waits this long for the socket, since a daemon started
// while another drains binds it only once that one lets go.
func drainWait(grace time.Duration) time.Duration { return daemon.DrainWait(grace) }

var cliClient = proto.ClientInfo{Name: "tack-cli", Version: version}

const daemonUsageLine = "tack daemon run|start|stop|restart|status|logs|install|uninstall [-config FILE] | --fake <fixture> [-state-dir DIR]"

// daemonCmd is `tack daemon run|start|stop|restart|status|logs|install|uninstall` or `tack daemon --fake <fixture>` (DESIGN §6.1, §10, §11.10).
func daemonCmd(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-fake" || a == "--fake" || strings.HasPrefix(a, "-fake=") || strings.HasPrefix(a, "--fake=") {
			if slices.Contains(args, "-h") || slices.Contains(args, "--help") {
				fmt.Fprintln(stdout, "usage: tack daemon --fake <fixture> [-state-dir DIR]")
				return exitOK
			}
			return fakeDaemonCmd(args, stdout, stderr)
		}
	}
	sub, subArgs, code, done := splitGroupArgs("tack daemon", daemonUsageLine, args, stdout, stderr)
	if done {
		return code
	}
	switch sub { // before the config is read, so a bad command is usage whatever the config
	case "run", "start", "stop", "restart", "status", "logs", "install", "uninstall":
	default:
		fmt.Fprintf(stderr, "tack daemon: unknown command %q; want run, start, stop, restart, status, logs, install or uninstall\n", sub)
		return exitUsage
	}
	subUsage := "tack daemon " + sub + " [-config FILE]"
	if sub == "logs" {
		subUsage = "tack daemon logs [-n N] [-f] [-config FILE]"
	}
	fs := flag.NewFlagSet("daemon "+sub, flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	var lines *int
	var follow bool
	if sub == "logs" {
		lines = fs.Int("n", 50, "number of trailing lines to print (0 for all)")
		fs.BoolVar(&follow, "f", false, "follow appended log lines until interrupted")
		fs.BoolVar(&follow, "follow", false, "follow appended log lines until interrupted")
	}
	if code, ok := parseFlags(fs, subArgs, argSpec{cmd: "tack daemon " + sub, usage: subUsage, minArgs: 0, maxArgs: 0}, stdout, stderr); !ok {
		return code
	}
	if sub == "logs" && *lines < 0 {
		fmt.Fprintln(stderr, "tack daemon logs: -n must be >= 0")
		return exitUsage
	}
	if sub == "uninstall" {
		return daemonUninstall(stdout, stderr)
	}
	cfg, path, stateDir, err := daemonConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon:", err)
		return exitError
	}
	switch sub {
	case "run":
		return daemonRun(cfg, path, stateDir, stderr)
	case "start":
		c, err := daemon.Dial(stateDir, cliClient, spawner(path, stateDir), spawnWaitFor(stateDir, cfg.Daemon.ShutdownGrace.Duration))
		if err != nil {
			fmt.Fprintln(stderr, "tack daemon start:", err)
			return exitError
		}
		defer c.Close()
		return printStatus(c, stdout, stderr)
	case "restart":
		if code := daemonStop(stateDir, cfg.Daemon.ShutdownGrace.Duration, stdout, stderr); code != exitOK {
			return code
		}
		c, err := daemon.Dial(stateDir, cliClient, spawner(path, stateDir), spawnWaitFor(stateDir, cfg.Daemon.ShutdownGrace.Duration))
		if err != nil {
			fmt.Fprintln(stderr, "tack daemon restart:", err)
			return exitError
		}
		defer c.Close()
		return printStatus(c, stdout, stderr)
	case "status":
		c, err := daemon.Dial(stateDir, cliClient, nil, 0)
		if errors.Is(err, daemon.ErrNotRunning) {
			switch h, held := lockHolder(stateDir); { // no socket while it starts or drains
			case h.PID != 0:
				fmt.Fprintln(stdout, holderLine(h))
				return exitNotServing
			case held:
				fmt.Fprintln(stdout, "tack daemon: a daemon holds the lock but its record says nothing; is one starting?")
				return exitNotServing
			}
			fmt.Fprintln(stdout, "tack daemon: not running")
			return exitNotRunning
		}
		if err != nil {
			fmt.Fprintln(stderr, "tack daemon status:", err)
			return exitError
		}
		defer c.Close()
		return printStatus(c, stdout, stderr)
	case "stop":
		return daemonStop(stateDir, cfg.Daemon.ShutdownGrace.Duration, stdout, stderr)
	case "logs":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return daemonLogs(ctx, stateDir, *lines, follow, stdout, stderr)
	case "install":
		return daemonInstall(path, stateDir, stdout, stderr)
	}
	return exitUsage // not reached: sub was checked first
}

// daemonConfig is loadConfig for the daemon and the commands that speak for it (doctor, the TUI, tack run --daemon):
// a config that names no profile gets config.SessionProfile.
func daemonConfig(path string) (*config.Config, string, string, error) {
	return loadConfig(path, config.LoadSession)
}

// taskConfig is loadConfig for a command that runs a task in its own process: a config that names no profile gets
// config.DefaultProfile.
func taskConfig(path string) (*config.Config, string, string, error) {
	return loadConfig(path, config.Load)
}

// loadConfig reads the config at path (the default when empty) with load and returns it with its path and tack's
// state directory. load is config.LoadSession where the config is the daemon's (its sessions' profile defaults to
// config.SessionProfile) and config.Load for a task tack runs in its own process.
func loadConfig(path string, load func(string) (*config.Config, error)) (*config.Config, string, string, error) {
	if path == "" {
		p, err := config.Path()
		if err != nil {
			return nil, "", "", err
		}
		path = p
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs // a spawned daemon is given it, and runs from another directory
	}
	cfg, err := load(path)
	if err != nil {
		return nil, "", "", err
	}
	stateDir := cfg.StateDir
	if stateDir == "" {
		if stateDir, err = config.StateDir(); err != nil {
			return nil, "", "", err
		}
	}
	return cfg, path, stateDir, nil
}

// daemonRun is the daemon in the foreground: what tack daemon start spawns. The first SIGTERM or interrupt drains and
// exits; a second one kills at once, as the default action of the signal (DESIGN §6.1). Another daemon holding the
// lock is not an error: it is named, and this one exits 0, which launchd does not restart.
func daemonRun(cfg *config.Config, cfgPath, stateDir string, stderr io.Writer) int {
	stderr = daemon.SyncWriter(stderr) // Run and the core's callbacks write it from their own goroutines
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		stop() // the next signal takes its default action: the process ends
	}()
	err := daemon.Run(ctx, daemon.RunOptions{StateDir: stateDir, Version: version, Grace: cfg.Daemon.ShutdownGrace.Duration, Log: stderr,
		NewCore: func(coreCtx context.Context, token string, shutdown func()) (*core.Core, error) {
			st, err := store.Open(stateDir)
			if err != nil {
				return nil, err
			}
			opts := daemonCoreOptions(cfg, cfgPath, stateDir, st, stderr)
			opts.ClientToken, opts.Shutdown = token, shutdown
			// The usage table from index.db; without it (a file it cannot open), usage/summary reads the logs.
			if uc, err := usagetable.OpenCache(stateDir, st); err == nil {
				opts.Usage = uc
				go func() { <-coreCtx.Done(); uc.Close() }()
			} else {
				fmt.Fprintln(stderr, "tack daemon: the usage index:", err, "(usage/summary reads the logs)")
			}
			return core.New(coreCtx, opts), nil
		},
		Watch: func(coreCtx context.Context, c *core.Core) {
			halt.Watch(coreCtx, stateDir, halt.Interval, c.Halt, c.Resume)
		},
	})
	if _, ok := errors.AsType[*daemon.HeldError](err); ok {
		fmt.Fprintf(stderr, "tack daemon: %v; not starting another\n", err)
		return exitOK
	}
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon:", err)
		return exitError
	}
	return exitOK
}

// daemonLogs prints the daemon's log file (logs/daemon.log in stateDir), or its last n lines when n > 0, and when
// follow is set continues streaming appended bytes until ctx ends.
func daemonLogs(ctx context.Context, stateDir string, n int, follow bool, stdout, stderr io.Writer) int {
	p := filepath.Join(stateDir, "logs", "daemon.log")
	origStat, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "tack daemon logs: no log file at %s\n", p)
			return exitError
		}
		fmt.Fprintln(stderr, "tack daemon logs:", err)
		return exitError
	}
	b, err := os.ReadFile(p)
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon logs:", err)
		return exitError
	}
	if n == 0 || len(b) == 0 {
		_, _ = stdout.Write(b)
	} else {
		// Trim trailing newline before counting lines, then restore it.
		trimmed := b
		hasNL := trimmed[len(trimmed)-1] == '\n'
		if hasNL {
			trimmed = trimmed[:len(trimmed)-1]
		}
		start := len(trimmed)
		for count := 0; start > 0; start-- {
			if trimmed[start-1] == '\n' {
				count++
				if count == n {
					break
				}
			}
		}
		_, _ = stdout.Write(trimmed[start:])
		if hasNL {
			_, _ = stdout.Write([]byte{'\n'})
		}
	}
	if !follow {
		return exitOK
	}
	offset := int64(len(b))
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	buf := make([]byte, 16<<10)
	for {
		select {
		case <-ctx.Done():
			return exitOK
		case <-t.C:
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !os.SameFile(origStat, fi) || fi.Size() < offset {
			origStat = fi
			offset = 0
		}
		if fi.Size() == offset {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		if _, err := f.Seek(offset, io.SeekStart); err == nil {
			for {
				nr, rerr := f.Read(buf)
				if nr > 0 {
					_, _ = stdout.Write(buf[:nr])
					offset += int64(nr)
				}
				if rerr != nil {
					break
				}
			}
		}
		f.Close()
	}
}

// spawner starts `tack daemon run` detached, logging to logs/daemon.log in the state directory.
func spawner(cfgPath, stateDir string) func() error {
	return func() error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		_, err = daemon.SpawnDetached(exe, []string{"daemon", "run", "-config", cfgPath}, filepath.Join(stateDir, "logs", "daemon.log"))
		return err
	}
}

// printStatus prints daemon/status on one line, and the version warning if there is one.
func printStatus(c *daemon.Conn, stdout, stderr io.Writer) int {
	var st proto.DaemonStatusResult
	if err := c.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err != nil {
		fmt.Fprintln(stderr, "tack daemon:", err)
		return exitError
	}
	if c.Warning != "" {
		fmt.Fprintln(stderr, "tack:", c.Warning)
	}
	line := fmt.Sprintf("tack daemon %s (protocol %d), pid %d, since %s: %d sessions, %d running", st.Version, st.Protocol, st.PID,
		st.Started.Local().Format(time.DateTime), st.Sessions, st.Running)
	if st.Halted {
		line += ", halted"
	}
	if st.Draining {
		line += ", shutting down"
	}
	if st.ConfigStale {
		line += ", running with an older config (the file changed; tack daemon stop to restart)"
	}
	fmt.Fprintln(stdout, line)
	return exitOK
}

// daemonStop asks the daemon to drain and exit, and waits until it has released its lock: within the grace window,
// plus time to record the turns it cancels.
func daemonStop(stateDir string, grace time.Duration, stdout, stderr io.Writer) int {
	c, err := daemon.Dial(stateDir, cliClient, nil, 0)
	if errors.Is(err, daemon.ErrNotRunning) {
		switch h, held := lockHolder(stateDir); {
		case h.PID == 0 && !held:
			fmt.Fprintln(stdout, "tack daemon: not running")
			return exitOK
		case h.PID == 0:
			fmt.Fprintln(stderr, "tack daemon stop: a daemon holds the lock but its record says nothing; run stop again once it serves")
			return exitError
		case h.Stopping: // shutting down already: its socket is gone, and the lock follows
			return awaitRelease(stateDir, h.PID, grace, stdout, stderr)
		default:
			fmt.Fprintf(stderr, "tack daemon stop: pid %d holds the lock but does not serve yet; run stop again once it does\n", h.PID)
			return exitError
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon stop:", err)
		return exitError
	}
	var st proto.DaemonStatusResult
	err = c.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st)
	if err == nil {
		err = c.Call(proto.MethodDaemonShutdown, proto.DaemonShutdownParams{}, nil)
	}
	c.Close()
	if errors.Is(err, core.ErrClosed) { // it finished shutting down as this stop reached it: wait for its lock
		pid := st.PID
		if pid == 0 {
			pid = c.PID // read before the initialize it answered; a later read may name the next daemon
		}
		return awaitRelease(stateDir, pid, grace, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon stop:", err)
		return exitError
	}
	return awaitRelease(stateDir, st.PID, grace, stdout, stderr)
}

// awaitRelease waits for the daemon with pid, shutting down with grace, to let go of the lock, and says so.
func awaitRelease(stateDir string, pid int, grace time.Duration, stdout, stderr io.Writer) int {
	wait := stopWaitFor(stateDir, grace)
	if !released(stateDir, pid, wait) {
		fmt.Fprintf(stderr, "tack daemon stop: pid %d still holds the lock after %s\n", pid, wait)
		return exitError
	}
	fmt.Fprintln(stdout, "tack daemon: stopped")
	return exitOK
}

// holderLine describes a daemon from its holder record, for one that holds the lock without a socket: one starting,
// or one shutting down, which takes its socket away first.
func holderLine(h daemon.Holder) string {
	state := "starting, not serving yet"
	if h.Stopping {
		state = "shutting down"
	}
	return fmt.Sprintf("tack daemon %s, pid %d, since %s: %s", h.Version, h.PID, h.Start.Local().Format(time.DateTime), state)
}

// released waits up to wait for the daemon with pid to let go of stateDir's lock: the lock free, or held by another
// daemon that has recorded itself. Neither the socket nor the record says it alone: a shutdown takes the socket away
// first, and Release removes the record just before it unlocks.
func released(stateDir string, pid int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if daemon.LockFree(stateDir) {
			return true
		}
		if h := daemon.ReadHolder(stateDir); h.PID != 0 && h.PID != pid { // the next daemon has it already
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lockHolder is the daemon that holds stateDir's lock, from its record, and whether the lock is held at all. A lock
// held with no record is a daemon starting (it records itself just after taking the lock) or one at the end of
// Release (it removes its record just before unlocking): lockHolder waits up to a second for either to settle.
func lockHolder(stateDir string) (daemon.Holder, bool) {
	deadline := time.Now().Add(time.Second)
	for {
		if h := daemon.ReadHolder(stateDir); h.PID != 0 {
			return h, true
		}
		if daemon.LockFree(stateDir) {
			return daemon.Holder{}, false
		}
		if time.Now().After(deadline) {
			return daemon.Holder{}, true
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// startHeadroom is how long a daemon started behind a stopping one takes, once it has the lock, to open its store,
// recover interrupted turns and bind its socket.
const startHeadroom = 10 * time.Second

// stopWaitFor is how long a client waits for the daemon in stateDir to let go of its lock as it shuts down: as long as
// its stopping record says it needs (Holder.Until), and at least what this client's grace gives (drainWait).
func stopWaitFor(stateDir string, grace time.Duration) time.Duration {
	w := drainWait(grace)
	if h := daemon.ReadHolder(stateDir); h.Stopping {
		w = max(w, time.Until(h.Until))
	}
	return w
}

// spawnWaitFor is how long a client that starts a daemon waits for its socket: through a daemon still stopping
// (stopWaitFor), then the new one's start.
func spawnWaitFor(stateDir string, grace time.Duration) time.Duration {
	return stopWaitFor(stateDir, grace) + startHeadroom
}

// tuiClient is the screen's identity at initialize: attended, since a person is at it and can answer a permission question. Every
// other client of the daemon is headless, so a question it would raise is denied at once rather than waited on.
var tuiClient = proto.ClientInfo{Name: "tack-tui", Version: version, Attended: true}

// sessionInstructions sets how the daemon's sessions (the TUI's, tack run --daemon's) load the workspace's instruction
// file, the first of AGENTS.md, CLAUDE.md and CONTEXT.md at its root (DESIGN §6.7). tack run decides that from its own
// --instructions flag instead (instructionsMode), so a measured arm's requests do not depend on this. It decides every
// instruction option itself, whatever coreOptions set, so exactly one way of loading holds:
//   - no_instructions: none, and no head or knowledge pages either;
//   - instructions_head on, as bundle-v1 has it: the file's budgeted head, the loading the measured runs used;
//   - otherwise the file by section (§2.3), not whole. With the head off there is no measured choice to follow, and a
//     whole file can take much of a 16k window on every turn; section mode loads a file that fits its budget whole
//     anyway, and brings a long file's other sections in with the tool calls they bear on.
func sessionInstructions(opts *core.Options, run *config.Run) {
	opts.WholeInstructions, opts.SectionInstructions = false, false
	switch {
	case run.NoInstructions:
		opts.InstructionsHead, opts.Knowledge = false, false
	case run.InstructionsHead:
		opts.WholeInstructions = true
	default:
		opts.SectionInstructions = true
	}
}

// configStale is the daemon's check that the config file at path is still the one it loaded, whose digest was digest
// ("" when it loaded none) (core.Options.ConfigStale): "" while it is, else why not and what to do. A file that appears
// or disappears since counts as a change. Reloading under running sessions is not safe
// (the core's options are read without a lock), so a changed file is reported and new sessions are refused instead.
func configStale(path, digest string) func() string {
	return func() string {
		now, err := config.FileDigest(path)
		switch {
		case digest == "" && errors.Is(err, fs.ErrNotExist):
			return "" // no file at start, and still none
		case digest == "" && err == nil:
			return fmt.Sprintf("%s appeared since the daemon started without one, and the daemon still runs without it; "+
				"restart it to use it: tack daemon stop", path)
		case err != nil:
			return fmt.Sprintf("the daemon's config file %s cannot be read now (%v), so new sessions would not get the config "+
				"it names; restart the daemon: tack daemon stop", path, err)
		case now != digest:
			return fmt.Sprintf("%s changed since the daemon started, and the daemon still runs with the config it read then; "+
				"restart it to use the new one: tack daemon stop", path)
		}
		return ""
	}
}

// daemonCoreOptions is the daemon's core options from its config: tack run's (coreOptions), with the instruction files
// as sessions load them, the config check, the applied profile for daemon/status, and the edit kit. The caller adds the
// client token, the shutdown and the usage table.
func daemonCoreOptions(cfg *config.Config, cfgPath, stateDir string, st *store.Store, stderr io.Writer) core.Options {
	opts := coreOptions(cfg, cfg.Main, stateDir, st, nil, stderr)
	sessionInstructions(&opts, &cfg.Run)
	opts.ConfigStale = configStale(cfgPath, cfg.Digest)
	opts.Profile = cfg.Run.AppliedProfile()
	opts.IndexIdle = cfg.Daemon.IndexIdle.Duration
	opts.Edit = editKitWithPostSnapshots(editKit(stateDir, filepath.Dir(cfgPath), cfg.Sandbox.Read), stateDir, *cfg.Run.Snapshots, cfg.Run.SnapshotMaxBytes)
	return opts
}
