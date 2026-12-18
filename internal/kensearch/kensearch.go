// Package kensearch is tack's Searcher and Symbols over ken's public engine (ken v1.11.0; DESIGN §12, D6). It uses
// only engine.Open, the Workspace methods and the value types. ken's escape hatches (WatchedIndex, Structural,
// StructuralIfBuilt, SetReranker, SetExtraChunks) and its aliases into ken's internal packages are for ken's own binaries, so ken stays
// free to change what sits behind them.
//
// The tree-sitter chunker is not registered here: as with ken and ken-mcp, registering it is the binary's job
// (cmd/tack does). Open refuses to start if it is missing rather than falling back to another chunker.
package kensearch

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/townsendmerino/aikit/v2/chunk"
	"github.com/townsendmerino/ken/engine"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/tools"
)

// Chunker is the chunker tack asks ken for.
const Chunker = "treesitter"

// Options configures a workspace's engine. ModelDir is passed to ken explicitly: tack never relies on ken's
// ~/.ken/model default, because the app passes the model bundled in Contents/Resources (DESIGN §12).
type Options struct {
	Mode     string // "bm25", "semantic", "hybrid" or "hybrid-rerank"
	ModelDir string // the Model2Vec snapshot directory; required for every mode but bm25
	// DenseRetriever selects ken's vector store for semantic and hybrid modes: "" or "flat" (exact f32), "flat-i8"
	// (int8, K17) or "flat-binary-i8". Ignored in bm25 mode, which holds no vectors.
	DenseRetriever string
	Watch          bool // keep the index fresh as files change: the daemon's shape
	Snapshot       bool // persist the index to <root>/.ken and reload it on the next Open
	Log            io.Writer
}

// Searcher is one workspace's engine.
type Searcher struct {
	ws   *engine.Workspace
	root string // absolute
	mode string // ken's mode: find_related needs one with vectors (Relates)
	// safeBefore is opened minus hotMtimeWindow: any file whose mtime is strictly before safeBefore was untouched at
	// and since Open even on coarse file-system clocks (Linux CLOCK_REALTIME_COARSE); files at or after safeBefore at
	// Open have their pre-Open content hashes seeded in synced.
	safeBefore time.Time

	mu sync.Mutex
	// synced is each file's state (Searcher.state) when Open seeded a hot file or Sync last refreshed it.
	synced map[string]string
}

// Open builds (or loads) ken's index over root.
func Open(ctx context.Context, root string, o Options) (*Searcher, error) {
	if _, err := chunk.Get(Chunker); err != nil {
		return nil, fmt.Errorf("kensearch: the %s chunker is not registered: the binary must register it (cmd/tack/ken.go)", Chunker)
	}
	switch o.Mode {
	case "bm25":
	case "semantic", "hybrid", "hybrid-rerank":
		if o.ModelDir == "" {
			return nil, fmt.Errorf("kensearch: mode %s needs a model directory", o.Mode)
		}
	default:
		return nil, fmt.Errorf("kensearch: mode %q, want bm25, semantic, hybrid or hybrid-rerank", o.Mode)
	}
	dense := o.DenseRetriever
	switch dense {
	case "", "flat":
		dense = "" // ken's exact ann.Flat store is engine.Options.DenseRetriever == ""
	case "flat-i8", "flat-binary-i8":
	default:
		return nil, fmt.Errorf("kensearch: dense_retriever %q, want flat, flat-i8 or flat-binary-i8", o.DenseRetriever)
	}
	if o.Mode == "bm25" {
		dense = ""
	}
	opened := time.Now()
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	safeBefore := opened.Add(-hotMtimeWindow)
	synced := seedHotFiles(abs, safeBefore)
	log := o.Log
	if log == nil {
		log = io.Discard // never stdout: a stdio mode's stdout is protocol (CLAUDE.md, "Stdio modes")
	}
	ws, err := engine.Open(ctx, abs, engine.Options{Mode: o.Mode, Chunker: Chunker, ModelDir: o.ModelDir,
		DenseRetriever: dense, Watch: o.Watch, Snapshot: o.Snapshot, MmapModel: true, LogWriter: log})
	if err != nil {
		return nil, err
	}
	return &Searcher{ws: ws, root: abs, mode: o.Mode, safeBefore: safeBefore, synced: synced}, nil
}

// Search implements tools.Searcher.
func (s *Searcher) Search(ctx context.Context, query string, k int) ([]tools.Hit, error) {
	hits, err := s.ws.Search(ctx, query, k)
	if err != nil {
		return nil, err
	}
	return toHits(hits), nil
}

// SearchTraced implements tools.TracedSearcher, passing an engine.SearchTrace to ken's SearchWith (T2).
func (s *Searcher) SearchTraced(ctx context.Context, query string, k int) ([]tools.Hit, *proto.RetrievalTrace, error) {
	mode, err := engine.ParseMode(s.mode)
	if err != nil {
		mode = engine.ModeHybrid
	}
	var tr engine.SearchTrace
	hits, eff, err := s.ws.SearchWith(ctx, query, k, mode, engine.SearchOptions{Trace: &tr})
	if err != nil {
		return nil, nil, err
	}
	toStage := func(st *engine.StageTrace) *proto.RetrievalStage {
		if st == nil {
			return nil
		}
		return &proto.RetrievalStage{
			WallMS: float64(st.Wall.Microseconds()) / 1000.0,
			In:     st.In,
			Out:    st.Out,
		}
	}
	effMode := s.mode
	switch eff {
	case engine.ModeBM25:
		effMode = "bm25"
	case engine.ModeSemantic:
		effMode = "semantic"
	case engine.ModeHybrid:
		effMode = "hybrid"
	case engine.ModeHybridRerank:
		effMode = "hybrid-rerank"
	}
	rt := &proto.RetrievalTrace{
		Mode:       effMode,
		Generation: int64(tr.Generation),
		TotalMS:    float64(tr.Total.Microseconds()) / 1000.0,
		Lexical:    toStage(tr.Lexical),
		QueryEmbed: toStage(tr.QueryEmbed),
		Dense:      toStage(tr.Dense),
		Fusion:     toStage(tr.Fusion),
		Rerank:     toStage(tr.Rerank),
	}
	return toHits(hits), rt, nil
}

func toHits(hits []engine.Hit) []tools.Hit {
	out := make([]tools.Hit, len(hits))
	for i, h := range hits {
		out[i] = tools.Hit{File: h.File, StartLine: h.StartLine, EndLine: h.EndLine, Text: h.Text, Hash: h.Hash,
			Score: h.Score, Rank: h.Rank, Gen: h.Gen}
	}
	return out
}

// Relates says whether this index can answer Related: ken's semantic and hybrid modes hold the Model2Vec vectors
// FindRelated queries with; bm25 does not.
func (s *Searcher) Relates() bool { return s.mode != "bm25" }

// Related is ken's FindRelated: the k chunks nearest in meaning to the chunk holding path:line (path relative to the
// root, with forward slashes, as hits name files), that chunk left out. None when no chunk holds the line.
func (s *Searcher) Related(ctx context.Context, path string, line, k int) ([]tools.Hit, error) {
	hits, err := s.ws.FindRelated(ctx, path, line, k)
	if err != nil {
		return nil, err
	}
	return toHits(hits), nil
}

// Generation is the index generation ken last published (K4's counter).
func (s *Searcher) Generation() uint64 { return s.ws.Status().Generation }

// Close stops the watcher and releases the index.
func (s *Searcher) Close() error {
	if s == nil || s.ws == nil {
		return nil
	}
	return s.ws.Close()
}

var (
	_ tools.Searcher       = (*Searcher)(nil)
	_ tools.TracedSearcher = (*Searcher)(nil)
	_ tools.Relater        = (*Searcher)(nil)
)

// SectionHit is a hit inside one markdown file, with its section's heading path (K9's Hit.HeadingPath).
type SectionHit struct {
	StartLine, EndLine int
	Score              float64
	HeadingPath        []string
}

// SearchFile is the top k hits for query inside file, a path from the workspace root, in the workspace's mode, ranked as
// the whole repository's search ranks them: ken's SearchFiles, exact at any index size since ken v1.13.0 (the
// 5,000-candidate cap measured in docs/measurements/searchfiles-exactness-goinfer-2026-11-08.md is gone). It errors
// when file is not in the index: ken's search alone would answer an unindexed path with no hits (DESIGN §12, K9 "On
// adoption").
func (s *Searcher) SearchFile(ctx context.Context, query string, k int, file string) ([]SectionHit, error) {
	if _, err := s.ws.Sections(ctx, file); err != nil {
		return nil, err
	}
	found, _, err := s.ws.SearchFiles(ctx, query, k, s.ws.Status().Mode, []string{file})
	if err != nil {
		return nil, err
	}
	hits := make([]SectionHit, len(found))
	for i, h := range found {
		hits[i] = SectionHit{StartLine: h.StartLine, EndLine: h.EndLine, Score: h.Score, HeadingPath: h.HeadingPath}
	}
	return hits, nil
}

// sectionHitsPerPath is how many hits SectionPaths asks for per section it gives: a long section is several chunks,
// and its hits must not crowd the other sections out.
const sectionHitsPerPath = 4

// SectionPaths implements window.SectionSearcher: the heading paths of the best hits for query in file, best first,
// each once, up to k distinct sections.
func (s *Searcher) SectionPaths(ctx context.Context, query string, k int, file string) ([][]string, error) {
	hits, err := s.SearchFile(ctx, query, k*sectionHitsPerPath, file)
	if err != nil {
		return nil, err
	}
	var out [][]string
	seen := map[string]bool{}
	for _, h := range hits {
		if key := strings.Join(h.HeadingPath, "\x00"); len(h.HeadingPath) > 0 && !seen[key] && len(out) < k {
			seen[key] = true
			out = append(out, h.HeadingPath)
		}
	}
	return out, nil
}

// Chunks is the number of chunks in the index.
func (s *Searcher) Chunks() int { return s.ws.Status().ChunkCount }

// DenseRetriever is the vector store the published index is serving: "" for exact Flat (and for bm25, which has none),
// "flat-i8" or "flat-binary-i8".
func (s *Searcher) DenseRetriever() string { return s.ws.IndexStatus().DenseRetriever }
