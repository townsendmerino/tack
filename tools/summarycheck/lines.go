package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"

	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/tools/gate"
)

// gone is one line of a summary's body that the session's next summary does not have.
type gone struct {
	path    string // the session's log
	pair    int    // the earlier summary's place in its session, from 1
	heading string // the earlier body's heading over the line
	line    string
	later   string // the next summary's body, for reading the line against
}

// tally counts one heading's lines in every body that has a next one: all of them, those absent from the next body as
// written, and those still absent with whitespace and case folded.
type tally struct{ lines, exact, folded int }

// lost is what the summaries of the logs under a directory dropped between one body and the next.
type lost struct {
	sessions, summaries, noBody, pairs int
	by                                 map[string]*tally // by heading
	gone                               []gone            // the lines absent even when folded, in the logs' order
}

// runLines is the mode -lines: M0 of docs/design/proposal-statements-and-sources-2026-12-01.md §4. It calls no model. It
// counts the lines each logged summary has that the session's next one lacks, and writes a sample of them, each with the
// next summary's body, for a person to mark replaced or lost. The count alone is no verdict: a line the summarizer reworded
// is absent too.
func runLines(args []string, w io.Writer) int {
	fl := flag.NewFlagSet("summarycheck -lines", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	logs := fl.String("logs", "", "a directory of runs, searched for events.jsonl")
	n := fl.Int("sample", 30, "how many absent lines to write for reading")
	seed := fl.Uint64("seed", 1, "the sample's seed")
	out := fl.String("out", "", "the file for the sample")
	if err := fl.Parse(args); err != nil || *logs == "" || *out == "" || *n < 1 {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "summarycheck: usage: -lines -logs DIR -out FILE [-sample 30] [-seed 1]"))
		return 2
	}
	l, err := countLines(*logs)
	if err == nil && len(l.gone) < *n {
		err = fmt.Errorf("%d absent lines under %s; want a sample of %d", len(l.gone), *logs, *n)
	}
	if err == nil {
		err = os.WriteFile(*out, []byte(sampleText(l.gone, *n, *seed)), 0o644)
	}
	if err != nil {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "summarycheck: "+err.Error()))
		return 2
	}
	fmt.Fprintf(w, "%d sessions with a summary, %d summaries (%d with no body), %d consecutive pairs\n\n", l.sessions, l.summaries, l.noBody, l.pairs)
	fmt.Fprintf(w, "| heading | lines | absent from the next, as written | absent, whitespace and case folded |\n|---|---|---|---|\n")
	var all tally
	for _, h := range loop.SummaryHeadings {
		t := l.by[h]
		if t == nil {
			t = &tally{}
		}
		fmt.Fprintf(w, "| %s | %d | %d | %d |\n", h, t.lines, t.exact, t.folded)
		all.lines, all.exact, all.folded = all.lines+t.lines, all.exact+t.exact, all.folded+t.folded
	}
	fmt.Fprintf(w, "| all | %d | %d | %d |\n\n", all.lines, all.exact, all.folded)
	fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, fmt.Sprintf("summarycheck: %d lines to read in %s (seed %d); fewer than 3 in 30 lost stops at M0", *n, *out, *seed)))
	return 2
}

func countLines(dir string) (lost, error) {
	l := lost{by: map[string]*tally{}}
	seen := map[string]bool{} // by first event: a run keeps its session's log twice, its own and tack's state
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != "events.jsonl" {
			return err
		}
		evs, compacted, err := read(p)
		if err != nil || !compacted {
			return err
		}
		first := evs[0].Time.String() + string(evs[0].Payload)
		if seen[first] {
			return nil
		}
		seen[first] = true
		var bodies []string
		for _, ev := range evs {
			var c proto.Compaction
			if ev.Type != proto.EvCompaction {
				continue
			}
			if err := json.Unmarshal(ev.Payload, &c); err != nil {
				return fmt.Errorf("%s: event %d: %w", p, ev.Seq, err)
			}
			if c.Summary == "" {
				continue // it masked results and summarized nothing
			}
			l.summaries++
			b := bodyOf(c)
			if b == "" {
				l.noBody++
			}
			bodies = append(bodies, b)
		}
		if len(bodies) > 0 {
			l.sessions++
		}
		for i := 1; i < len(bodies); i++ {
			if bodies[i-1] != "" && bodies[i] != "" {
				l.pairs++
				l.compare(p, i, bodies[i-1], bodies[i])
			}
		}
		return nil
	})
	return l, err
}

// bodyOf is a compaction's summary body: the event's own, or, in a log written before events had one, the text from the
// summarizer's first heading to the anchor list. "" is a fallback, which has none.
func bodyOf(c proto.Compaction) string {
	if c.Body != "" {
		return c.Body
	}
	s, _, _ := strings.Cut(c.Summary, "\n## Anchors (exact)")
	i := strings.LastIndex(s, "\n## "+loop.SummaryHeadings[0]) // the last: the user's own text, which comes first, may have one
	if i < 0 || !loop.HasSummaryHeadings(s[i:]) {
		return ""
	}
	return strings.TrimSpace(s[i:])
}

// compare counts earlier's lines that later lacks, wherever in later they might be.
func (l *lost) compare(path string, pair int, earlier, later string) {
	exact, folded := map[string]bool{}, map[string]bool{}
	for s := range strings.SplitSeq(later, "\n") {
		exact[s], folded[fold(s)] = true, true
	}
	heading := ""
	for s := range strings.SplitSeq(earlier, "\n") {
		if h, ok := strings.CutPrefix(s, "## "); ok {
			for _, want := range loop.SummaryHeadings {
				if strings.EqualFold(strings.TrimSpace(h), want) {
					heading = want
				}
			}
			continue
		}
		if strings.TrimSpace(s) == "" {
			continue
		}
		t := l.by[heading]
		if t == nil {
			t = &tally{}
			l.by[heading] = t
		}
		t.lines++
		if !exact[s] {
			t.exact++
		}
		if !folded[fold(s)] {
			t.folded++
			l.gone = append(l.gone, gone{path, pair, heading, s, later})
		}
	}
}

func fold(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// sampleText is n of the absent lines, drawn evenly from all of them by seed, each with the body to read it against.
func sampleText(all []gone, n int, seed uint64) string {
	var b strings.Builder
	for i, at := range rand.New(rand.NewPCG(seed, 0)).Perm(len(all))[:n] {
		g := all[at]
		fmt.Fprintf(&b, "=== %d. %s, summary %d to %d, under %q\nLINE: %s\nMARK: \nTHE NEXT SUMMARY:\n%s\n\n", i+1, g.path, g.pair, g.pair+1, g.heading, g.line, g.later)
	}
	return b.String()
}
