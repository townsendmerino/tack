package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/store"
	usagetable "github.com/townsendmerino/tack/internal/usage"
)

// fakeDaemonCmd is `tack daemon --fake <fixture> [-state-dir DIR]` (DESIGN §11.10): a real daemon over a temporary (or
// named) state directory seeded with one or more recorded session event logs, backed by a deterministic fake model
// source, for UI tests, TUI previews and desktop app previews without a model server.
func fakeDaemonCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon --fake", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fixture := fs.String("fake", "", "path to an events.jsonl fixture file or a directory of fixtures")
	stateDirFlag := fs.String("state-dir", "", "state directory to serve from (default: a temporary directory, removed on exit)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *fixture == "" {
		fmt.Fprintln(stderr, "usage: tack daemon --fake <fixture> [-state-dir DIR]")
		return exitUsage
	}
	stateDir := *stateDirFlag
	if stateDir == "" {
		// Short path under /tmp so the Unix domain socket fits macOS's 104-byte limit.
		dir, err := os.MkdirTemp("/tmp", "tackfake-")
		if err != nil {
			fmt.Fprintln(stderr, "tack daemon --fake:", err)
			return exitError
		}
		defer os.RemoveAll(dir)
		stateDir = dir
	} else {
		abs, err := filepath.Abs(stateDir)
		if err != nil {
			fmt.Fprintln(stderr, "tack daemon --fake:", err)
			return exitError
		}
		stateDir = abs
	}

	ids, err := seedFakeStore(stateDir, *fixture)
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon --fake:", err)
		return exitError
	}
	fmt.Fprintf(stdout, "state_dir=%s\nsocket=%s\nsessions=%s\n",
		stateDir, daemon.SocketPath(stateDir), strings.Join(sessionIDStrings(ids), ","))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runFakeDaemon(ctx, stateDir, stderr)
}

func runFakeDaemon(ctx context.Context, stateDir string, stderr io.Writer) int {
	stderr = daemon.SyncWriter(stderr)
	err := daemon.Run(ctx, daemon.RunOptions{
		StateDir: stateDir,
		Version:  version,
		Grace:    2 * time.Second,
		Log:      stderr,
		NewCore: func(coreCtx context.Context, token string, shutdown func()) (*core.Core, error) {
			st, err := store.Open(stateDir)
			if err != nil {
				return nil, err
			}
			opts := core.Options{
				Store:       st,
				Version:     version,
				ClientToken: token,
				Shutdown:    shutdown,
				Servers:     []string{"fake@local"},
				Source:      func(string) (models.Source, error) { return &fakeSource{}, nil },
				Budget: loop.Budget{
					MaxRequests:      25,
					MaxToolCalls:     40,
					MaxWall:          5 * time.Minute,
					MaxTokens:        16384,
					TurnTokens:       64000,
					MaxErrors:        5,
					SessionTokens:    200000,
					SessionToolCalls: 200,
				},
			}
			if uc, err := usagetable.OpenCache(stateDir, st); err == nil {
				opts.Usage = uc
				go func() { <-coreCtx.Done(); uc.Close() }()
			}
			return core.New(coreCtx, opts), nil
		},
	})
	if _, ok := errors.AsType[*daemon.HeldError](err); ok {
		fmt.Fprintf(stderr, "tack daemon --fake: %v\n", err)
		return exitOK
	}
	if err != nil {
		fmt.Fprintln(stderr, "tack daemon --fake:", err)
		return exitError
	}
	return exitOK
}

// seedFakeStore opens a store at stateDir and imports one events.jsonl file or every fixture in a directory.
func seedFakeStore(stateDir, fixture string) ([]proto.SessionID, error) {
	st, err := store.Open(stateDir)
	if err != nil {
		return nil, err
	}
	files, err := collectFixtureFiles(fixture)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no .jsonl fixture files found at %s", fixture)
	}
	var ids []proto.SessionID
	now := time.Now()
	for i, path := range files {
		raw, err := validateFixtureLog(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		id := fixtureSessionID(path, now.Add(time.Duration(i)*time.Millisecond))
		dest := filepath.Join(st.Root(), "sessions", string(id), "events.jsonl")
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dest, raw, 0o600); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func collectFixtureFiles(fixture string) ([]string, error) {
	info, err := os.Stat(fixture)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []string{fixture}, nil
	}
	var files []string
	err = filepath.WalkDir(fixture, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".jsonl") {
			files = append(files, p)
		}
		return nil
	})
	return files, err
}

func validateFixtureLog(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	lineNo := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		lineNo++
		var ev proto.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		if lineNo == 1 && ev.Type != proto.EvSessionCreated {
			return nil, fmt.Errorf("line 1: expected %s, got %s", proto.EvSessionCreated, ev.Type)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if lineNo == 0 {
		return nil, errors.New("fixture is empty")
	}
	return b, nil
}

// fixtureSessionID reuses the parent directory name when it is already a valid session ID (e.g. sessions/<id>/events.jsonl),
// or mints a fresh session ID otherwise.
func fixtureSessionID(path string, now time.Time) proto.SessionID {
	parent := proto.SessionID(filepath.Base(filepath.Dir(path)))
	if store.ValidSessionID(parent) {
		return parent
	}
	return store.NewSessionID(now)
}

func sessionIDStrings(ids []proto.SessionID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return out
}

// fakeSource is a deterministic in-process model source and server for tack daemon --fake.
type fakeSource struct{}

func (f *fakeSource) Ensure(context.Context) (server.Server, error) { return f, nil }
func (f *fakeSource) Model() string                                 { return "fake" }
func (f *fakeSource) Window() int                                   { return 16384 }
func (f *fakeSource) Touch()                                        {}
func (f *fakeSource) Close() error                                  { return nil }
func (f *fakeSource) Name() string                                  { return "fake@local" }

func (f *fakeSource) Stream(_ context.Context, req server.Request, onDelta func(server.Delta)) (*server.Response, error) {
	reply := "fake daemon: ok"
	for _, msg := range slices.Backward(req.Messages) {
		if msg.Role != server.User {
			continue
		}
		for _, b := range msg.Content {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				reply = "fake daemon: received " + strings.TrimSpace(b.Text)
				break
			}
		}
		break
	}
	if onDelta != nil {
		onDelta(server.Delta{Index: 0, Kind: "text", Text: reply})
	}
	return &server.Response{
		Content:    []proto.ModelBlock{{Type: "text", Text: reply}},
		StopReason: "end_turn",
		Usage:      server.Usage{InputTokens: 64, OutputTokens: 16, Wall: time.Millisecond},
	}, nil
}

func (f *fakeSource) CountTokens(_ context.Context, _ server.Request) (int, error) {
	return 64, nil
}

func (f *fakeSource) Models(_ context.Context) ([]server.ModelInfo, error) {
	return []server.ModelInfo{{ID: "fake", ContextWindow: 16384}}, nil
}
