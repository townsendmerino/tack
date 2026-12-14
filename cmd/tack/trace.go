package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/trace"
)

// traceCmd is `tack trace [-json] [-config FILE] <session>` (docs/design/proposal-cross-layer-trace-2026-11-13.md, T3).
// It derives the session's span tree from its event log (and any child subagent logs whose Parent is that session) and
// prints a text waterfall or, with -json, the tree as JSON.
func traceCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("trace", flag.ContinueOnError)
	fl.SetOutput(stderr)
	cfgPath := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	asJSON := fl.Bool("json", false, "print the derived span tree as JSON")
	if err := fl.Parse(args); err != nil || fl.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: tack trace [-json] [-config FILE] <session>")
		return exitUsage
	}
	id := proto.SessionID(fl.Arg(0))
	if !store.ValidSessionID(id) {
		fmt.Fprintf(stderr, "tack trace: %q is not a session id\n", id)
		return exitUsage
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack trace:", err)
		return exitError
	}
	st, err := store.Open(stateDir)
	if err != nil {
		fmt.Fprintln(stderr, "tack trace:", err)
		return exitError
	}
	evs, err := st.Events(id, 0)
	if err != nil {
		fmt.Fprintln(stderr, "tack trace:", err)
		return exitError
	}
	children := loadChildSessions(st, id)
	tr := trace.Build(id, evs, children)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(tr); err != nil {
			fmt.Fprintln(stderr, "tack trace:", err)
			return exitError
		}
		return exitOK
	}
	trace.FormatWaterfall(stdout, tr)
	return exitOK
}

// loadChildSessions scans the store for subagent sessions whose session.created names parent.
func loadChildSessions(st *store.Store, parent proto.SessionID) map[proto.SessionID][]proto.Event {
	ids, err := st.Sessions()
	if err != nil {
		return nil
	}
	var out map[proto.SessionID][]proto.Event
	for _, cid := range ids {
		if cid == parent {
			continue
		}
		cevs, err := st.Events(cid, 0)
		if err != nil || len(cevs) == 0 || cevs[0].Type != proto.EvSessionCreated {
			continue
		}
		v, err := cevs[0].Decode()
		if err != nil {
			continue
		}
		if v.(proto.SessionCreated).Parent == parent {
			if out == nil {
				out = map[proto.SessionID][]proto.Event{}
			}
			out[cid] = cevs
		}
	}
	return out
}
