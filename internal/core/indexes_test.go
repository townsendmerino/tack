package core

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type trackedIndex struct {
	aSpans
	closes *atomic.Int32
	closed atomic.Bool
}

func (ix *trackedIndex) Search(_ context.Context, query string, _ int) ([]tools.Hit, error) {
	if ix.closed.Load() {
		return nil, os.ErrClosed
	}
	return []tools.Hit{{File: "a.go", StartLine: 3, EndLine: 5, Text: "func A() int { return 1 } // " + query, Hash: "h1", Score: 1, Rank: 1, Gen: 1}}, nil
}

func (ix *trackedIndex) SymbolAt(ctx context.Context, path string, line int) ([]tools.Def, error) {
	if ix.closed.Load() {
		return nil, os.ErrClosed
	}
	return ix.aSpans.SymbolAt(ctx, path, line)
}

func (ix *trackedIndex) Definition(_ context.Context, name string) ([]tools.Def, error) {
	if ix.closed.Load() {
		return nil, os.ErrClosed
	}
	return []tools.Def{{File: "a.go", Name: name, Kind: "func", StartLine: 3, EndLine: 5}}, nil
}

func (ix *trackedIndex) Close() error {
	if ix.closed.CompareAndSwap(false, true) {
		ix.closes.Add(1)
	}
	return nil
}

// TestSweepIndexesEvictsIdleAndReopensOnNextTurn verifies that a workspace's searcher, symbol view and @-completer stay
// warm before IndexIdle, close once idle past IndexIdle, and transparently reopen when an existing session runs a later
// turn.
func TestSweepIndexesEvictsIdleAndReopensOnNextTurn(t *testing.T) {
	clk := newFakeClock()
	var opens, closes atomic.Int32
	script := goinfertest.NewScripted("m", 16384,
		goinfertest.Calls("", "s1", "search", `{"query":"A"}`),
		goinfertest.Calls("", "y1", "symbol", `{"name":"A"}`),
		goinfertest.Says("turn 1"),
		goinfertest.Calls("", "s2", "search", `{"query":"A"}`),
		goinfertest.Calls("", "y2", "symbol", `{"name":"A"}`),
		goinfertest.Says("turn 2"),
	)
	f := newFixtureSet(t, script, func(o *Options) {
		o.IndexIdle = 15 * time.Minute
		o.Now = clk.Now
		o.OpenSearcher = func(context.Context, string) (tools.Searcher, error) {
			opens.Add(1)
			return &trackedIndex{closes: &closes}, nil
		}
	})
	ws := gitWorkspace(t, "")
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n\nfunc A() int {\n\treturn 1\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid, err := f.sessionIn(t, ws, proto.ModePlan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	var comp proto.WorkspaceCompleteResult
	if err := f.client.Call(proto.MethodWorkspaceComplete, proto.WorkspaceCompleteParams{Session: sid, Query: "a.go"}, &comp); err != nil || len(comp.Items) == 0 {
		t.Fatalf("complete: %+v, %v", comp, err)
	}

	if err := f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid,
		Content: []proto.ContentBlock{proto.Text("Find A.")}}, nil); err != nil {
		t.Fatal(err)
	}
	f.waitTurnEnd(t)
	if opens.Load() != 1 || closes.Load() != 0 {
		t.Fatalf("after turn 1: opens=%d closes=%d, want 1 and 0", opens.Load(), closes.Load())
	}

	clk.Advance(10 * time.Minute)
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 0 {
		t.Fatalf("evicted before IndexIdle: closes=%d", closes.Load())
	}

	clk.Advance(6 * time.Minute)
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 1 {
		t.Fatalf("after IndexIdle: closes=%d, want 1", closes.Load())
	}
	f.core.mu.Lock()
	nComp := len(f.core.completers)
	f.core.mu.Unlock()
	if nComp != 0 {
		t.Fatalf("completers after idle sweep = %d, want 0", nComp)
	}

	// Turn 2 on the same live session must reopen the evicted engine and succeed without error results.
	if err := f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid,
		Content: []proto.ContentBlock{proto.Text("Find A again.")}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, ev := range f.waitTurnEnd(t) {
		if v, _ := ev.Decode(); v != nil {
			if fin, ok := v.(proto.ToolFinished); ok && fin.Outcome == proto.OutcomeError {
				t.Fatalf("tool %s failed after reopen: %+v", fin.ID, fin)
			}
		}
	}
	if opens.Load() != 2 || closes.Load() != 1 {
		t.Fatalf("after turn 2 reopen: opens=%d closes=%d, want 2 and 1", opens.Load(), closes.Load())
	}
	if err := f.core.Close(); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 2 {
		t.Fatalf("after Core.Close: closes=%d, want 2", closes.Load())
	}
}

// TestSweepIndexesSkipsWorkspaceWithRunningTurn verifies that an active turn keeps its workspace's index pinned across
// sweeps even when the turn runs longer than IndexIdle, and refreshes the idle clock when the turn ends.
func TestSweepIndexesSkipsWorkspaceWithRunningTurn(t *testing.T) {
	clk := newFakeClock()
	var opens, closes atomic.Int32
	inModel := make(chan struct{})
	releaseModel := make(chan struct{})
	inner := goinfertest.NewScripted("m", 16384, goinfertest.Says("done"))
	var once sync.Once
	blocking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/messages") {
			once.Do(func() { close(inModel) })
			<-releaseModel
		}
		inner.ServeHTTP(w, r)
	})
	f := newFixtureSet(t, blocking, func(o *Options) {
		o.IndexIdle = 5 * time.Minute
		o.Now = clk.Now
		o.OpenSearcher = func(context.Context, string) (tools.Searcher, error) {
			opens.Add(1)
			return &trackedIndex{closes: &closes}, nil
		}
	})
	ws := gitWorkspace(t, "")
	sid, err := f.sessionIn(t, ws, proto.ModePlan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid,
		Content: []proto.ContentBlock{proto.Text("Wait.")}}, nil); err != nil {
		t.Fatal(err)
	}
	<-inModel

	clk.Advance(30 * time.Minute)
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 0 {
		t.Fatalf("evicted while turn was running: closes=%d", closes.Load())
	}
	close(releaseModel)
	f.waitTurnEnd(t)

	// Turn end refreshed the root's timestamp: 4 minutes later (< 5m IndexIdle) it is still warm.
	clk.Advance(4 * time.Minute)
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 0 {
		t.Fatalf("evicted before full IndexIdle after turn end: closes=%d", closes.Load())
	}
	clk.Advance(2 * time.Minute)
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 1 {
		t.Fatalf("not evicted once idle past IndexIdle: closes=%d", closes.Load())
	}
}

// TestSweepIndexesReleasesRootBeforeTurnEnd verifies that a turn releases its workspace-root hold and stamps the
// workspace's idle clock before turn.end reaches subscribers, rather than waiting for the turn goroutine's afterTurn
// work to finish. Otherwise a sweep after waitTurnEnd either sees the root still pinned or gets its idle clock reset
// by a delayed defer releaseRoot.
func TestSweepIndexesReleasesRootBeforeTurnEnd(t *testing.T) {
	clk := newFakeClock()
	var closes atomic.Int32
	inModel := make(chan struct{})
	releaseModel := make(chan struct{})
	inner := goinfertest.NewScripted("m", 16384, goinfertest.Says("done"))
	var once sync.Once
	blocking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/messages") {
			once.Do(func() { close(inModel) })
			<-releaseModel
		}
		inner.ServeHTTP(w, r)
	})
	f := newFixtureSet(t, blocking, func(o *Options) {
		o.IndexIdle = 5 * time.Minute
		o.Now = clk.Now
		o.OpenSearcher = func(context.Context, string) (tools.Searcher, error) {
			return &trackedIndex{closes: &closes}, nil
		}
	})
	ws := gitWorkspace(t, "")
	sid, err := f.sessionIn(t, ws, proto.ModePlan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid,
		Content: []proto.ContentBlock{proto.Text("Wait.")}}, nil); err != nil {
		t.Fatal(err)
	}
	<-inModel

	// Queue undelivered steering and pause afterTurn's followup.queued append so the turn goroutine is guaranteed not to
	// have exited yet when waitTurnEnd returns.
	inAfterTurn := make(chan struct{})
	releaseAfterTurn := make(chan struct{})
	s := f.sessionOf(t, sid)
	s.beforeAside = func(typ proto.EventType) error {
		if typ == proto.EvFollowupQueued {
			s.beforeAside = nil
			close(inAfterTurn)
			<-releaseAfterTurn
		}
		return nil
	}
	t.Cleanup(func() {
		select {
		case <-releaseAfterTurn:
		default:
			close(releaseAfterTurn)
		}
	})
	if err := f.client.Call(proto.MethodSessionSteer, proto.SessionSteerParams{Session: sid,
		Content: []proto.ContentBlock{proto.Text("leftover steering")}}, nil); err != nil {
		t.Fatal(err)
	}

	clk.Advance(30 * time.Minute)
	close(releaseModel)
	f.waitTurnEnd(t)
	<-inAfterTurn

	// Turn end already released the root at T0+30m even though afterTurn is still blocked: 4m later it is still warm,
	// and 6m later it is evicted.
	clk.Advance(4 * time.Minute)
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 0 {
		t.Fatalf("evicted before full IndexIdle after turn end: closes=%d", closes.Load())
	}
	clk.Advance(2 * time.Minute)
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if closes.Load() != 1 {
		t.Fatalf("not evicted once idle past IndexIdle while afterTurn still running: closes=%d", closes.Load())
	}
	close(releaseAfterTurn)
}

// TestDeletedWorktreeClosesIndexesWithoutWaitingForTTL verifies that removing an ephemeral git worktree directory
// frees its cached searcher, fallback retriever and spans immediately on sweep (or at turn end), even when IndexIdle
// is disabled or has not elapsed.
func TestDeletedWorktreeClosesIndexesWithoutWaitingForTTL(t *testing.T) {
	clk := newFakeClock()
	var searchCloses, retrieveCloses, spanCloses atomic.Int32
	const wrong = `{"path":"a.go","old_string":"return 1;","new_string":"return 2"}`
	script := goinfertest.NewScripted("m", 16384,
		goinfertest.Calls("", "r0", "read", `{"path":"a.go"}`),
		goinfertest.Calls("", "e1", "edit", wrong),
		goinfertest.Calls("", "r1", "read", `{"path":"a.go"}`),
		goinfertest.Calls("", "e2", "edit", wrong),
		goinfertest.Says("done"),
	)
	f := newFixtureSet(t, script, func(o *Options) {
		o.IndexIdle = 0 // time-based eviction off; a gone directory still releases
		o.Now = clk.Now
		o.EditTask, o.CurrentSymbol = true, true
		o.Summarize, o.SummaryRetrieve = true, 10
		o.Edit = func(root string, _ sandbox.Target) (EditKit, error) {
			return EditKit{Shell: noShell{}, Engine: &perms.Engine{Root: root, Sandboxed: true}}, nil
		}
		o.OpenRetrieve = func(context.Context, string) (tools.Searcher, error) {
			return &trackedIndex{closes: &retrieveCloses}, nil
		}
		o.OpenSpans = func(context.Context, string) (tools.Symbols, error) {
			return &trackedIndex{closes: &spanCloses}, nil
		}
	})
	wt, err := os.MkdirTemp(t.TempDir(), "wt-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package a\n\nfunc A() int {\n\treturn 1\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid, err := f.sessionIn(t, wt, proto.ModeAuto)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sid,
		Content: []proto.ContentBlock{proto.Text("Edit A.")}}, nil); err != nil {
		t.Fatal(err)
	}
	f.waitTurnEnd(t)
	if retrieveCloses.Load() != 0 || spanCloses.Load() != 0 {
		t.Fatalf("closed while worktree still exists: retrieve=%d spans=%d", retrieveCloses.Load(), spanCloses.Load())
	}

	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if err := f.core.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if retrieveCloses.Load() != 1 || spanCloses.Load() != 1 || searchCloses.Load() != 0 {
		t.Fatalf("after removing worktree and sweeping: retrieve=%d spans=%d, want 1 and 1", retrieveCloses.Load(), spanCloses.Load())
	}
}
