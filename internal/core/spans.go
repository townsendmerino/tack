package core

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/townsendmerino/tack/internal/tools"
)

// lazySpans is a tools.Symbols that opens its index at its first use, so a session that never needs a span pays
// nothing for it (Options.OpenSpans: ken's index over a large workspace takes seconds to build). A failed open is kept:
// every later call returns the same error at once. An open index closed by an idle sweep reopens on its next call.
type lazySpans struct {
	root string
	open func(ctx context.Context, root string) (tools.Symbols, error)
	now  func() time.Time

	mu       sync.Mutex
	s        tools.Symbols
	err      error
	inFlight int
	lastUsed time.Time
	closed   bool
}

func (l *lazySpans) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// acquire returns the open index, opening it on the first call, with a release that drops its in-flight hold.
func (l *lazySpans) acquire(ctx context.Context) (tools.Symbols, func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, nil, ErrClosed
	}
	if l.s == nil && l.err == nil {
		l.s, l.err = l.open(ctx, l.root)
	}
	if l.err != nil {
		return nil, nil, l.err
	}
	l.inFlight++
	l.lastUsed = l.clock()
	return l.s, l.release, nil
}

func (l *lazySpans) release() {
	l.mu.Lock()
	l.inFlight--
	l.lastUsed = l.clock()
	l.mu.Unlock()
}

func (l *lazySpans) evict(cutoff time.Time, force bool) error {
	l.mu.Lock()
	if l.s == nil || l.inFlight > 0 || (!force && l.lastUsed.After(cutoff)) {
		l.mu.Unlock()
		return nil
	}
	old := l.s
	l.s = nil
	l.mu.Unlock()
	if c, ok := old.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// Close closes the index if it was opened and is an io.Closer.
func (l *lazySpans) Close() error {
	l.mu.Lock()
	l.closed = true
	old := l.s
	l.s = nil
	l.mu.Unlock()
	if c, ok := old.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

func (l *lazySpans) Definition(ctx context.Context, name string) ([]tools.Def, error) {
	s, rel, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return s.Definition(ctx, name)
}

func (l *lazySpans) Outline(ctx context.Context, path string) ([]tools.Def, error) {
	s, rel, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return s.Outline(ctx, path)
}

func (l *lazySpans) Callers(ctx context.Context, name string) ([]tools.Site, error) {
	s, rel, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return s.Callers(ctx, name)
}

func (l *lazySpans) Callees(ctx context.Context, name string) ([]tools.Site, error) {
	s, rel, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return s.Callees(ctx, name)
}

func (l *lazySpans) TestsFor(ctx context.Context, name string) ([]tools.TestSite, error) {
	s, rel, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return s.TestsFor(ctx, name)
}

func (l *lazySpans) SymbolAt(ctx context.Context, path string, line int) ([]tools.Def, error) {
	s, rel, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return s.SymbolAt(ctx, path, line)
}

func (l *lazySpans) Sync(ctx context.Context, paths []string) (bool, error) {
	s, rel, err := l.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer rel()
	return s.Sync(ctx, paths)
}

var _ tools.Symbols = (*lazySpans)(nil)
