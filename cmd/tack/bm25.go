package main

import (
	"context"
	"io"
	"path/filepath"
	"sync"

	"github.com/townsendmerino/tack/internal/tools"
	"github.com/townsendmerino/tack/internal/window"
)

// bm25Engine is what a fallback BM25 index answers when [ken] is not configured (or for first-turn injection and
// repository maps): search, structural spans (which satisfy window.InjectIndex and window.MapIndex), and Close.
type bm25Engine interface {
	tools.Searcher
	tools.Symbols
	io.Closer
}

// bm25Pool shares one open BM25 index per workspace root across the internal consumers that ask for one (current_symbol,
// summary_retrieve, inject_context and repo_map), closing the underlying engine once its last lease closes.
type bm25Pool struct {
	open func(ctx context.Context, root, setting string) (bm25Engine, error)

	mu      sync.Mutex
	entries map[string]*bm25Entry
}

type bm25Entry struct {
	ready chan struct{} // closed once open returns
	eng   bm25Engine
	refs  int // under pool.mu; at least 1 while in pool.entries after ready closes
}

type bm25Lease struct {
	bm25Engine
	closeOnce sync.Once
	onClose   func() error
}

func (l *bm25Lease) Close() error {
	var err error
	l.closeOnce.Do(func() { err = l.onClose() })
	return err
}

func newBM25Pool(open func(ctx context.Context, root, setting string) (bm25Engine, error)) *bm25Pool {
	return &bm25Pool{open: open, entries: map[string]*bm25Entry{}}
}

func (p *bm25Pool) acquire(ctx context.Context, root, setting string) (*bm25Lease, error) {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	p.mu.Lock()
	for {
		e, ok := p.entries[root]
		if !ok {
			e = &bm25Entry{ready: make(chan struct{})}
			p.entries[root] = e
			p.mu.Unlock()

			eng, err := p.open(ctx, root, setting)
			p.mu.Lock()
			if err != nil {
				delete(p.entries, root)
				close(e.ready)
				p.mu.Unlock()
				return nil, err
			}
			e.eng, e.refs = eng, 1
			close(e.ready)
			p.mu.Unlock()
			return p.lease(root, e), nil
		}
		select {
		case <-e.ready:
			e.refs++
			p.mu.Unlock()
			return p.lease(root, e), nil
		default:
			ready := e.ready
			p.mu.Unlock()
			select {
			case <-ready:
				p.mu.Lock()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
}

func (p *bm25Pool) lease(root string, e *bm25Entry) *bm25Lease {
	return &bm25Lease{
		bm25Engine: e.eng,
		onClose:    func() error { return p.release(root, e) },
	}
}

func (p *bm25Pool) release(root string, e *bm25Entry) error {
	p.mu.Lock()
	e.refs--
	if e.refs > 0 {
		p.mu.Unlock()
		return nil
	}
	delete(p.entries, root)
	eng := e.eng
	p.mu.Unlock()
	return eng.Close()
}

func (p *bm25Pool) openSpans(ctx context.Context, root string) (tools.Symbols, error) {
	return p.acquire(ctx, root, "current_symbol")
}

func (p *bm25Pool) openRetrieve(ctx context.Context, root string) (tools.Searcher, error) {
	return p.acquire(ctx, root, "summary_retrieve")
}

func (p *bm25Pool) openInject(ctx context.Context, root string) (window.InjectIndex, error) {
	return p.acquire(ctx, root, "inject_context")
}

func (p *bm25Pool) openRepoMap(ctx context.Context, root string) (window.MapIndex, error) {
	return p.acquire(ctx, root, "repo_map")
}
