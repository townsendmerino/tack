package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-isatty"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/tui"
)

// tuiBackend sends the composer's text and session control calls to one session.
type tuiBackend struct {
	c     *daemon.Conn
	sess  proto.SessionID
	ready func()
}

// Ready releases buffered replay events once the screen has reset for this session.
func (b tuiBackend) Ready() {
	if b.ready != nil {
		b.ready()
	}
}

// Prompt starts a turn, or queues a follow-up while one runs: the screen never gets a busy refusal.
func (b tuiBackend) Prompt(text string) error {
	return b.c.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: b.sess, Content: []proto.ContentBlock{proto.Text(text)}, Queue: true}, nil)
}

func (b tuiBackend) Steer(text string) error {
	return b.c.Call(proto.MethodSessionSteer, proto.SessionSteerParams{Session: b.sess, Content: []proto.ContentBlock{proto.Text(text)}}, nil)
}

func (b tuiBackend) Followup(id, action string) error {
	return b.c.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{Session: b.sess, ID: id, Action: action}, nil)
}

// tuiMain is `tack` on a terminal, accepting `-mode`, `-config` and `-workspace`. Flags are checked before anything
// starts: a value that is not a mode, an extra argument, or having no terminal is a usage error.
func tuiMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	mode := fs.String("mode", "", "the mode to start in: plan, ask, edits or auto (default: [session] mode in config.toml, else plan)")
	cfgFlag := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fs.String("workspace", "", "workspace directory (default: git root or current directory)")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: tack [-mode plan|ask|edits|auto] [-config FILE] [-workspace DIR]")
		return exitUsage
	}
	given := false
	modeGiven := false
	fs.Visit(func(f *flag.Flag) {
		given = true
		if f.Name == "mode" {
			modeGiven = true
		}
	})
	if modeGiven && !config.ValidMode(*mode) {
		fmt.Fprintf(stderr, "tack: -mode %q is not a mode (plan, ask, edits or auto)\n", *mode)
		return exitUsage
	}
	if !interactive() {
		if given {
			fmt.Fprintln(stderr, "tack: the screen needs a terminal")
			return exitUsage
		}
		usage(stderr)
		return exitUsage
	}
	return runTUIIn(*cfgFlag, *wsFlag, *mode, "", stdout, stderr)
}

// startMode is the mode a session starts in: the -mode flag, else the owner's [session] mode, else plan. Both come from the owner
// (the flag, and his own config.toml); a repository's configuration is never read here, and the daemon lowers the result to a
// trusted repository's ceiling.
func startMode(flagMode string, cfg *config.Config) (proto.Mode, error) {
	m := flagMode
	if m == "" {
		m = cfg.Session.Mode
	}
	if m == "" {
		return proto.ModePlan, nil
	}
	if !config.ValidMode(m) {
		return "", fmt.Errorf("%q is not a mode (plan, ask, edits or auto)", m)
	}
	return proto.Mode(m), nil
}

// configuredWindow returns the configured main server's context window when positive, or 0 otherwise.
func configuredWindow(cfg *config.Config) int {
	if cfg == nil {
		return 0
	}
	if srv, ok := cfg.Servers[cfg.Main]; ok && srv.Ctx > 0 {
		return srv.Ctx
	}
	return 0
}

// tuiCmd is the Bubble Tea screen over the daemon (DESIGN §10), starting the daemon if none runs.
func tuiCmd(flagMode string, stdout, stderr io.Writer) int {
	return runTUI("", flagMode, "", stdout, stderr)
}

// runTUI runs the Bubble Tea screen, either attaching to an existing session (when attach != "") or starting/picking
// one in the current workspace.
func runTUI(cfgPath, flagMode string, attach proto.SessionID, stdout, stderr io.Writer) int {
	return runTUIIn(cfgPath, "", flagMode, attach, stdout, stderr)
}

func runTUIIn(cfgPath, wsFlag, flagMode string, attach proto.SessionID, stdout, stderr io.Writer) int {
	cfg, path, stateDir, err := daemonConfig(cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack:", err)
		return exitError
	}
	mode, err := startMode(flagMode, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "tack:", err)
		return exitUsage
	}
	ws, err := clientWorkspace(wsFlag)
	if err != nil {
		fmt.Fprintln(stderr, "tack:", err)
		return exitError
	}
	c, err := daemon.Dial(stateDir, tuiClient, spawner(path, stateDir), spawnWaitFor(stateDir, cfg.Daemon.ShutdownGrace.Duration))
	if err != nil {
		fmt.Fprintln(stderr, "tack:", err)
		return exitError
	}
	app := &tui.App{}
	if w := configuredWindow(cfg); w > 0 {
		app.Screen.Status.Window = w
	}
	p := tea.NewProgram(app, tea.WithAltScreen(), tea.WithOutput(stdout))
	var lost atomic.Bool
	redial := func() (*daemon.Conn, error) { return daemon.Dial(stateDir, tuiClient, nil, 0) }
	open := newOpener(c, ws, mode, redial,
		func(ev proto.Event) { p.Send(tui.EventMsg(ev)) },
		func() { lost.Store(true); p.Quit() },
	)
	defer open.close()
	app.Pick = open.picker
	app.Open = open.open
	var sess proto.SessionID
	if attach != "" {
		if err := open.leaveAuto(attach); err != nil {
			fmt.Fprintln(stderr, "tack:", err)
			return exitError
		}
		sess = attach
		app.Backend = tuiBackend{c: c, sess: sess}
	} else {
		if flagMode == "" { // -mode is for a new session
			app.Picker = open.picker()
		}
		if app.Picker == nil {
			if sess, err = open.create(); err != nil {
				fmt.Fprintln(stderr, "tack:", err)
				return exitError
			}
			app.Backend = tuiBackend{c: c, sess: sess}
		}
	}
	// The program runs before the subscribe: p.Send blocks until its loop receives, and the replay arrives on the
	// connection's reader goroutine, which must also deliver the subscribe's answer.
	ran := make(chan error, 1)
	go func() { _, err := p.Run(); ran <- err }()
	if sess != "" { // the picker subscribes to the session it opens
		if err := open.subscribe(sess); err != nil {
			p.Quit()
			<-ran
			fmt.Fprintln(stderr, "tack:", err)
			return exitError
		}
	}
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go watchConfig(open, stopWatch, p, configPoll)
	return tuiExit(<-ran, &lost, stderr)
}

// tuiExit is tack's exit code once the screen has ended with err: an error from the program, or a lost daemon
// connection (which makes Run return nil), is an error and says why; a quit by the user is exitOK.
func tuiExit(err error, lost *atomic.Bool, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintln(stderr, "tack:", err)
		return exitError
	}
	if lost.Load() {
		fmt.Fprintln(stderr, "tack: the connection to the daemon was lost; run tack again to reconnect")
		return exitError
	}
	return exitOK
}

// interactive reports whether stdin and stdout are a terminal.
func interactive() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd())
}

// Respond answers the open permission question that the permission.requested event at seq asked for the call id.
func (b tuiBackend) Respond(id string, seq int64, decision, scope, rule string) error {
	return b.c.Call(proto.MethodPermissionRespond, proto.PermissionRespondParams{Session: b.sess, ID: id, Seq: seq, Decision: decision, Scope: scope, Rule: rule}, nil)
}

// Cancel ends the session's running turn.
func (b tuiBackend) Cancel() error {
	return b.c.Call(proto.MethodSessionCancel, proto.SessionCancelParams{Session: b.sess}, nil)
}

// Release lifts the session's hold.
func (b tuiBackend) Release() error {
	return b.c.Call(proto.MethodSessionRelease, proto.SessionReleaseParams{Session: b.sess}, nil)
}

// Complete lists the session's workspace paths that query, the text after an @, matches.
func (b tuiBackend) Complete(query string) ([]proto.CompletionItem, error) {
	var r proto.WorkspaceCompleteResult
	if err := b.c.Call(proto.MethodWorkspaceComplete, proto.WorkspaceCompleteParams{Session: b.sess, Query: query}, &r); err != nil {
		return nil, err
	}
	return r.Items, nil
}

// SetMode moves the session to mode m and returns the mode it now has.
func (b tuiBackend) SetMode(m proto.Mode, confirmed bool) (proto.Mode, error) {
	var r proto.SessionSetModeResult
	if err := b.c.Call(proto.MethodSessionSetMode, proto.SessionSetModeParams{Session: b.sess, Mode: m, Confirmed: confirmed}, &r); err != nil {
		return "", err
	}
	return r.Mode, nil
}

// configPoll is how often the screen asks the daemon whether its config file changed.
const configPoll = 10 * time.Second

// watchConfig asks the daemon for its status every period on the active connection until stop closes, and tells the
// screen whether the daemon runs with an older config than its file holds (tui.ConfigMsg).
func watchConfig(open *opener, stop <-chan struct{}, p *tea.Program, period time.Duration) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		c := open.conn()
		if c == nil {
			return
		}
		var st proto.DaemonStatusResult
		if err := c.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err == nil {
			p.Send(tui.ConfigMsg{Stale: st.ConfigStale})
		}
	}
}
