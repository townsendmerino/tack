package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/kensearch"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/tools"
	"github.com/townsendmerino/tack/internal/trust"
	"github.com/townsendmerino/tack/internal/window"
)

// coreOptions is the core's options from the config, as tack run and the daemon both make them: the store, the named
// server's source and sampling, the budgets and every [run] setting, ken, and halt's sweep. hc, when not nil, carries
// the model requests. Each caller adds what is its own (instructions, the edit kit, the token).
func coreOptions(cfg *config.Config, name, stateDir string, st *store.Store, hc *http.Client, stderr io.Writer) core.Options {
	var servers []string
	for n := range cfg.Servers {
		servers = append(servers, "goinfer@"+n)
	}
	sort.Strings(servers)
	opts := core.Options{Store: st, Version: version, Servers: servers, FitWindow: cfg.Run.FitWindow, FitReplyTokens: cfg.Run.FitReplyTokens, StopRepeats: cfg.Run.StopRepeats, MaskObservations: cfg.Run.MaskObservations, Summarize: cfg.Run.Summarize, SummaryStatements: cfg.Run.SummaryStatements, SummaryInContext: cfg.Run.SummaryInContext, ResultNotes: cfg.Run.ResultNotes, EditMessages: cfg.Run.EditMessages, InstructionsHead: cfg.Run.InstructionsHead, RecentlyChanged: cfg.Run.RecentlyChanged, FindRelated: cfg.Run.FindRelated,
		RefuseDuplicateEdits: cfg.Run.RefuseDuplicateEdits,
		VerifyDone:           cfg.Run.VerifyDone,
		VerifyCommands:       cfg.VerifyCommands,
		VerifyBuild:          cfg.VerifyBuild,
		BuildAfterEdit:       cfg.Run.BuildAfterEdit,
		Preflight:            cfg.Run.Preflight,
		RestateTask:          cfg.Run.RestateTask,
		EditLines:            cfg.Run.EditLines,
		CurrentSymbol:        cfg.Run.CurrentSymbol,
		EditTolerances:       cfg.Run.EditTolerances,
		LeanResults:          cfg.Run.LeanResults,
		History:              cfg.Run.History,
		CompactAtCliff:       cfg.Run.CompactAtCliff,
		WidenRepeats:         cfg.Run.WidenRepeats,
		CodeMode:             cfg.Run.CodeMode,
		CodeModeHint:         cfg.Run.CodeModeHint,
		InjectContext:        cfg.Run.InjectContext,
		RepoMap:              cfg.Run.RepoMap,
		Snapshots:            *cfg.Run.Snapshots,
		SnapshotMaxBytes:     cfg.Run.SnapshotMaxBytes,
		TripwireThreshold:    cfg.Guard.TripwireThreshold,
		Budget: loop.Budget{MaxRequests: cfg.Run.MaxRequests, MaxToolCalls: cfg.Run.MaxToolCalls,
			MaxWall: cfg.Run.MaxWall.Duration, MaxTokens: cfg.Run.MaxTokens, TurnTokens: cfg.Run.TurnTokens,
			MaxErrors: cfg.Run.MaxErrors, SessionTokens: cfg.Run.SessionTokens, SessionToolCalls: cfg.Run.SessionToolCalls},
		Source: func(model string) (models.Source, error) {
			if model != "main" {
				return nil, fmt.Errorf("model %q: only the main role is configured", model)
			}
			return models.Open(cfg, name, stateDir, hc)
		}}
	if k := cfg.Ken; k != nil {
		// One-shot: build (or load the snapshot of) the index, no watcher. The daemon will watch.
		opts.OpenSearcher = func(ctx context.Context, root string) (tools.Searcher, error) {
			fmt.Fprintf(stderr, "tack: opening ken (%s) over %s\n", k.Mode, root)
			return kensearch.Open(ctx, root, kensearch.Options{Mode: k.Mode, ModelDir: k.ModelDir, Snapshot: true, Log: stderr})
		}
	}
	if cfg.Run.CurrentSymbol && cfg.Ken == nil {
		// The spans alone, for current_symbol: bm25 needs no model, and no snapshot leaves the workspace as it was.
		opts.OpenSpans = func(ctx context.Context, root string) (tools.Symbols, error) {
			start := time.Now()
			s, err := kensearch.Open(ctx, root, kensearch.Options{Mode: "bm25", Log: stderr})
			if err != nil {
				fmt.Fprintf(stderr, "tack: current_symbol: opening ken (bm25) over %s: %v\n", root, err)
				return nil, err
			}
			fmt.Fprintf(stderr, "tack: current_symbol: opened ken (bm25) over %s in %s\n", root, time.Since(start).Round(time.Millisecond))
			return s, nil
		}
	}
	if cfg.Run.InjectContext {
		opts.OpenInject = injectOpener(stderr)
	}
	if cfg.Run.RepoMap {
		// The map's own index, as inject_context's: bm25, no tool, no snapshot.
		opts.OpenRepoMap = func(ctx context.Context, root string) (window.MapIndex, error) {
			s, err := openBM25(ctx, root, "repo_map", stderr)
			if err != nil {
				return nil, err
			}
			return s, nil
		}
	}
	opts.Sweep, opts.HaltDir = sweepTarget, stateDir
	opts.Trust = trust.Open(stateDir) // the owner's grants of trust in repositories' own configuration (tack trust)
	if s, ok := cfg.Servers[name]; ok {
		opts.Sampling = server.Sampling{Temperature: s.Temperature, TopP: s.TopP, TopK: s.TopK}
	}
	if cfg.Run.SummaryRetrieve {
		opts.SummaryRetrieve = cfg.Run.SummaryRetrieveShare
		if cfg.Ken == nil {
			// Re-retrieval's own index, as inject_context's: bm25, no tool, no snapshot. Without it there is no Searcher, and
			// summary_retrieve would do nothing: C12's arm C would run as B (calibration §18).
			opts.OpenRetrieve = func(ctx context.Context, root string) (tools.Searcher, error) {
				s, err := openBM25(ctx, root, "summary_retrieve", stderr)
				if err != nil {
					return nil, err
				}
				return s, nil
			}
		}
	}
	if cfg.Run.Subagents {
		opts.Subagents = true
		opts.SubagentBudget = loop.Budget{MaxRequests: cfg.Run.SubagentRequests, MaxToolCalls: cfg.Run.SubagentToolCalls,
			MaxWall: cfg.Run.SubagentWall.Duration, MaxTokens: cfg.Run.MaxTokens, TurnTokens: cfg.Run.SubagentTokens,
			MaxErrors: cfg.Run.SubagentErrors, SessionTokens: cfg.Run.SubagentTokens, SessionToolCalls: cfg.Run.SubagentToolCalls}
	}
	return opts
}

// openBM25 opens an index of root for the loop's own use (setting names which): bm25, which needs no model, and no
// snapshot, so the workspace stays as it was.
func openBM25(ctx context.Context, root, setting string, stderr io.Writer) (*kensearch.Searcher, error) {
	start := time.Now()
	s, err := kensearch.Open(ctx, root, kensearch.Options{Mode: "bm25", Log: stderr})
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(stderr, "tack: %s: opened ken (bm25) over %s in %s\n", setting, root, time.Since(start).Round(time.Millisecond))
	return s, nil
}

// injectOpener opens the index inject_context asks, over a workspace root: its own, in bm25 mode, which needs no model,
// adds no tool, and takes no snapshot, so the workspace stays as it was.
func injectOpener(stderr io.Writer) func(ctx context.Context, root string) (window.InjectIndex, error) {
	return func(ctx context.Context, root string) (window.InjectIndex, error) {
		s, err := openBM25(ctx, root, "inject_context", stderr)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
}
