package main

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/kensearch"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/store"
)

type countedBM25 struct {
	bm25Engine
	closes *atomic.Int32
}

func (c *countedBM25) Close() error {
	c.closes.Add(1)
	return c.bm25Engine.Close()
}

// TestCoreOptionsSharesFallbackBM25ThroughCore drives coreOptions through a real Core with [ken] off and all four
// fallback BM25 consumers active (summary_retrieve, inject_context, repo_map, and current_symbol on a repeated failed
// edit). One BM25 engine is opened for the workspace, injection and repo_map closing their turn-1 leases do not close
// it under summary_retrieve and current_symbol, and Core.Close closes the underlying engine once.
func TestCoreOptionsSharesFallbackBM25ThroughCore(t *testing.T) {
	ws := t.TempDir()
	if _, err := gitOut(ws, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n\nfunc Alpha() int {\n\treturn 1\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const wrong = `{"path":"a.go","old_string":"return 1;","new_string":"return 2"}`
	srv := httptest.NewServer(goinfertest.NewScripted("qwen2.5-7b-instruct-q4_k_m", 16384,
		goinfertest.Calls("", "r0", "read", `{"path":"a.go"}`),
		goinfertest.Calls("", "e1", "edit", wrong),
		goinfertest.Calls("", "r1", "read", `{"path":"a.go"}`),
		goinfertest.Calls("", "e2", "edit", wrong),
		goinfertest.Says("stopped"),
	))
	t.Cleanup(srv.Close)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgBody := "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"" + srv.URL + "\"\n" +
		"[run]\nprofile = \"none\"\nsummarize = true\nsummary_retrieve = true\ninject_context = true\nrepo_map = true\ncurrent_symbol = true\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	var opens, closes atomic.Int32
	pool := newBM25Pool(func(ctx context.Context, root, _ string) (bm25Engine, error) {
		opens.Add(1)
		s, err := kensearch.Open(ctx, root, kensearch.Options{Mode: "bm25", Log: io.Discard})
		if err != nil {
			return nil, err
		}
		return &countedBM25{bm25Engine: s, closes: &closes}, nil
	})
	opts := coreOptionsWithBM25(cfg, "m", stateDir, st, nil, io.Discard, pool)
	opts.ClientToken = "tok"
	opts.Edit = func(root string, _ sandbox.Target) (core.EditKit, error) {
		return core.EditKit{Shell: fixedShell{}, Engine: &perms.Engine{Root: root, Sandboxed: true}}, nil
	}

	c := core.New(context.Background(), opts)
	code := drive(context.Background(), c, "tok", ws, "Update Alpha.", proto.ModeAuto, false, io.Discard, io.Discard)
	if code != exitOK {
		t.Fatalf("drive exit %d, want %d", code, exitOK)
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("BM25 opens during turn = %d, want 1", got)
	}
	if got := closes.Load(); got != 0 {
		t.Fatalf("BM25 closes while Core holds summary_retrieve and current_symbol = %d, want 0", got)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if got := closes.Load(); got != 1 {
		t.Fatalf("BM25 closes after Core.Close = %d, want 1", got)
	}
}

func TestBM25PoolCoalescesConcurrentOpensAndReleasesAtZero(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var opens, closes atomic.Int32
	entered := make(chan struct{})
	releaseOpen := make(chan struct{})
	var once sync.Once
	pool := newBM25Pool(func(ctx context.Context, root, _ string) (bm25Engine, error) {
		opens.Add(1)
		once.Do(func() { close(entered) })
		<-releaseOpen
		s, err := kensearch.Open(ctx, root, kensearch.Options{Mode: "bm25", Log: io.Discard})
		if err != nil {
			return nil, err
		}
		return &countedBM25{bm25Engine: s, closes: &closes}, nil
	})

	const n = 4
	leases := make([]io.Closer, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			leases[i], errs[i] = pool.acquire(context.Background(), ws, "test")
		})
		if i == 0 {
			<-entered
		}
	}
	close(releaseOpen)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("lease %d: %v", i, err)
		}
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("concurrent opens = %d, want 1", got)
	}
	for i := range n - 1 {
		_ = leases[i].Close()
		_ = leases[i].Close() // idempotent
	}
	if got := closes.Load(); got != 0 {
		t.Fatalf("closed with 1 lease still live: closes = %d", got)
	}
	_ = leases[n-1].Close()
	if got := closes.Load(); got != 1 {
		t.Fatalf("closes after last lease = %d, want 1", got)
	}
}

func TestDaemonCoreOptionsWiresIndexIdle(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	body := "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\n[daemon]\nindex_idle = \"7m\"\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadSession(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := coreOptions(cfg, "m", t.TempDir(), nil, nil, io.Discard).IndexIdle; got != 0 {
		t.Fatalf("one-shot coreOptions IndexIdle = %s, want 0", got)
	}
	if got := daemonCoreOptions(cfg, p, t.TempDir(), nil, io.Discard).IndexIdle; got != 7*time.Minute {
		t.Fatalf("daemonCoreOptions IndexIdle = %s, want 7m", got)
	}
}
