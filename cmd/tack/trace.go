package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/trace"
)

// traceCmd is `tack trace [-json] [-html FILE] [-config FILE] <session>` (docs/design/proposal-cross-layer-trace-2026-11-13.md, T3).
// It derives the session's span tree from its event log (and any child subagent logs whose Parent is that session) and
// prints a text waterfall, JSON (-json), or a self-contained HTML page (-html FILE).
func traceCmd(args []string, stdout, stderr io.Writer) int {
	const traceUsage = "tack trace [-json] [-html FILE] [-config FILE] <session>"
	fl := flag.NewFlagSet("trace", flag.ContinueOnError)
	cfgPath := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	asJSON := fl.Bool("json", false, "print the derived span tree as JSON")
	htmlPath := fl.String("html", "", "write a self-contained HTML waterfall page to FILE (\"-\" for stdout)")
	if code, ok := parseFlags(fl, args, argSpec{cmd: "tack trace", usage: traceUsage, minArgs: 1, maxArgs: 1}, stdout, stderr); !ok {
		return code
	}
	if *asJSON && *htmlPath != "" {
		fmt.Fprintln(stderr, "tack trace: -json and -html cannot both be set")
		return exitUsage
	}
	ref := fl.Arg(0)
	if !validSessionRef(ref) {
		fmt.Fprintf(stderr, "tack trace: %q is not a session id\n", ref)
		return exitUsage
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack trace:", err)
		return exitError
	}
	id, err := resolveSessionID(stateDir, gitRoot(), ref)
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
	if *htmlPath != "" {
		if *htmlPath == "-" {
			if err := trace.FormatHTML(stdout, tr); err != nil {
				fmt.Fprintln(stderr, "tack trace:", err)
				return exitError
			}
			return exitOK
		}
		f, err := os.Create(*htmlPath)
		if err != nil {
			fmt.Fprintln(stderr, "tack trace:", err)
			return exitError
		}
		if err := trace.FormatHTML(f, tr); err != nil {
			f.Close()
			fmt.Fprintln(stderr, "tack trace:", err)
			return exitError
		}
		if err := f.Close(); err != nil {
			fmt.Fprintln(stderr, "tack trace:", err)
			return exitError
		}
		fmt.Fprintf(stdout, "tack trace: wrote %s\n", *htmlPath)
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
