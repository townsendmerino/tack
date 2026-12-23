package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server/cassette"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/tools"
)

// Exit codes for tack run: 0 the model finished; 1 an error or a cancel; 2 bad usage; 3 a budget tripped; 4 the answer
// hit max_tokens; 5 tack is halted (tack halt); 7 the context window filled (6 is eval pilot's gated "not run"); 8 the
// --preflight command failed, or [run] preflight's build check failed for the environment, before any model request;
// 9 calls repeated unchanged until a loop rule ended the turn: one call ([run] stop_repeats) or a short sequence of them
// ([run] stop_cycles).
const (
	exitOK         = 0
	exitError      = 1
	exitUsage      = 2
	exitBudget     = 3
	exitMaxTokens  = 4
	exitHalted     = 5
	exitWindowFull = 7
	exitPreflight  = 8
	exitRepeatLoop = 9
)

func runCmd(args []string, stdout, stderr io.Writer) int {
	return runCmdWithStdin(args, nil, stdout, stderr)
}

func runCmdWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	const runUsage = `tack run [--edit] [-p PROMPT] [flags] ["<prompt>"]`
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fs.String("workspace", "", "repository to work in (default: the git root of the current directory)")
	serverName := fs.String("server", "", "server from the config to use (default: its main)")
	jsonOut := fs.Bool("json", false, "stream every event as one JSON line on stdout")
	edit := fs.Bool("edit", false, "an edit task: auto mode in the sandbox, edit, write and bash, every turn a tool call, ended by done (macOS)")
	preflight := fs.String("preflight", "", "with --edit: run this command in the sandbox, as bash would, before the model starts; exit 8 if it fails")
	instructions := fs.String("instructions", "", "\"whole\": add the workspace's AGENTS.md, CLAUDE.md or CONTEXT.md, whole, to the question; "+
		"\"sections\": add it by section, within 15% of the window, its other sections arriving with the tool calls they bear on")
	promptFlag := fs.String("p", "", "prompt text (alternative or prefix to piped stdin)")
	noDaemon := fs.Bool("no-daemon", true, "run the core in this process (the default; --no-daemon=false runs through the daemon)")
	viaDaemon := fs.Bool("daemon", false, "ask through the daemon, starting it if none is running: plan mode, on its main server")
	record := fs.String("record", "", "development: record the model server's traffic to this cassette")
	replay := fs.String("replay", "", "development: answer every model request from this cassette instead of a server")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack run", usage: runUsage, minArgs: 0, maxArgs: 1}, stdout, stderr); !ok {
		return code
	}
	var setDaemon, setNoDaemon bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "daemon":
			setDaemon = true
		case "no-daemon":
			setNoDaemon = true
		}
	})
	if setDaemon && setNoDaemon && *viaDaemon == *noDaemon {
		fmt.Fprintln(stderr, "tack run: --daemon and --no-daemon contradict each other")
		return exitUsage
	}
	if setNoDaemon && !*noDaemon {
		*viaDaemon = true
	}
	if *instructions != "" && *instructions != "whole" && *instructions != "sections" {
		fmt.Fprintln(stderr, `tack run: --instructions takes "whole" or "sections"`)
		return exitUsage
	}
	if *promptFlag != "" && fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tack run: unexpected argument %q (-p already set)\nusage: %s\n", fs.Arg(0), runUsage)
		return exitUsage
	}
	prompt := *promptFlag
	if prompt == "" && fs.NArg() == 1 {
		prompt = fs.Arg(0)
	}
	var piped string
	if stdin != nil {
		b, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintln(stderr, "tack run: reading stdin:", err)
			return exitError
		}
		if strings.TrimSpace(string(b)) != "" {
			piped = strings.TrimRight(string(b), "\r\n")
		}
	}
	var question string
	switch {
	case strings.TrimSpace(prompt) != "" && piped != "":
		question = prompt + "\n\n" + piped
	case piped != "":
		question = piped
	default:
		question = prompt
	}
	if strings.TrimSpace(question) == "" {
		fmt.Fprintln(stderr, `tack run: give one prompt, quoted or on stdin: tack run "where is X defined?"`)
		return exitUsage
	}
	if *preflight != "" && !*edit {
		fmt.Fprintln(stderr, "tack run: --preflight is for --edit")
		return exitUsage
	}
	if *record != "" && *replay != "" {
		fmt.Fprintln(stderr, "tack run: --record and --replay exclude each other")
		return exitUsage
	}
	if *viaDaemon {
		if *edit || *instructions != "" || *serverName != "" || *record != "" || *replay != "" {
			fmt.Fprintln(stderr, "tack run: --daemon asks the daemon's main server in plan mode; --edit, --instructions, --server, --record and --replay run in this process only")
			return exitUsage
		}
		ws, err := clientWorkspace(*wsFlag)
		if err != nil {
			fmt.Fprintln(stderr, "tack run:", err)
			return exitError
		}
		return runViaDaemon(*cfgPath, ws, *wsFlag == "", question, *jsonOut, stdout, stderr)
	}

	if *cfgPath == "" {
		p, err := config.Path()
		if err != nil {
			fmt.Fprintln(stderr, "tack run:", err)
			return exitError
		}
		*cfgPath = p
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}
	name := cfg.Main
	if *serverName != "" {
		name = *serverName
	}
	stateDir := cfg.StateDir
	if stateDir == "" {
		if stateDir, err = config.StateDir(); err != nil {
			fmt.Fprintln(stderr, "tack run:", err)
			return exitError
		}
	}
	ws := *wsFlag
	if ws == "" {
		ws = gitRoot()
		if err := validateImplicitWorkspace(ws, filepath.Dir(*cfgPath), stateDir); err != nil {
			fmt.Fprintln(stderr, "tack run:", err)
			return exitError
		}
	}
	if h, err := halt.Check(stateDir); err != nil {
		fmt.Fprintln(stderr, "tack run: reading the HALT file:", err)
		return exitHalted
	} else if h != nil {
		fmt.Fprintf(stderr, "tack run: tack is halted (%s); run tack resume\n", halt.Path(stateDir))
		return exitHalted
	}
	st, err := store.Open(stateDir)
	if err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}

	var hc *http.Client
	var rec *cassette.Recorder
	var rep *cassette.Replayer
	switch {
	case *record != "":
		rec = cassette.NewRecorder("tack run "+fmt.Sprintf("%q", question)+" against server "+name, nil)
		hc = rec.Client()
	case *replay != "":
		c, err := cassette.Load(*replay)
		if err != nil {
			fmt.Fprintln(stderr, "tack run:", err)
			return exitError
		}
		rep = cassette.NewReplayer(c)
		hc = rep.Client()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := coreOptions(cfg, name, stateDir, st, hc, stderr)
	instr, explicit := instructionsMode(fs, *instructions, &cfg.Run)
	opts.WholeInstructions = instr == "whole" && !cfg.Run.NoInstructions
	if explicit && instr == "whole" && cfg.Run.FromProfile("instructions_head") {
		opts.InstructionsHead = false // the flag asks for the whole file; it beats a head the profile turned on, not one the file sets
	}
	opts.SectionInstructions = instr == "sections" && !cfg.Run.NoInstructions
	opts.Knowledge = cfg.Run.Knowledge && !cfg.Run.NoInstructions
	opts.SectionSearch = cfg.Run.SectionSearch
	mode := proto.ModePlan
	if *edit {
		mode, opts.EditTask = proto.ModeAuto, true
		opts.Edit = editKitWithPostSnapshots(editKit(stateDir, filepath.Dir(*cfgPath), cfg.Sandbox.Read), stateDir, *cfg.Run.Snapshots, cfg.Run.SnapshotMaxBytes)
		if *preflight != "" {
			if code := runPreflight(ctx, opts.Edit, ws, *preflight, stderr); code != exitOK {
				return code
			}
		}
	}
	token, err := localToken()
	if err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}
	opts.ClientToken = token // this process's own, for its own pipe (drive)
	c := core.New(ctx, opts)
	defer c.Close()
	go halt.Watch(ctx, stateDir, halt.Interval, c.Halt, c.Resume)

	var code int
	if k := cfg.Run.BestOf; k > 1 && *edit {
		if why := greedy(opts.Sampling); why != "" {
			fmt.Fprintf(stderr, "tack run: best_of needs sampling: at %s every attempt would be the same\n", why)
			return exitUsage
		}
		code = bestOf(ctx, k, ws, opts.Edit, func(_ int, out io.Writer) int {
			return drive(ctx, c, token, ws, question, mode, *jsonOut, out, stderr)
		}, stdout, stderr)
	} else {
		code = drive(ctx, c, token, ws, question, mode, *jsonOut, stdout, stderr)
	}

	if rec != nil {
		if err := rec.C.Save(*record); err != nil {
			fmt.Fprintln(stderr, "tack run: saving the cassette:", err)
			return exitError
		}
		fmt.Fprintf(stderr, "tack run: recorded %d interactions to %s\n", len(rec.C.Interactions), *record)
	}
	if rep != nil {
		if err := rep.Done(); err != nil {
			fmt.Fprintln(stderr, "tack run: replay:", err)
			return exitError
		}
	}
	return code
}

// runPreflight runs command in the workspace through an edit kit's sandboxed shell, made as a session's is, before any
// model request. A failure is the setup's, not the model's: it prints the reason on one line starting
// "tack run: preflight" and returns exitPreflight.
func runPreflight(ctx context.Context, edit func(string, sandbox.Target) (core.EditKit, error), ws, command string, stderr io.Writer) int {
	fail := func(why string) int {
		fmt.Fprintf(stderr, "tack run: preflight %q failed: %s\n", command, strings.Join(strings.Fields(why), " "))
		return exitPreflight
	}
	res, err := sandboxRun(ctx, edit, ws, command, time.Minute)
	switch {
	case err != nil:
		return fail(err.Error())
	case res.Stopped != "":
		return fail(res.Stopped + ": " + res.Output)
	case res.Exit != 0:
		return fail(fmt.Sprintf("exit %d: %s", res.Exit, res.Output))
	}
	fmt.Fprintf(stderr, "tack run: preflight %q: ok: %s\n", command, strings.TrimSpace(res.Output))
	return exitOK
}

// sandboxRun runs command in workspace ws through an edit kit's sandboxed shell, made as a session's is, and kills it at
// limit. An error is the kit's or the shell's: the command's own failure is in the result.
func sandboxRun(ctx context.Context, edit func(string, sandbox.Target) (core.EditKit, error), ws, command string, limit time.Duration) (shell.Result, error) {
	w, err := tools.NewWorkspace(ws)
	if err != nil {
		return shell.Result{}, err
	}
	kit, err := edit(w.Root(), sandbox.Target{Mark: sandbox.NewMark("p"), Since: time.Now()})
	if err != nil {
		return shell.Result{}, err
	}
	if kit.Close != nil {
		defer kit.Close()
	}
	return kit.Shell.Run(shell.WithApproval(ctx, perms.ByMode), command, limit)
}

// drive runs one turn through the protocol, against the Core over an in-memory pipe (--no-daemon, DESIGN §9.1).
func drive(ctx context.Context, c *core.Core, token, ws, question string, mode proto.Mode, jsonOut bool, stdout, stderr io.Writer) int {
	a, b := net.Pipe()
	defer a.Close()
	go func() { _ = c.Serve(ctx, b); b.Close() }()
	cl := core.NewClient(a)
	// The Core is this process's own, and the token is made for it in runCmd and never leaves the process: the pipe is as
	// privileged as the process that made it.
	if err := cl.Call(proto.MethodInitialize, proto.InitializeParams{Client: proto.ClientInfo{Name: "tack-cli", Version: version},
		Protocol: proto.Version, Token: token}, nil); err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}
	return ask(ctx, cl, ws, question, mode, jsonOut, false, stdout, stderr, nil)
}

// runViaDaemon asks question through the daemon (tack run --daemon), starting it if none is running.
func runViaDaemon(cfgPath, ws string, implicitWS bool, question string, jsonOut bool, stdout, stderr io.Writer) int {
	cfg, path, stateDir, err := daemonConfig(cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}
	if implicitWS {
		if err := validateImplicitWorkspace(ws, filepath.Dir(path), stateDir); err != nil {
			fmt.Fprintln(stderr, "tack run:", err)
			return exitError
		}
	}
	if h, err := halt.Check(stateDir); err != nil {
		fmt.Fprintln(stderr, "tack run: reading the HALT file:", err)
		return exitHalted
	} else if h != nil {
		fmt.Fprintf(stderr, "tack run: tack is halted (%s); run tack resume\n", halt.Path(stateDir))
		return exitHalted
	}
	c, err := daemon.Dial(stateDir, cliClient, spawner(path, stateDir), spawnWaitFor(stateDir, cfg.Daemon.ShutdownGrace.Duration))
	if err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}
	defer func() { c.Close() }() // the connection in use at the end: redial replaces it
	if c.Warning != "" {
		fmt.Fprintln(stderr, "tack:", c.Warning)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	redial := func() (*core.Client, error) { // the daemon dropped this client, or went: connect as at the start
		next, err := daemon.Dial(stateDir, cliClient, spawner(path, stateDir), spawnWaitFor(stateDir, cfg.Daemon.ShutdownGrace.Duration))
		if err != nil {
			return nil, err
		}
		if note := newDaemonNote(c.PID, next.PID); note != "" {
			fmt.Fprintln(stderr, note)
		}
		c.Close()
		c = next
		return next.Client, nil
	}
	return ask(ctx, c.Client, ws, question, proto.ModePlan, jsonOut, true, stdout, stderr, redial)
}

// askRedials is how many times in a row ask connects again to a daemon that closed its connection mid-turn: a
// connection that carried events starts the count again.
const askRedials = 3

// ask runs one turn on an initialized connection: a new session in ws, subscribed, prompted with question, until its
// turn.end, whose stop reason is the exit code. When ctx ends, an in-process turn is cancelled with it and ask waits
// for its end; a detached one (the daemon's) runs on, and ask leaves it.
//
// redial, when not nil, connects again: a connection that closes before the turn ends (the daemon dropped a client that
// stopped reading, a terminal paused with Ctrl-S) is replaced, up to askRedials times, and the session subscribed again
// from the event after the last one heard, so the replay gives what was missed. Streamed text (assistant.delta, never
// persisted) sent during the gap is not replayed. Without redial a lost connection ends ask with an error.
func ask(ctx context.Context, cl *core.Client, ws, question string, mode proto.Mode, jsonOut, detached bool, stdout, stderr io.Writer,
	redial func() (*core.Client, error)) int {
	var mu sync.Mutex
	var last int64 // the last persisted seq heard, under mu
	heard := false // an event arrived since the last redial, under mu: the redials count again from 0
	sawHeld := false
	done := make(chan string, 1)
	var answer strings.Builder
	noRewind := map[string]bool{}
	onEvent := func(p proto.SessionEventParams) {
		mu.Lock()
		defer mu.Unlock()
		ev := p.Event
		if ev.Seq > last { // progress is a persisted event not heard before; live-only (seq 0) chatter is not
			last, heard = ev.Seq, true
		}
		if jsonOut {
			b, _ := json.Marshal(ev)
			fmt.Fprintf(stdout, "%s\n", b)
		}
		v, err := ev.Decode()
		if err != nil {
			return
		}
		switch e := v.(type) {
		case proto.AssistantDelta:
			if e.Kind == "text" && !jsonOut {
				fmt.Fprint(stdout, e.Text)
				answer.WriteString(e.Text)
			}
		case proto.AssistantMessage:
			if jsonOut {
				break
			}
			// The deltas may not have carried all of it: text streamed while the connection was gone is never replayed.
			var full strings.Builder
			for _, b := range e.Content {
				if b.Type == "text" {
					full.WriteString(b.Text)
				}
			}
			if rest, ok := strings.CutPrefix(full.String(), answer.String()); ok && rest != "" {
				fmt.Fprint(stdout, rest)
				answer.WriteString(rest)
			}
			if answer.Len() > 0 && !strings.HasSuffix(answer.String(), "\n") {
				fmt.Fprintln(stdout)
			}
			answer.Reset()
		case proto.ToolCall:
			fmt.Fprintf(stderr, "· %s %s\n", e.Name, e.Input)
		case proto.ToolFinished:
			fmt.Fprintf(stderr, "  %s, %d lines\n", e.Outcome, strings.Count(e.Result, "\n"))
		case proto.Checkpoint:
			warnNoRewind(stderr, noRewind, e.Unavailable)
		case proto.Preflight:
			switch e.Outcome {
			case proto.PreflightEnvironment:
				fmt.Fprintf(stderr, "tack: preflight %q failed, and not because of the code: %s; the turn ends before the model starts: %s\n", e.Command, e.Reason, oneLine(e.Output))
			case proto.PreflightFailed:
				fmt.Fprintf(stderr, "tack: preflight %q: the workspace does not build; the model starts with it as it is\n", e.Command)
			}
		case proto.ModelStatus:
			if e.State == "loading" && e.Message != "" {
				fmt.Fprintf(stderr, "tack: %s\n", e.Message)
			}
		case proto.ErrorEvent:
			if e.Class == loop.NoticeClass {
				fmt.Fprintf(stderr, "tack: notice: %s\n", e.Message)
			} else {
				fmt.Fprintf(stderr, "tack: %s error: %s\n", e.Class, e.Message)
			}
		case proto.SessionHeld:
			sawHeld = true
			fmt.Fprintf(stderr, "tack: session held for owner review (%d tripwire command(s)); attach in the TUI and run /release:\n", len(e.Commands))
			for _, cmd := range e.Commands {
				fmt.Fprintf(stderr, "  %s\n", strconv.QuoteToASCII(cmd))
			}
		case proto.DaemonHalted:
			fmt.Fprintf(stderr, "tack: halted (%s) %s\n", e.Trigger, e.Reason)
		case proto.BudgetWarning:
			fmt.Fprintf(stderr, "tack: budget nearly used: %s (%g of %g); the model was told\n", e.Budget, e.Value, e.Limit)
		case proto.BudgetExceeded:
			fmt.Fprintf(stderr, "tack: budget exceeded: %s (limit %g)\n", e.Budget, e.Limit)
		case proto.TurnEnd:
			select {
			case done <- e.StopReason:
			default:
			}
		}
	}
	cl.OnEvent = onEvent

	var sess proto.SessionNewResult
	// Auto is only ever the edit task the owner started with -edit, so it is confirmed.
	if err := cl.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: ws, Model: "main", Mode: mode, Confirmed: mode == proto.ModeAuto}, &sess); err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}
	if err := cl.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sess.Session}, nil); err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		return exitError
	}
	if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sess.Session,
		Content: []proto.ContentBlock{proto.Text(question)}}, nil); err != nil {
		fmt.Fprintln(stderr, "tack run:", err)
		if pe, ok := errors.AsType[*proto.Error](err); ok {
			switch pe.Code {
			case proto.CodeHalted:
				return exitHalted
			case proto.CodeHeld:
				fmt.Fprintf(stderr, "tack: session %s is held for owner review; run `tack sessions attach %s` and /release\n", sess.Session, sess.Session)
			}
		}
		return exitError
	}
	var reason string
	for redials := 0; reason == ""; {
		select {
		case reason = <-done:
			continue
		case <-ctx.Done():
			if detached {
				fmt.Fprintf(stderr, "tack run: left session %s running in the daemon\n", sess.Session)
				return exitError
			}
			reason = <-done // the turn records its cancel and ends
			continue
		case <-cl.Done():
		}
		select {
		case reason = <-done: // the turn.end came before the connection closed
			continue
		default:
		}
		mu.Lock()
		if heard {
			redials = 0 // the last connection carried events: only drops in a row count
		}
		heard = false
		mu.Unlock()
		if redial == nil || redials == askRedials {
			fmt.Fprintf(stderr, "tack run: the connection to the daemon closed before session %s's turn ended\n", sess.Session)
			return exitError
		}
		redials++
		next, err := redial()
		if err != nil {
			fmt.Fprintf(stderr, "tack run: the connection to the daemon closed before session %s's turn ended, and connecting again failed: %v\n", sess.Session, err)
			return exitError
		}
		next.OnEvent = onEvent
		mu.Lock()
		from := last + 1
		mu.Unlock()
		if err := next.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sess.Session, FromSeq: from}, nil); err != nil {
			fmt.Fprintf(stderr, "tack run: subscribing again to session %s: %v\n", sess.Session, err)
			return exitError
		}
		fmt.Fprintf(stderr, "tack run: connected to the daemon again; session %s goes on from seq %d\n", sess.Session, from)
		cl = next
	}
	if !jsonOut && sess.Session != "" {
		fmt.Fprintf(stderr, "tack: session %s\n", sess.Session)
	}
	switch reason {
	case proto.StopEndTurn, proto.StopDone:
		return exitOK
	case proto.StopBudget:
		return exitBudget
	case proto.StopMaxTokens:
		return exitMaxTokens
	case proto.StopWindowFull:
		return exitWindowFull
	case proto.StopRepeatLoop, proto.StopCycleLoop:
		return exitRepeatLoop
	case proto.StopEnvironment:
		return exitPreflight
	case proto.StopHalted:
		return exitHalted
	case proto.StopHeld:
		mu.Lock()
		alreadyPrinted := sawHeld
		mu.Unlock()
		if !alreadyPrinted {
			fmt.Fprintf(stderr, "tack: session %s stopped: held for owner review (attach in the TUI and run /release)\n", sess.Session)
		}
		return exitError
	}
	return exitError
}

// gitRoot is the current directory's git root, or the current directory.
func gitRoot() string {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err == nil {
		return strings.TrimSpace(string(out))
	}
	wd, _ := os.Getwd()
	return filepath.Clean(wd)
}

// clientWorkspace is the workspace a --daemon or TUI run asks for: --workspace made absolute in this process's
// directory, or the git root of it (refusing an implicit fallback to $HOME or a directory overlapping tack's own
// config or state directory). The daemon runs in another directory, where a relative path would name something else.
func clientWorkspace(flag string) (string, error) {
	if flag == "" {
		ws := gitRoot()
		var cfgDir string
		if p, err := config.Path(); err == nil {
			cfgDir = filepath.Dir(p)
		}
		stateDir, _ := config.StateDir()
		if err := validateImplicitWorkspace(ws, cfgDir, stateDir); err != nil {
			return "", err
		}
		return ws, nil
	}
	return filepath.Abs(flag)
}

// validateImplicitWorkspace refuses $HOME and directories overlapping tack's config or state directory when no
// explicit -workspace flag was passed.
func validateImplicitWorkspace(ws, cfgDir, stateDir string) error {
	realWS := evalOrClean(ws)
	if home, err := os.UserHomeDir(); err == nil && home != "" && realWS == evalOrClean(home) {
		return fmt.Errorf("refusing to use home directory %s as the workspace; cd into a project directory or pass -workspace DIR", ws)
	}
	for _, dir := range []string{cfgDir, stateDir} {
		if dir == "" {
			continue
		}
		realDir := evalOrClean(dir)
		if within(realWS, realDir) || within(realDir, realWS) {
			return fmt.Errorf("refusing implicit workspace %s because it overlaps tack's directory %s; cd into a project directory or pass -workspace DIR", ws, dir)
		}
	}
	return nil
}

// newDaemonNote is what tack run says when a redial reached a daemon other than the one it lost (by PID), "" when it is
// the same one or either PID is unknown. The old daemon's turn ended with it: the new one's recovery closes it.
func newDaemonNote(oldPID, newPID int) string {
	if oldPID == 0 || newPID == 0 || oldPID == newPID {
		return ""
	}
	return fmt.Sprintf("tack run: a new daemon (pid %d) has taken over from pid %d; the turn the old one was running ended with it", newPID, oldPID)
}

// localToken is a random client token for a Core that lives and dies in this process (tack run without the daemon). It is the
// connection's credential on the in-memory pipe, and exists nowhere else.
func localToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// instructionsMode is how tack run loads the workspace's instruction file: the --instructions flag's value when the
// command line gives it (explicit), else "whole" when [run] instructions_head is on, from the profile or the file, so a
// plain run loads the file's budgeted head as the measured runs did (they passed --instructions whole with
// instructions_head on), else "" (none).
func instructionsMode(fs *flag.FlagSet, flagValue string, run *config.Run) (mode string, explicit bool) {
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "instructions" })
	if explicit {
		return flagValue, true
	}
	if run.InstructionsHead {
		return "whole", false
	}
	return "", false
}
