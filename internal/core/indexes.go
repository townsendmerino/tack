package core

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/tools"
	"github.com/townsendmerino/tack/internal/window"
)

// managedSearcher holds one workspace root's opened tools.Searcher so it can be closed when the workspace goes idle (or
// is removed from disk) and reopened transparently if an existing session runs a later turn.
type managedSearcher struct {
	ctx  context.Context
	root string
	open func(ctx context.Context, root string) (tools.Searcher, error)
	now  func() time.Time

	mu         sync.Mutex
	cur        tools.Searcher
	opening    chan struct{} // non-nil while an open is in flight
	inFlight   int           // active calls using cur right now
	lastUsed   time.Time
	closed     bool
	relates    bool
	hasSymbols bool
	hasSection bool
}

func newManagedSearcher(ctx context.Context, root string, open func(context.Context, string) (tools.Searcher, error), now func() time.Time) *managedSearcher {
	return &managedSearcher{ctx: ctx, root: root, open: open, now: now}
}

func (m *managedSearcher) ensureOpen() error {
	_, rel, err := m.acquire(m.ctx)
	if err != nil {
		return err
	}
	rel()
	return nil
}

func (m *managedSearcher) acquire(ctx context.Context) (tools.Searcher, func(), error) {
	m.mu.Lock()
	for {
		if m.closed {
			m.mu.Unlock()
			return nil, nil, ErrClosed
		}
		if m.cur != nil {
			cur := m.cur
			m.inFlight++
			m.lastUsed = m.now()
			m.mu.Unlock()
			return cur, m.release, nil
		}
		if m.opening != nil {
			wait := m.opening
			m.mu.Unlock()
			select {
			case <-wait:
				m.mu.Lock()
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
			continue
		}
		wait := make(chan struct{})
		m.opening = wait
		m.mu.Unlock()

		s, err := m.open(m.ctx, m.root)
		m.mu.Lock()
		m.opening = nil
		close(wait)
		if err != nil {
			m.mu.Unlock()
			return nil, nil, err
		}
		if m.closed {
			m.mu.Unlock()
			if cl, ok := s.(io.Closer); ok {
				_ = cl.Close()
			}
			return nil, nil, ErrClosed
		}
		r, ok := s.(tools.Relater)
		m.relates = ok && r.Relates()
		_, m.hasSymbols = s.(tools.Symbols)
		_, m.hasSection = s.(window.SectionSearcher)
		m.cur = s
		m.inFlight = 1
		m.lastUsed = m.now()
		m.mu.Unlock()
		return s, m.release, nil
	}
}

func (m *managedSearcher) release() {
	m.mu.Lock()
	m.inFlight--
	m.lastUsed = m.now()
	m.mu.Unlock()
}

func (m *managedSearcher) evict(cutoff time.Time, force bool) error {
	m.mu.Lock()
	if m.cur == nil || m.inFlight > 0 || m.opening != nil || (!force && m.lastUsed.After(cutoff)) {
		m.mu.Unlock()
		return nil
	}
	old := m.cur
	m.cur = nil
	m.mu.Unlock()
	if cl, ok := old.(io.Closer); ok {
		return cl.Close()
	}
	return nil
}

func (m *managedSearcher) Close() error {
	m.mu.Lock()
	m.closed = true
	old := m.cur
	m.cur = nil
	m.mu.Unlock()
	if cl, ok := old.(io.Closer); ok {
		return cl.Close()
	}
	return nil
}

func (m *managedSearcher) Search(ctx context.Context, query string, k int) ([]tools.Hit, error) {
	cur, rel, err := m.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return cur.Search(ctx, query, k)
}

func (m *managedSearcher) SearchTraced(ctx context.Context, query string, k int) ([]tools.Hit, *proto.RetrievalTrace, error) {
	cur, rel, err := m.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer rel()
	if ts, ok := cur.(tools.TracedSearcher); ok {
		return ts.SearchTraced(ctx, query, k)
	}
	hits, err := cur.Search(ctx, query, k)
	return hits, nil, err
}

func (m *managedSearcher) Relates() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.relates
}

func (m *managedSearcher) Related(ctx context.Context, path string, line, k int) ([]tools.Hit, error) {
	cur, rel, err := m.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	r, ok := cur.(tools.Relater)
	if !ok {
		return nil, nil
	}
	return r.Related(ctx, path, line, k)
}

func (m *managedSearcher) Sync(ctx context.Context, paths []string) (bool, error) {
	cur, rel, err := m.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer rel()
	sy, ok := cur.(interface {
		Sync(ctx context.Context, paths []string) (bool, error)
	})
	if !ok {
		return false, nil
	}
	return sy.Sync(ctx, paths)
}

func (m *managedSearcher) symbols() tools.Symbols {
	m.mu.Lock()
	ok := m.hasSymbols
	m.mu.Unlock()
	if !ok {
		return nil
	}
	return &managedSymbols{m: m}
}

func (m *managedSearcher) sections() window.SectionSearcher {
	m.mu.Lock()
	ok := m.hasSection
	m.mu.Unlock()
	if !ok {
		return nil
	}
	return &managedSections{m: m}
}

type managedSymbols struct{ m *managedSearcher }

func (s *managedSymbols) acquire(ctx context.Context) (tools.Symbols, func(), error) {
	cur, rel, err := s.m.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	sym, ok := cur.(tools.Symbols)
	if !ok {
		rel()
		return nil, nil, tools.ErrNoSymbols
	}
	return sym, rel, nil
}

func (s *managedSymbols) Definition(ctx context.Context, name string) ([]tools.Def, error) {
	sym, rel, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return sym.Definition(ctx, name)
}

func (s *managedSymbols) Outline(ctx context.Context, path string) ([]tools.Def, error) {
	sym, rel, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return sym.Outline(ctx, path)
}

func (s *managedSymbols) Callers(ctx context.Context, name string) ([]tools.Site, error) {
	sym, rel, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return sym.Callers(ctx, name)
}

func (s *managedSymbols) Callees(ctx context.Context, name string) ([]tools.Site, error) {
	sym, rel, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return sym.Callees(ctx, name)
}

func (s *managedSymbols) TestsFor(ctx context.Context, name string) ([]tools.TestSite, error) {
	sym, rel, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return sym.TestsFor(ctx, name)
}

func (s *managedSymbols) SymbolAt(ctx context.Context, path string, line int) ([]tools.Def, error) {
	sym, rel, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	return sym.SymbolAt(ctx, path, line)
}

func (s *managedSymbols) Sync(ctx context.Context, paths []string) (bool, error) {
	sym, rel, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer rel()
	return sym.Sync(ctx, paths)
}

type managedSections struct{ m *managedSearcher }

func (s *managedSections) SectionPaths(ctx context.Context, query string, k int, file string) ([][]string, error) {
	cur, rel, err := s.m.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()
	sec, ok := cur.(window.SectionSearcher)
	if !ok {
		return nil, nil
	}
	return sec.SectionPaths(ctx, query, k, file)
}

var (
	_ tools.Searcher         = (*managedSearcher)(nil)
	_ tools.TracedSearcher   = (*managedSearcher)(nil)
	_ tools.Relater          = (*managedSearcher)(nil)
	_ tools.Symbols          = (*managedSymbols)(nil)
	_ window.SectionSearcher = (*managedSections)(nil)
)

func (c *Core) now() time.Time {
	if c.opt.Now != nil {
		return c.opt.Now()
	}
	return time.Now()
}

func (c *Core) holdRoot(root string) {
	c.mu.Lock()
	c.rootTurns[root]++
	c.rootActive[root] = c.now()
	c.mu.Unlock()
}

func (c *Core) releaseRoot(root string) {
	now := c.now()
	c.mu.Lock()
	n := c.rootTurns[root] - 1
	if n <= 0 {
		delete(c.rootTurns, root)
	} else {
		c.rootTurns[root] = n
	}
	c.rootActive[root] = now
	idle := n <= 0 && !c.closed
	c.mu.Unlock()
	if idle && rootGone(root) {
		_ = c.evictRootIfIdle(root, time.Time{}, false, true)
	}
}

// sweepIndexes closes the cached search, symbol and completion indexes of workspaces with no turn running whose
// directory is gone or that have been idle for at least Options.IndexIdle. Existing sessions reopen their indexes on
// demand if prompted later.
func (c *Core) sweepIndexes() error {
	now := c.now()
	idle := c.opt.IndexIdle
	var cutoff time.Time
	if idle > 0 {
		cutoff = now.Add(-idle)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	seen := map[string]bool{}
	var roots []string
	add := func(r string) {
		if !seen[r] && c.rootTurns[r] == 0 {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	for r := range c.rootActive {
		add(r)
	}
	for r := range c.searchers {
		add(r)
	}
	for r := range c.retrievers {
		add(r)
	}
	for r := range c.spans {
		add(r)
	}
	for r := range c.completers {
		add(r)
	}
	c.mu.Unlock()

	var errs []error
	for _, root := range roots {
		errs = append(errs, c.evictRootIfIdle(root, cutoff, idle > 0, rootGone(root)))
	}
	return errors.Join(errs...)
}

func (c *Core) evictRootIfIdle(root string, cutoff time.Time, byAge, gone bool) error {
	if !gone && !byAge {
		return nil
	}
	c.mu.Lock()
	if c.closed || c.rootTurns[root] > 0 {
		c.mu.Unlock()
		return nil
	}
	if !gone && c.rootActive[root].After(cutoff) {
		c.mu.Unlock()
		return nil
	}
	delete(c.completers, root)
	ms, mr, sp := c.searchers[root], c.retrievers[root], c.spans[root]
	if gone {
		delete(c.rootActive, root)
	}
	c.mu.Unlock()

	var errs []error
	if ms != nil {
		errs = append(errs, ms.evict(cutoff, gone))
	}
	if mr != nil {
		errs = append(errs, mr.evict(cutoff, gone))
	}
	if sp != nil {
		errs = append(errs, sp.evict(cutoff, gone))
	}
	return errors.Join(errs...)
}

func rootGone(root string) bool {
	_, err := os.Stat(root)
	return errors.Is(err, fs.ErrNotExist)
}
