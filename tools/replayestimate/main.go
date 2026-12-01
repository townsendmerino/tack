// Command replayestimate checks tack's window accounting against what the server measured, from captured E1 runs, with
// no model (docs/measurements/e1-window-estimate-2026-11-30.md). For each conversation request it pairs the request's
// JSON as sent (the pilot's requests/NNNN.req.json) with the prompt the server reported (usage), and reports:
//
//   - the pre-send estimate (loop's overWindow, and the handoff's room check): the last measured prompt plus the bytes
//     added since at fitMinRate (2.0 bytes a token), against the measured prompt;
//   - the same estimate at the last request's own bytes-per-token rate, for comparison;
//   - fit_window's reserve for the next reply (max_tokens plus 512) against the replies' measured output tokens;
//   - for each tool result fit_window replaced with its "window nearly full" note, the window the next request left free.
//
// The bytes are goinfer's wire JSON, not tack's own marshalling of the request (loop's reqBytes); the two differ in field
// names and layout, and the estimate's error comes mostly from the bytes added between requests, where they agree.
//
//	go run ./tools/replayestimate -window 16384 JOB/results.jsonl...
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/tools/gate"
)

const (
	fitMinRate      = 2.0 // loop's fitMinRate
	fitMarginTokens = 512 // loop's fitMarginTokens
	nearlyFullOpen  = "[window nearly full"
)

// sent is one conversation request as sent: its wire bytes and max_tokens.
type sent struct {
	bytes     int
	maxTokens int
}

// readSent returns a run's conversation requests in order from its request dumps: POST /v1/messages, less count_tokens,
// less requests outside the conversation (a forced named tool, the handoff's findings; a -fast model, a summarizer's).
func readSent(dir string) ([]sent, error) {
	metas, err := filepath.Glob(filepath.Join(dir, "*.meta"))
	if err != nil {
		return nil, err
	}
	sort.Strings(metas)
	var out []sent
	for _, m := range metas {
		b, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(string(b), "POST /v1/messages ") {
			continue
		}
		body, err := os.ReadFile(strings.TrimSuffix(m, ".meta") + ".req.json")
		if err != nil {
			return nil, err
		}
		var req struct {
			Model      string `json:"model"`
			MaxTokens  int    `json:"max_tokens"`
			ToolChoice struct {
				Type string `json:"type"`
			} `json:"tool_choice"`
		}
		if json.Unmarshal(body, &req) != nil || req.ToolChoice.Type == "tool" || strings.HasSuffix(req.Model, "-fast") {
			continue
		}
		out = append(out, sent{bytes: len(body), maxTokens: req.MaxTokens})
	}
	return out, nil
}

// conv is a run's conversation requests from its events: each request's measured prompt (0 when the server reported
// none) and output, and the requests after which a result got the nearly-full note.
type conv struct {
	prompt, output []int
	nearlyFull     []int      // 1-based requests whose results held a nearly-full note
	results        [][]string // each request's tool results, in order, as logged
	// dropped is the lines that did not decode; numbered is false when the requests were not 1, 2, 3 … in order.
	dropped  int
	numbered bool
}

func readConv(path string) (conv, error) {
	var c conv
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	idx := map[int]int{}
	cur := 0
	c.numbered = true
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev proto.Event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			c.dropped++
			continue
		}
		v, err := ev.Decode()
		if err != nil {
			c.dropped++
			continue
		}
		switch p := v.(type) {
		case proto.RequestSent:
			if p.Request != 0 {
				c.numbered = c.numbered && p.Request == len(c.prompt)+1
				c.prompt, c.output = append(c.prompt, 0), append(c.output, 0)
				c.results = append(c.results, nil)
				cur = len(c.prompt)
				idx[p.Request] = cur
			}
		case proto.Usage:
			if i, ok := idx[p.Request]; ok && p.Request != 0 {
				c.prompt[i-1], c.output[i-1] = p.Prompt, p.Output
			}
		case proto.ToolFinished:
			if cur > 0 {
				c.results[cur-1] = append(c.results[cur-1], p.Result)
			}
			if cur > 0 && strings.HasPrefix(p.Result, nearlyFullOpen) && !slices.Contains(c.nearlyFull, cur) {
				c.nearlyFull = append(c.nearlyFull, cur)
			}
		}
	}
	return c, sc.Err()
}

type dist []float64

func (d dist) line(name string) string {
	if len(d) == 0 {
		return name + ": none"
	}
	s := slices.Sorted(slices.Values(d))
	at := func(q float64) float64 { return s[min(len(s)-1, max(0, int(math.Ceil(q*float64(len(s))))-1))] }
	pos, sum := 0, 0.0
	for _, x := range s {
		sum += x
		if x > 0 {
			pos++
		}
	}
	return fmt.Sprintf("%s: n=%d p10=%.0f p50=%.0f p90=%.0f p99=%.0f max=%.0f mean=%.0f, over zero %d (%.0f%%)", name, len(s),
		at(.10), at(.50), at(.90), at(.99), s[len(s)-1], sum/float64(len(s)), pos, 100*float64(pos)/float64(len(s)))
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}

func run(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("replayestimate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	window := fs.Int("window", 16384, "served window in tokens")
	reserveFlag := fs.String("reserve", "", "comma-separated reply allowances for the reserve counterfactual (2048 is today's rule)")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 {
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayestimate: usage: [-window N] JOB/results.jsonl..."))
		return 2
	}
	var arms []*reserveArm
	for f := range strings.SplitSeq(*reserveFlag, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		a, err := strconv.Atoi(f)
		if err != nil || a < 0 {
			fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayestimate: -reserve: "+f+" is not a token count"))
			return 2
		}
		arms = append(arms, &reserveArm{a: a})
	}
	var minRateErr, ownRateErr, output, freeAtNote, reserve dist
	runs, skipped, droppedRecords, droppedEvents := 0, 0, 0, 0
	var scanErr error
	for _, res := range fs.Args() {
		f, err := os.Open(res)
		if err != nil {
			fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayestimate: "+err.Error()))
			return 2
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var rec pilot.Record
			if json.Unmarshal(sc.Bytes(), &rec) != nil {
				droppedRecords++
				continue
			}
			if rec.Run.Void != "" {
				continue
			}
			name := rec.Run.Arm
			if rec.Rep > 0 {
				name = fmt.Sprintf("%s-%d", rec.Run.Arm, rec.Rep)
			}
			dir := filepath.Join(filepath.Dir(res), fmt.Sprintf("task-%02d", rec.Task), name)
			c, err1 := readConv(filepath.Join(dir, "events.jsonl"))
			s, err2 := readSent(filepath.Join(dir, "requests"))
			switch {
			case err1 != nil || err2 != nil:
				skipped++
				fmt.Fprintf(stdout, "SKIP %s: unreadable (%v, %v)\n", dir, err1, err2)
				continue
			case len(s) != len(c.prompt) || len(s) == 0:
				skipped++
				fmt.Fprintf(stdout, "SKIP %s: %d dumps, %d requests\n", dir, len(s), len(c.prompt))
				continue
			case !c.numbered:
				skipped++
				fmt.Fprintf(stdout, "SKIP %s: its requests are not numbered 1, 2, 3 … in order\n", dir)
				continue
			case !plausible(s, c):
				skipped++
				fmt.Fprintf(stdout, "SKIP %s: a paired request has an implausible bytes-a-token rate\n", dir)
				continue
			}
			droppedEvents += c.dropped
			replayReserve(arms, *window, s, c)
			runs++
			for i := range s {
				if c.prompt[i] > 0 {
					output = append(output, float64(c.output[i]))
					reserve = append(reserve, float64(s[i].maxTokens+fitMarginTokens-c.output[i]))
				}
				if i == 0 || c.prompt[i] == 0 || c.prompt[i-1] == 0 {
					continue
				}
				added := s[i].bytes - s[i-1].bytes
				p0, p1 := float64(c.prompt[i-1]), float64(c.prompt[i])
				minRateErr = append(minRateErr, p0+float64(max(0, added))/fitMinRate-p1)
				ownRateErr = append(ownRateErr, p0+float64(max(0, added))*p0/float64(s[i-1].bytes)-p1)
			}
			for _, r := range c.nearlyFull {
				if r < len(c.prompt) && c.prompt[r] > 0 {
					freeAtNote = append(freeAtNote, float64(*window-c.prompt[r]))
				}
			}
		}
		if err := sc.Err(); err != nil && scanErr == nil {
			scanErr = fmt.Errorf("%s: %w", res, err)
		}
		f.Close()
	}
	fmt.Fprintf(stdout, "runs read: %d; skipped (dumps and events not paired): %d; undecodable result records: %d, event lines in runs read: %d\n\n",
		runs, skipped, droppedRecords, droppedEvents)
	fmt.Fprintln(stdout, "estimate minus measured prompt, tokens, per request (positive: tack thinks the prompt larger than it is)")
	fmt.Fprintln(stdout, minRateErr.line("  added bytes at 2.0 bytes a token (overWindow, the handoff's room)"))
	fmt.Fprintln(stdout, ownRateErr.line("  added bytes at the last request's own rate"))
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, output.line("reply output tokens"))
	fmt.Fprintln(stdout, reserve.line("fit_window's reply reserve left unused (max_tokens + 512 - output)"))
	fmt.Fprintln(stdout, freeAtNote.line("window free at the request after a nearly-full note (window - its prompt)"))
	if len(arms) > 0 {
		fmt.Fprintln(stdout)
		reportReserve(stdout, arms)
	}
	if scanErr != nil {
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayestimate: "+scanErr.Error()))
		return 2
	}
	if runs == 0 {
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "replayestimate: no run read"))
		return 2
	}
	fmt.Fprintln(stdout, gate.Verdict(gate.OK, fmt.Sprintf("replayestimate: %d runs, %d request pairs", runs, len(minRateErr))))
	return 0
}

// plausible reports whether each paired request's wire bytes per measured prompt token lies in [1, 8]: a request paired
// with another's prompt, the sign of a dump and an event out of step, falls outside.
func plausible(s []sent, c conv) bool {
	for i := range s {
		if c.prompt[i] > 0 {
			if r := float64(s[i].bytes) / float64(c.prompt[i]); r < 1 || r > 8 {
				return false
			}
		}
	}
	return true
}
