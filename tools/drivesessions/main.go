// Command drivesessions plays a person at tack: it runs a suite of scripted multi-turn conversations through a tack
// daemon of its own, each in plan mode in a fresh clone of a repository at a pinned commit, one prompt per turn, and
// writes where each session's log is. Its logs are what tools/replayinteractive replays
// (docs/design/proposal-interactive-profile-2026-12.md §6, step 2): sessions recorded on a build whose request.sent
// carries the request's wire bytes, with read-only tools only.
//
//		go run ./tools/drivesessions -config FILE -suite FILE -out DIR [-tack PATH] [-turn 20m] [-gap 0s] [-heartbeat 1m] [-history]
//
//	  - -config is the daemon's config.toml. Its state_dir must be set, and must not be tack's default state directory,
//	    so the driven sessions never mix with the owner's. Its [run] history must be off unless -history is given: the
//	    replay refuses a log that called history. Use profile = "bundle-v1" for logs the replay reads as its arm A, and
//	    -history with profile = "interactive-v1" for a live run of that profile, whose logs are not for the replay.
//	  - -suite is the conversations (parseSuite): each a repo, a rev and its prompts.
//	  - -out receives work/NAME, the clone each conversation runs in; daemon.log, when this command starts the daemon;
//	    and manifest.json, written after every conversation, naming each session and its events.jsonl.
//	  - -tack is the tack binary that starts the daemon when none is running at the state directory. A daemon this command
//	    started is shut down at the end; one that was already running is left as it was.
//
// It prints one gate cell per conversation and a VERDICT line: ok when every prompt ran, FAIL when a conversation
// stopped early (a turn past -turn, a halt, a lost connection), INCONCLUSIVE when it could not start.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/tools/gate"
)

func main() {
	cfgPath := flag.String("config", "", "the driver's daemon config.toml (its own state_dir)")
	suitePath := flag.String("suite", "", "the conversations to run")
	outDir := flag.String("out", "", "where the clones, daemon.log and manifest.json go")
	tackBin := flag.String("tack", "tack", "the tack binary that starts the daemon")
	turnCap := flag.Duration("turn", 20*time.Minute, "the most one turn may take before it is cancelled")
	gap := flag.Duration("gap", 0, "the pause between a turn's end and the next prompt")
	heartbeat := flag.Duration("heartbeat", time.Minute, "how often a running turn writes a progress line")
	history := flag.Bool("history", false, "allow [run] history (interactive-v1): the logs are then not for tools/replayinteractive")
	flag.Parse()
	if *cfgPath == "" || *suitePath == "" || *outDir == "" || *heartbeat <= 0 || *turnCap <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	cells, err := run(*cfgPath, *suitePath, *outDir, *tackBin, *history, driveOptions{TurnCap: *turnCap, Gap: *gap, Heartbeat: *heartbeat, Started: time.Now()})
	if err != nil {
		cells = append(cells, gate.Cell{Name: "setup", Outcome: gate.Inconclusive, Detail: err.Error()})
	}
	os.Exit(gate.Print(os.Stdout, "drivesessions", cells).Exit)
}

// manifest is manifest.json: the run, and each conversation with its session's log.
type manifest struct {
	Started       time.Time `json:"started"`
	Finished      time.Time `json:"finished,omitzero"`
	Config        string    `json:"config"`
	StateDir      string    `json:"state_dir"`
	Profile       string    `json:"profile"`
	Settings      []string  `json:"settings"` // the [run] settings on, after the profile
	DaemonVersion string    `json:"daemon_version"`
	Conversations []struct {
		convResult
		Events string `json:"events"` // the session's events.jsonl
	} `json:"conversations"`
}

func run(cfgPath, suitePath, outDir, tackBin string, allowHistory bool, opt driveOptions) ([]gate.Cell, error) {
	cfgPath, err := filepath.Abs(cfgPath) // the daemon is given it, and runs from another directory
	if err != nil {
		return nil, err
	}
	cfg, err := config.LoadSession(cfgPath) // the daemon it starts loads it so
	if err != nil {
		return nil, err
	}
	if err := checkConfig(cfg, allowHistory); err != nil {
		return nil, fmt.Errorf("%s: %w", cfgPath, err)
	}
	b, err := os.ReadFile(suitePath)
	if err != nil {
		return nil, err
	}
	suite, err := parseSuite(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", suitePath, err)
	}
	if outDir, err = filepath.Abs(outDir); err != nil {
		return nil, err
	}
	workspaces := make([]string, len(suite))
	for i, c := range suite { // every clone before the first request, so a bad rev fails in seconds, not an hour in
		if workspaces[i], err = checkout(c, filepath.Join(outDir, "work", c.Name)); err != nil {
			return nil, fmt.Errorf("conversation %s: %w", c.Name, err)
		}
	}

	var exited chan struct{} // closed when a daemon this command started has exited; nil when it started none
	spawn := func() error {
		logf, err := os.Create(filepath.Join(outDir, "daemon.log"))
		if err != nil {
			return err
		}
		cmd := exec.Command(tackBin, "daemon", "run", "-config", cfgPath)
		cmd.Stdout, cmd.Stderr = logf, logf
		if err := cmd.Start(); err != nil {
			logf.Close()
			return err
		}
		exited = make(chan struct{})
		go func() { cmd.Wait(); logf.Close(); close(exited) }()
		return nil
	}
	conn, err := daemon.Dial(cfg.StateDir, proto.ClientInfo{Name: "drivesessions", Version: "0"}, spawn, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	defer func() {
		if exited == nil {
			conn.Close()
			return
		}
		fmt.Fprintln(os.Stderr, "drivesessions: shutting down the daemon it started")
		_ = conn.Call(proto.MethodDaemonShutdown, proto.DaemonShutdownParams{}, nil)
		conn.Close()
		select {
		case <-exited:
		case <-time.After(cfg.Daemon.ShutdownGrace.Duration + time.Minute):
			fmt.Fprintln(os.Stderr, "drivesessions: the daemon it started has not exited; see daemon.log")
		}
	}()
	events := make(chan proto.SessionEventParams, 4096)
	conn.OnEvent = func(p proto.SessionEventParams) {
		if p.Event.Type != proto.EvAssistantDelta { // live-only text, many per reply, and nothing the driver reads
			events <- p
		}
	}
	go func() { <-conn.Done(); close(events) }() // Done comes after the last OnEvent

	m := manifest{Started: opt.Started, Config: cfgPath, StateDir: cfg.StateDir, Profile: cfg.Run.Profile, Settings: cfg.Run.On(),
		DaemonVersion: conn.Init.Daemon.Version}
	var cells []gate.Cell
	for i, c := range suite {
		opt.Index = fmt.Sprintf("%d/%d", i+1, len(suite))
		res := driveConversation(conn.Client, events, c, workspaces[i], opt, os.Stderr)
		entry := struct {
			convResult
			Events string `json:"events"`
		}{convResult: res}
		if res.Session != "" {
			entry.Events = filepath.Join(cfg.StateDir, "sessions", string(res.Session), "events.jsonl")
		}
		m.Conversations = append(m.Conversations, entry)
		if err := writeManifest(outDir, m); err != nil {
			return cells, err
		}
		cells = append(cells, cell(res, len(c.Prompts)))
		if res.fatal {
			break
		}
	}
	m.Finished = time.Now()
	return cells, writeManifest(outDir, m)
}

// checkConfig refuses a config whose sessions would land in the owner's store, or, unless allowHistory, whose logs the
// replay cannot read.
func checkConfig(cfg *config.Config, allowHistory bool) error {
	def, err := config.StateDir()
	if err != nil {
		return err
	}
	if cfg.StateDir == "" || filepath.Clean(cfg.StateDir) == filepath.Clean(def) {
		return errors.New("state_dir must name a directory of the driver's own, not tack's default: the driven sessions must not mix with the owner's")
	}
	if cfg.Run.History && !allowHistory {
		return errors.New("[run] history is on: the replay refuses a log that called history; use profile = \"bundle-v1\", or -history for a run not meant for the replay")
	}
	return nil
}

// checkout makes dir a clone of c.Repo at c.Rev, or checks that it already is one, clean. The source repository is
// only read.
func checkout(c conversation, dir string) (string, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	want, err := git("-C", c.Repo, "rev-parse", "--verify", c.Rev+"^{commit}")
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return "", err
		}
		if _, err := git("clone", "-q", "--no-checkout", c.Repo, dir); err != nil {
			return "", err
		}
		if _, err := git("-C", dir, "-c", "advice.detachedHead=false", "checkout", "-q", "--detach", want); err != nil {
			return "", err
		}
	}
	head, err := git("-C", dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if head != want {
		return "", fmt.Errorf("%s is at %s, not %s; remove it to clone again", dir, head, want)
	}
	if st, err := git("-C", dir, "status", "--porcelain"); err != nil || st != "" {
		return "", fmt.Errorf("%s has changes; remove it to clone again: %s", dir, st)
	}
	return dir, nil
}

func writeManifest(outDir string, m manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(outDir, "manifest.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(outDir, "manifest.json"))
}

// cell is a conversation's gate line.
func cell(res convResult, prompts int) gate.Cell {
	c := gate.Cell{Name: res.Name, Outcome: gate.OK}
	stops, peak := make([]string, len(res.Turns)), 0
	for i, t := range res.Turns {
		stops[i] = t.Stop
		peak = max(peak, t.PeakPrompt)
	}
	c.Fields = []gate.Field{gate.F("session", res.Session), gate.F("turns", fmt.Sprintf("%d/%d", len(res.Turns), prompts)),
		gate.F("stops", strings.Join(stops, ",")), gate.F("peak_prompt", peak)}
	if res.Err != "" {
		c.Outcome, c.Detail = gate.Fail, res.Err
	}
	return c
}
