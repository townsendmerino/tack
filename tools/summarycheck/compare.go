package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/server/goinfer"
	"github.com/townsendmerino/tack/tools/gate"
)

// compareCallTimeout bounds one summarizer request, as the live loop's does.
const compareCallTimeout = 5 * time.Minute

// way is one way of writing the summary.
type way struct {
	name  string
	write func(context.Context, loop.SummarySend, string, []proto.Event, []proto.Event, string) loop.Summary
}

var ways = []way{{"rewrite", loop.Summarize}, {"statements", loop.SummarizeStatements}}

// step is one summary of one session written one way, a line of steps.jsonl.
type step struct {
	Session  string               `json:"session"`
	Step     int                  `json:"step"` // from 1
	Way      string               `json:"way"`
	Body     string               `json:"body"`
	Turns    string               `json:"turns"`   // what the summarizer read
	Replies  []proto.ModelBlock   `json:"replies"` // what it answered
	FellBack bool                 `json:"fell_back"`
	Reason   string               `json:"reason,omitempty"`
	Counts   loop.StatementCounts `json:"counts"`
	Calls    int                  `json:"calls"`
	Output   int                  `json:"output_tokens"`
	WallMS   int64                `json:"wall_ms"`
}

// stretches is one logged session's summaries, as what each one covered: the events before it (prior) and its own.
type stretches struct {
	path  string
	steps []struct{ prior, own []proto.Event }
}

// runCompare is the mode -compare: M1 of docs/design/proposal-summary-statements-2026-12-04.md. It writes every summary of
// each logged session with two or more again, both ways on the same model, each way updating its own body, on the
// stretches the logged summaries covered. It writes out/steps.jsonl as it goes, and for each way a sample of the lines the
// next summary lacks (lost-WAY.txt), of the lines it kept (kept-WAY.txt), and of the lines it first wrote, each with the other
// way's summary of the same turns (said-WAY.txt), for a person to read: which of the first are lost, which of the second are
// stale, and which of the third the other way never says. Without the last, a way that writes little would lose little. The
// counts alone are no verdict.
func runCompare(args []string, w io.Writer) int {
	fl := flag.NewFlagSet("summarycheck -compare", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	url := fl.String("server", "", "the goinfer server's base URL")
	keyFile := fl.String("key", "", "a file holding the server's API key, if it needs one")
	model := fl.String("model", "", "the model whose alias summarizes (default: the first the server lists)")
	logs := fl.String("logs", "", "a directory of runs, searched for events.jsonl")
	out := fl.String("out", "", "a new directory for the results")
	n := fl.Int("sample", 30, "how many lines to write for reading, of each kind and way")
	seed := fl.Uint64("seed", 1, "the samples' seed")
	most := fl.Int("sessions", 0, "stop after this many sessions (0: all), to try the mode out")
	inconclusive := func(why string) int {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "summarycheck: "+why))
		return 2
	}
	if err := fl.Parse(args); err != nil || *url == "" || *logs == "" || *out == "" || *n < 1 {
		return inconclusive("usage: -compare -server URL [-key FILE] [-model ID] -logs DIR -out DIR [-sample 30] [-seed 1] [-sessions N]")
	}
	all, err := findStretches(*logs)
	if err != nil {
		return inconclusive(err.Error())
	}
	if *most > 0 {
		all = all[:min(*most, len(all))]
	}
	total := 0
	for _, s := range all {
		total += len(s.steps)
	}
	if total == 0 {
		return inconclusive("no session with two summaries under " + *logs)
	}
	key := ""
	if *keyFile != "" {
		b, err := os.ReadFile(*keyFile)
		if err != nil {
			return inconclusive(err.Error())
		}
		key = strings.TrimSpace(string(b))
	}
	ctx := context.Background()
	srv := goinfer.New("summarycheck", strings.TrimRight(*url, "/"), key, nil)
	fast, err := fastAlias(ctx, srv, *model)
	if err != nil {
		return inconclusive(err.Error())
	}
	if err := os.Mkdir(*out, 0o755); err != nil { // never over an earlier run's results
		return inconclusive(err.Error())
	}
	f, err := os.Create(filepath.Join(*out, "steps.jsonl"))
	if err != nil {
		return inconclusive(err.Error())
	}
	defer f.Close()
	start := time.Now()
	fmt.Fprintf(w, "%s start: %d sessions, %d summaries, each written %d ways, on %s\n", start.Format("15:04:05"), len(all), total, len(ways), fast)
	steps := map[string][]step{}
	done := 0
	for _, s := range all {
		body := map[string]string{}
		for i, st := range s.steps {
			order := slices.Clone(ways)
			if done%2 == 1 { // A B B A, so neither way always follows the other on the server
				slices.Reverse(order)
			}
			done++
			for _, wy := range order {
				r := writeStep(ctx, srv, wy, fast, st.prior, st.own, body[wy.name])
				r.Session, r.Step = s.path, i+1
				body[wy.name] = r.Body
				steps[wy.name] = append(steps[wy.name], r)
				line, err := json.Marshal(r)
				if err == nil {
					_, err = f.Write(append(line, '\n'))
				}
				if err != nil {
					return inconclusive(err.Error())
				}
				fmt.Fprintf(w, "%s %d/%d %s: %d calls, %d tokens, %v, %d bytes%s (elapsed %v)\n", time.Now().Format("15:04:05"), done, total, wy.name,
					r.Calls, r.Output, (time.Duration(r.WallMS) * time.Millisecond).Round(time.Second), len(r.Body), fellBack(r), time.Since(start).Round(time.Second))
			}
		}
	}
	fmt.Fprintf(w, "\n| way | lines with a next summary | absent from it | calls | output tokens | wall | fell back | added | changed | ended | dropped | unseen | evicted |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for i, wy := range ways {
		gone, kept, lines := pairLines(steps[wy.name])
		said := newLines(steps[wy.name], steps[ways[1-i].name])
		for name, sample := range map[string][]pairLine{"lost-": gone, "kept-": kept, "said-": said} {
			if err := os.WriteFile(filepath.Join(*out, name+wy.name+".txt"), []byte(pairSample(sample, *n, *seed)), 0o644); err != nil {
				return inconclusive(err.Error())
			}
		}
		var t step
		fell := 0
		for _, r := range steps[wy.name] {
			t.Calls, t.Output, t.WallMS = t.Calls+r.Calls, t.Output+r.Output, t.WallMS+r.WallMS
			if r.FellBack {
				fell++
			}
			c := &t.Counts
			c.Added, c.Changed, c.Ended = c.Added+r.Counts.Added, c.Changed+r.Counts.Changed, c.Ended+r.Counts.Ended
			c.Dropped, c.Unseen, c.Evicted = c.Dropped+r.Counts.Dropped, c.Unseen+r.Counts.Unseen, c.Evicted+r.Counts.Evicted
		}
		c := t.Counts
		fmt.Fprintf(w, "| %s | %d | %d | %d | %d | %v | %d | %d | %d | %d | %d | %d | %d |\n", wy.name, lines, len(gone), t.Calls, t.Output,
			(time.Duration(t.WallMS) * time.Millisecond).Round(time.Second), fell, c.Added, c.Changed, c.Ended, c.Dropped, c.Unseen, c.Evicted)
	}
	fmt.Fprintln(w, "\n"+gate.Verdict(gate.Inconclusive, fmt.Sprintf("summarycheck: lost-*.txt, kept-*.txt and said-*.txt in %s are to be read (seed %d)", *out, *seed)))
	return 2
}

func fellBack(r step) string {
	if !r.FellBack {
		return ""
	}
	return ", fell back: " + r.Reason
}

// writeStep writes one summary one way.
func writeStep(ctx context.Context, srv server.Server, wy way, model string, prior, own []proto.Event, previous string) step {
	var r step
	var turns []string
	send := func(ctx context.Context, req server.Request) (*server.Response, error) {
		r.Calls++
		_, t, _ := strings.Cut(req.Messages[0].Content[0].Text, "Next turns:\n\n") // both ways' requests have it
		turns = append(turns, t)
		cctx, cancel := context.WithTimeout(ctx, compareCallTimeout)
		defer cancel()
		resp, err := srv.Stream(cctx, req, func(server.Delta) {})
		if err != nil {
			return nil, err
		}
		r.Output += resp.Usage.OutputTokens
		r.Replies = append(r.Replies, resp.Content...)
		return resp, nil
	}
	start := time.Now()
	sum := wy.write(ctx, send, model, prior, own, previous)
	r.Way, r.Body, r.FellBack, r.Reason, r.Counts = wy.name, sum.Body, sum.FellBack, sum.Reason, sum.Statements
	r.WallMS, r.Turns = time.Since(start).Milliseconds(), strings.Join(turns, "\n\n")
	return r
}

// fastAlias is the thinking-off alias of model, or of the first model srv lists when model is "".
func fastAlias(ctx context.Context, srv server.Server, model string) (string, error) {
	ms, err := srv.Models(ctx)
	if err != nil {
		return "", fmt.Errorf("listing the server's models: %w", err)
	}
	for _, m := range ms {
		if model == "" || m.ID == model {
			if m.FastModel == "" {
				return "", errors.New("the server lists no thinking-off alias: start it with -fast-alias")
			}
			return m.FastModel, nil
		}
	}
	return "", fmt.Errorf("model %q not listed", model)
}

// findStretches is the stretches of each session under dir with two or more summaries, each session once, in path order.
func findStretches(dir string) ([]stretches, error) {
	var all []stretches
	seen := map[string]bool{} // by first event: a run keeps its session's log twice
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != "events.jsonl" {
			return err
		}
		evs, compacted, err := read(p)
		if err != nil || !compacted {
			return err
		}
		if first := evs[0].Time.String() + string(evs[0].Payload); seen[first] {
			return nil
		} else {
			seen[first] = true
		}
		s := stretches{path: p}
		to := int64(0) // the last seq a summary covered
		for _, ev := range evs {
			if ev.Type != proto.EvCompaction {
				continue
			}
			var c proto.Compaction
			if err := json.Unmarshal(ev.Payload, &c); err != nil {
				return fmt.Errorf("%s: event %d: %w", p, ev.Seq, err)
			}
			if c.Summary == "" || len(c.Summarized) == 0 {
				continue // it masked results and summarized nothing
			}
			var st struct{ prior, own []proto.Event }
			last := slices.Max(c.Summarized)
			for _, e := range evs {
				switch {
				case e.Seq <= to:
					st.prior = append(st.prior, e)
				case e.Seq <= last:
					st.own = append(st.own, e)
				}
			}
			to = last
			s.steps = append(s.steps, st)
		}
		if len(s.steps) > 1 {
			all = append(all, s)
		}
		return nil
	})
	return all, err
}

// pairLine is one line of a summary that has a next one, with what it is read against.
type pairLine struct {
	gone
	turns string // what the next summary's calls read
}

// pairLines is the lines of every summary that has a next one, apart: those the next one lacks, case and spacing aside,
// and those it has; and how many there are. A "(none)" is not a line.
func pairLines(steps []step) (absent, kept []pairLine, n int) {
	for i := 1; i < len(steps); i++ {
		a, b := steps[i-1], steps[i]
		if a.Session != b.Session {
			continue
		}
		next := map[string]bool{}
		for l := range strings.SplitSeq(b.Body, "\n") {
			next[fold(l)] = true
		}
		heading := ""
		for l := range strings.SplitSeq(a.Body, "\n") {
			if h, ok := strings.CutPrefix(l, "## "); ok {
				heading = strings.TrimSpace(h)
				continue
			}
			if t := fold(l); t == "" || t == "(none)" {
				continue
			}
			n++
			p := pairLine{gone{a.Session, a.Step, heading, l, b.Body}, b.Turns}
			if next[fold(l)] {
				kept = append(kept, p)
			} else {
				absent = append(absent, p)
			}
		}
	}
	return absent, kept, n
}

// newLines is the lines each of steps has and the one before it in its session lacks, each with the other way's body of the
// same step (others, in the same order) as what it is read against.
func newLines(steps, others []step) []pairLine {
	var all []pairLine
	for i, s := range steps {
		before := map[string]bool{"": true, "(none)": true}
		if i > 0 && steps[i-1].Session == s.Session {
			for l := range strings.SplitSeq(steps[i-1].Body, "\n") {
				before[fold(l)] = true
			}
		}
		heading := ""
		for l := range strings.SplitSeq(s.Body, "\n") {
			if h, ok := strings.CutPrefix(l, "## "); ok {
				heading = strings.TrimSpace(h)
			} else if !before[fold(l)] {
				all = append(all, pairLine{gone{s.Session, s.Step, heading, l, others[i].Body}, s.Turns})
			}
		}
	}
	return all
}

// pairSample is n of all, or all of them when there are fewer, drawn evenly by seed, each with the summary and the turns it is
// read against.
func pairSample(all []pairLine, n int, seed uint64) string {
	var b strings.Builder
	for i, at := range rand.New(rand.NewPCG(seed, 0)).Perm(len(all))[:min(n, len(all))] {
		g := all[at]
		fmt.Fprintf(&b, "=== %d. %s, summary %d, under %q\nLINE: %s\nMARK: \nREAD AGAINST THIS SUMMARY:\n%s\n\nAND THESE TURNS:\n%s\n\n",
			i+1, g.path, g.pair, g.heading, g.line, g.later, g.turns)
	}
	return b.String()
}
