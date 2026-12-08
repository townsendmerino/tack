// Command replayinteractive replays logged interactive sessions through the loop with the interactive profile's context
// settings, with no model (docs/design/proposal-interactive-profile-2026-12.md §6, step 2;
// docs/measurements/e1-interactive-replay-2026-12-01.md). It settles nothing about quality: the model's recorded calls
// are held fixed, so it shows how much room the settings give the window, not what a model would do with it.
//
// For each session's events.jsonl it rebuilds the turns (the user messages) and a script of the model's recorded replies,
// then runs the real loop (internal/loop) against a scripted goinfer, with the real glob, grep and read tools on the
// session's workspace, once per arm and window:
//
//   - A is the bundle's window-relevant settings (fit_window, stop_repeats, result_notes);
//   - B is A plus lean_results, mask_observations and summarize.
//
// The scripted server reports a request's prompt as an affine function of its wire bytes (fitPrompt), and answers the
// summarizer with a fixed-size body carrying the summary headings. Time and the KV cache are not replayed.
//
//   - The prompt map: a log whose request.sent events carry bytes (tack after #277) is fitted on its own (bytes,
//     prompt) pairs, and the first message is padded so the replay's first request has the log's bytes: the log's
//     carried the instruction head (fitMeasured). An older log is fitted from arm A's replay at the recorded window, with
//     the padding chosen by search (fitFor). Either way a line whose slope is outside [minSlope, maxSlope], or whose
//     intercept is negative, is replaced by a bounded ratio fit, and the report says so.
//   - Exact prompts: for a log with wire bytes, a replayed request whose bytes equal the log's request in the same place is
//     that request, and the scripted server reports the log's recorded prompt for it (scripted.recorded; for count_tokens,
//     whose body lacks the stream field, the bytes plus streamFieldBytes). Only a request that differs gets the map's
//     estimate, so arm A reproduces the log exactly while it is faithful to it, and arm B is estimated from where it
//     departs. A map alone is a few hundred tokens off, enough to cut a result differently near the window.
//   - Pairing: a replayed request is paired with the log's by its place in its turn, which is the same request only
//     when the turn sent as many requests as the log's (aligned). A turn that did not is left out of the fit and the
//     residuals, and named.
//   - The script running out: a turn that asks for more requests than the log recorded is answered "done" as
//     end_turn; that ending is the replay's, not a model's, and the turn is marked (result.ranOut).
//   - search and symbol: run on ken over the workspace in the mode the -ken flag names (bm25, as the driven daemon ran),
//     loading the snapshot the daemon left there, so they search the index the session searched.
//   - The validity check: arm A at the recorded window against the log: the same ending and the same number of
//     requests in every turn, and no turn past its script. Only then are arm B's rows printed.
//
// Usage:
//
//	go run ./tools/replayinteractive [-windows 16384,32768] -recorded N,N [-root DIR] [-ken bm25|off] SESSION...
//
// A SESSION is a session directory or its events.jsonl; -recorded gives each session's recorded window, in order. Logs
// for it come from tools/drivesessions. The record of its first use, on two logs with no bytes, is
// docs/measurements/e1-interactive-replay-2026-12-01.md: "no answer".
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/townsendmerino/aikit/chunk/treesitter/v2"
	"github.com/townsendmerino/aikit/v2/chunk"

	"github.com/townsendmerino/tack/internal/kensearch"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/tools"
	"github.com/townsendmerino/tack/tools/gate"
)

// summaryBodyBytes is the size of the scripted summary: the median body of C12's 295 summaries.
const summaryBodyBytes = 3270

// maxOutputTokens is tack's default per-request output cap (config.Run.MaxTokens).
const maxOutputTokens = 2048

// replayable are the tools whose logged calls the replay may run. It runs them for real, against a checkout, with no
// permission engine in the way, so only tools that cannot change anything are allowed: the read-only file tools, and the
// two ken tools (search, symbol), run on ken over the workspace (-ken, the logged daemon's mode; off answers them with
// an error result). A log with any other call (bash, edit, write, task, a tool that reaches a network) is refused whole,
// naming the tool.
var replayable = map[string]bool{"read": true, "glob": true, "grep": true, "search": true, "symbol": true}

// recReq is one recorded conversation request: its reply, and what the server reported for it.
type recReq struct {
	reply   []proto.ModelBlock
	stop    string
	prompt  int
	output  int
	bytes   int   // the request body's wire bytes, from request.sent (0 in logs made before it recorded them)
	results []int // the byte sizes of the results of this request's tool calls, in call order
}

// recTurn is one user message and the requests it started.
type recTurn struct {
	text string
	reqs []recReq
	stop string // the turn.end stop reason
}

// recSession is a logged session as the replay needs it.
type recSession struct {
	id    string
	root  string // the workspace
	turns []recTurn
}

// measured reports whether every recorded request carries its wire bytes, so the prompt map can be fitted on the log
// alone (fitFor).
func (s *recSession) measured() bool {
	n := 0
	for _, t := range s.turns {
		for _, q := range t.reqs {
			if q.bytes <= 0 {
				return false
			}
			n++
		}
	}
	return n > 0
}

// readSession parses a session's events.jsonl.
func readSession(path string) (*recSession, error) {
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		path = filepath.Join(path, "events.jsonl")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := &recSession{id: filepath.Base(filepath.Dir(path))}
	calls := map[string][2]int{} // tool call id -> request index in its turn, call order
	sent := map[int]int{}        // request number -> its wire bytes
	var cur *recTurn
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev proto.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.SessionCreated:
			s.root = p.Workspace
		case proto.RequestSent:
			if p.Request >= 1 {
				sent[p.Request] = p.Bytes
			}
		case proto.UserMessage:
			var t strings.Builder
			for _, c := range p.Content {
				t.WriteString(c.Text)
			}
			s.turns = append(s.turns, recTurn{text: t.String()})
			cur = &s.turns[len(s.turns)-1]
		case proto.AssistantMessage:
			if cur == nil || p.Request < 1 {
				continue
			}
			cur.reqs = append(cur.reqs, recReq{reply: p.Content, stop: p.StopReason, bytes: sent[p.Request]})
			n := 0
			for _, blk := range p.Content {
				if blk.Type == "tool_use" {
					if !replayable[blk.Name] {
						return nil, fmt.Errorf("%s: request %d calls %q, which the replay will not run (it has no permission engine; it runs only %s)",
							path, p.Request, blk.Name, "read, glob, grep, search and symbol")
					}
					calls[blk.ID] = [2]int{len(cur.reqs) - 1, n}
					n++
				}
			}
			cur.reqs[len(cur.reqs)-1].results = make([]int, n)
		case proto.Usage:
			if cur != nil && p.Request >= 1 && len(cur.reqs) > 0 {
				r := &cur.reqs[len(cur.reqs)-1]
				r.prompt, r.output = p.Prompt, p.Output
			}
		case proto.ToolFinished:
			if c, ok := calls[p.ID]; ok && cur != nil && c[0] < len(cur.reqs) {
				cur.reqs[c[0]].results[c[1]] = len(p.Result)
			}
		case proto.TurnEnd:
			if cur != nil {
				cur.stop = p.StopReason
			}
		}
	}
	if len(s.turns) == 0 {
		return nil, fmt.Errorf("%s: no user message", path)
	}
	return s, nil
}

// fitPrompt is the affine map from a request's wire bytes to its prompt tokens: tokens = Intercept + Slope*bytes. The
// intercept stands for what the replay's request lacks that the log's had (the instruction head).
type fitPrompt struct {
	Intercept, Slope float64
	// Bounded marks a map that is fitRatio's fallback, not the least-squares line.
	Bounded bool
}

func (f fitPrompt) tokens(bytes int) int { return max(1, int(f.Intercept+f.Slope*float64(bytes)+0.5)) }

// minSlope and maxSlope bound a fitted rate of tokens per byte. Code, prose and JSON fall well inside them; a line
// outside them was fitted on too few or too collinear points to trust.
const (
	minSlope = 0.1
	maxSlope = 0.6
)

// fitOLS is the least-squares line through (bytes, tokens) points; with fewer than two distinct x it returns slope 1/4
// through the mean, the rate for English and code. A line whose slope is outside [minSlope, maxSlope], or whose
// intercept is below zero, is replaced by fitRatio.
func fitOLS(xs, ys []float64) fitPrompt {
	n := float64(len(xs))
	if n == 0 {
		return fitPrompt{Slope: 0.25}
	}
	var sx, sy, sxx, sxy float64
	for i := range xs {
		sx, sy, sxx, sxy = sx+xs[i], sy+ys[i], sxx+xs[i]*xs[i], sxy+xs[i]*ys[i]
	}
	d := n*sxx - sx*sx
	if d == 0 {
		return fitPrompt{Intercept: sy/n - 0.25*sx/n, Slope: 0.25}
	}
	slope := (n*sxy - sx*sy) / d
	f := fitPrompt{Intercept: (sy - slope*sx) / n, Slope: slope}
	if f.Slope < minSlope || f.Slope > maxSlope || f.Intercept < 0 {
		return fitRatio(sx, sy)
	}
	return f
}

// fitRatio is the line through the origin and the points' totals, with its slope held to [minSlope, maxSlope]: the
// fallback when a least-squares line is not believable. Bounded marks it.
func fitRatio(sx, sy float64) fitPrompt {
	slope := 0.25
	if sx > 0 {
		slope = sy / sx
	}
	return fitPrompt{Slope: min(max(slope, minSlope), maxSlope), Bounded: true}
}

// scripted is the stand-in goinfer: it replays one turn's recorded replies, and reports a prompt from the request's bytes.
type scripted struct {
	mu      sync.Mutex
	window  int
	fit     fitPrompt
	sumBody string
	// cutAsRecorded keeps a recorded max_tokens reply as it was; see replayOpt.
	cutAsRecorded bool
	fast          int // summarizer requests answered
	turn          []recReq
	idx           int
	bytes         []int // the wire bytes of each conversation request of the current turn
	ranOut        int   // conversation requests of the current turn that came after its last recorded reply
	// exact reports a request's recorded prompt instead of the map's estimate when its wire bytes equal those of the
	// log's request in the same place (replayOpt.exact). exactFlags marks, per conversation request of the current
	// turn, whether it was.
	exact      bool
	exactFlags []bool
}

// streamFieldBytes is what /v1/messages's body has that count_tokens's does not: `,"stream":true`
// (internal/server/goinfer's toWire). A count_tokens body this much shorter than the log's request is that request.
const streamFieldBytes = len(`,"stream":true`)

// recorded is the log's prompt for the next conversation request of the turn when a request of n wire bytes is that
// request: the same place in the turn and the same bytes. The caller holds s.mu.
func (s *scripted) recorded(n int) (int, bool) {
	if !s.exact || s.idx >= len(s.turn) {
		return 0, false
	}
	q := s.turn[s.idx]
	return q.prompt, q.bytes > 0 && q.prompt > 0 && q.bytes == n
}

// tokens is the prompt reported for a request of n wire bytes: the log's, when recorded finds it, else the map's.
func (s *scripted) tokens(n int) (int, bool) {
	if p, ok := s.recorded(n); ok {
		return p, true
	}
	return s.fit.tokens(n), false
}

func (s *scripted) setTurn(t []recReq) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turn, s.idx, s.bytes, s.ranOut, s.exactFlags = t, 0, nil, 0, nil
}

func (s *scripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case "/v1/models":
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{map[string]any{
			"id": "replay", "object": "model", "context_window": s.window, "fast_model": "replay-fast"}}})
	case "/v1/messages/count_tokens":
		body, _ := io.ReadAll(r.Body)
		n, _ := s.tokens(len(body) + streamFieldBytes)
		json.NewEncoder(w).Encode(map[string]any{"input_tokens": n})
	case "/v1/messages":
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "text/event-stream")
		in := s.fit.tokens(len(body))
		if strings.HasSuffix(req.Model, "-fast") {
			s.fast++
			fmt.Fprint(w, goinfertest.SSEWithReuse("end_turn", in, 0, summaryBodyBytes/4,
				proto.ModelBlock{Type: "text", Text: s.sumBody}))
			return
		}
		s.bytes = append(s.bytes, len(body))
		in, exact := s.tokens(len(body))
		s.exactFlags = append(s.exactFlags, exact)
		if s.idx < len(s.turn) {
			rr := s.turn[s.idx]
			s.idx++
			stop := rr.stop
			// A reply the log's server cut short at the window ended max_tokens with fewer output tokens than max_tokens, and
			// the loop reads such a stop as window_full. Replayed where the window has room, the same words are a finished
			// reply. A reply that used all of max_tokens was cut by that cap, not the window, and stays max_tokens.
			if stop == "max_tokens" && !s.cutAsRecorded && rr.output < maxOutputTokens && in+rr.output < s.window {
				stop = "end_turn"
			}
			fmt.Fprint(w, goinfertest.SSEWithReuse(stop, in, 0, rr.output, rr.reply...))
			return
		}
		// The script has no reply left: this end_turn is the replay's, not a model's, and the turn is marked (result.ranOut).
		s.ranOut++
		fmt.Fprint(w, goinfertest.SSEWithReuse("end_turn", in, 0, 1, proto.ModelBlock{Type: "text", Text: "done"}))
	default:
		w.WriteHeader(404)
	}
}

// summaryBody is a summary of n bytes carrying the required headings in order.
func summaryBody(n int) string {
	var b strings.Builder
	for _, h := range loop.SummaryHeadings {
		b.WriteString("## " + h + "\n(none)\n\n")
	}
	for b.Len() < n {
		b.WriteString("x")
	}
	return b.String()
}

// padding is n bytes of filler text. The logged requests carried the instruction head (ken's CLAUDE.md, cut to its budgeted
// head) in the first user message, which the log does not hold; the filler stands for it, so the request's bytes bear the
// same relation to its recorded prompt as the log's did, which fit_window's rate (bytes per token) reads.
func padding(n int) string {
	const word = "lorem ipsum "
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(word)
	}
	return b.String()[:n]
}

// padStep and padMax bound the search for the padding that stands for the instruction head.
const (
	padStep = 250
	padMax  = 12000
)

// resultsMatching counts the log's tool results whose byte size the replay reproduced, by turn and order.
func resultsMatching(rs *recSession, r *result) int {
	n := 0
	for t := range rs.turns {
		var got []int
		if t < len(r.finished) {
			got = r.finished[t]
		}
		j := 0
		for _, q := range rs.turns[t].reqs {
			for _, rec := range q.results {
				if j < len(got) && got[j] == rec {
					n++
				}
				j++
			}
		}
	}
	return n
}

// headTokensPerByte is the rate the padding is sized at, before the prompt map is fitted: about what code and prose
// measure at (the second logged session fitted 0.30).
const headTokensPerByte = 0.30

// arm is a set of context settings.
type arm struct {
	name                  string
	fit, stop, notes      bool // fit_window, stop_repeats, result_notes
	lean, mask, summarize bool
}

// notApplicable are the profile settings the replay has no counterpart for, with why. A profile setting in neither this
// table nor armOf's switch is an error, so a profile that gains a setting cannot pass unnoticed (TestArmsAreTheProfiles).
var notApplicable = map[string]string{
	"instructions_head":      "the instruction head is a prompt prefix; the first message's padding stands for it",
	"refuse_duplicate_edits": "the sessions were read-only: no edit is made",
	"verify_done":            "the sessions were read-only: no change is made for done to verify",
	"edit_tolerances":        "the sessions were read-only: no edit is made",
	"history":                "adds the history tool and points stubs and summaries at it; the logged sessions had no such tool and the replay does not model it, so arm B here is interactive-v1 without it",
	"summary_in_context":     "changes how the summarizer is asked, not when a summary is made or what it replaces, which is what the replay measures",
}

// profileSettings are the two profiles' settings as internal/config's Profiles names them. A replay tool imports no
// config (tools/touched's TestReplaysResolveNoConfig), so this is a copy, and TestArmsAreTheProfiles reads
// internal/config/config.go and fails if the copy and the profiles differ.
var profileSettings = map[string][]string{
	"bundle-v1": {"fit_window", "stop_repeats", "result_notes", "instructions_head", "refuse_duplicate_edits", "verify_done",
		"edit_tolerances"},
	"interactive-v1": {"fit_window", "stop_repeats", "result_notes", "instructions_head", "refuse_duplicate_edits", "verify_done",
		"edit_tolerances", "lean_results", "mask_observations", "summarize", "history", "summary_in_context"},
}

// armOf is the arm a named profile gives: its window-relevant settings.
func armOf(label, profile string) (arm, error) {
	on, ok := profileSettings[profile]
	if !ok {
		return arm{}, fmt.Errorf("%q is not a profile", profile)
	}
	return armFromSettings(label, profile, on)
}

// armFromSettings is armOf over an explicit list of a profile's settings.
func armFromSettings(label, profile string, on []string) (arm, error) {
	a := arm{name: label + " (" + profile + ")"}
	for _, k := range on {
		switch k {
		case "fit_window":
			a.fit = true
		case "stop_repeats":
			a.stop = true
		case "result_notes":
			a.notes = true
		case "lean_results":
			a.lean = true
		case "mask_observations":
			a.mask = true
		case "summarize":
			a.summarize = true
		default:
			if _, ok := notApplicable[k]; !ok {
				return arm{}, fmt.Errorf("profile %s names %q, which the replay neither applies nor lists as not applicable", profile, k)
			}
		}
	}
	return a, nil
}

var (
	armA = mustArm("A", "bundle-v1")
	armB = mustArm("B", "interactive-v1")
)

func mustArm(label, profile string) arm {
	a, err := armOf(label, profile)
	if err != nil {
		panic(err)
	}
	return a
}

// reqRow is one conversation request of a replay.
type reqRow struct {
	n      int // the request number in the session
	prompt int // the estimated prompt, tokens
	bytes  int // the wire bytes
	turn   int
	exact  bool // the prompt is the log's recorded one, not an estimate (replayOpt.exact)
}

// compaction is one compaction the replay made.
type compaction struct {
	turn, before int
	kind         string
	prompt       int
}

// result is one replay.
type result struct {
	arm      arm
	window   int
	rows     []reqRow
	ends     []string // each turn's stop reason
	endAt    []int    // each turn's last request number
	comps    []compaction
	notShown int
	fast     int     // summarizer requests the scripted server answered
	finished [][]int // per turn, the byte size of each tool result the loop produced, in order
	// ranOut is, per turn, whether the turn asked for more requests than the log recorded, so that its ending is the
	// script running out (scripted.ServeHTTP) and not a finding.
	ranOut []bool
}

// replayOpt is what a replay takes beyond the session, arm and window.
type replayOpt struct {
	fit fitPrompt
	// pad is bytes of filler appended to the first user message, standing for the instruction head.
	pad int
	// cutAsRecorded gives a recorded max_tokens reply as recorded. The default gives one the log's server cut at the window
	// as a finished reply where the replay's window has room (scripted.ServeHTTP).
	cutAsRecorded bool
	// search, when set, runs the search and symbol calls (ken over the workspace, as the logged session had it). Without
	// it they are answered with an error result, as the replay's first version answered them.
	search tools.Searcher
	// exact gives a replayed request the log's recorded prompt when it is byte for byte the size of the log's request in
	// the same place, and the map's estimate otherwise (scripted.recorded). Only a log with wire bytes can use it.
	exact bool
}

// with is o with the prompt map f and the padding pad.
func (o replayOpt) with(f fitPrompt, pad int) replayOpt {
	o.fit, o.pad = f, pad
	return o
}

// replay runs one session under one arm and window.
func replay(ctx context.Context, rs *recSession, root string, a arm, window int, o replayOpt) (*result, error) {
	fit, pad := o.fit, o.pad
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "replayinteractive-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	st, err := store.Open(dir)
	if err != nil {
		return nil, err
	}
	log, err := st.Create("s_replay")
	if err != nil {
		return nil, err
	}
	sv := &scripted{window: window, fit: fit, sumBody: summaryBody(summaryBodyBytes), cutAsRecorded: o.cutAsRecorded, exact: o.exact}
	ts := httptest.NewServer(sv)
	defer ts.Close()
	res := &result{arm: a, window: window}
	turn := 0
	opts := tools.Options{LeanResults: a.lean, Searcher: o.search}
	if sym, ok := o.search.(tools.Symbols); ok {
		opts.Symbols = sym
	}
	sess := loop.New(loop.Config{
		Source: models.NewRemote("replay", ts.URL, "", "replay", nil), Tools: tools.New(opts), ReadLines: opts.WholeReadLines(),
		WS: ws, Log: log, Blobs: st.Blobs,
		// The count and token budgets are lifted, so a replay's longer turns are not ended by them: the logged sessions' own
		// stops were the window's. MaxWall and MaxErrors keep the product's defaults.
		Budget: loop.Budget{MaxRequests: 1 << 20, MaxToolCalls: 1 << 20, MaxWall: 30 * time.Minute, MaxTokens: maxOutputTokens,
			TurnTokens: 1 << 30, MaxErrors: 8, SessionTokens: 1 << 30, SessionToolCalls: 1 << 20},
		FitWindow: a.fit, StopRepeats: a.stop, ResultNotes: a.notes,
		MaskObservations: a.mask, Summarize: a.summarize,
		Emit: func(ev proto.Event) {
			v, err := ev.Decode()
			if err != nil {
				return
			}
			switch p := v.(type) {
			case proto.Usage:
				if p.Request >= 1 {
					res.rows = append(res.rows, reqRow{n: p.Request, prompt: p.Prompt, turn: turn})
				}
			case proto.Compaction:
				res.comps = append(res.comps, compaction{turn: turn, kind: p.Trigger, before: p.Request, prompt: p.Prompt})
			case proto.ToolFinished:
				if strings.Contains(p.Result, "is not shown") {
					res.notShown++
				}
				for len(res.finished) < turn {
					res.finished = append(res.finished, nil)
				}
				res.finished[turn-1] = append(res.finished[turn-1], len(p.Result))
			case proto.TurnEnd:
				res.ends = append(res.ends, p.StopReason)
			}
		}})
	for i, t := range rs.turns {
		turn = i + 1
		sv.setTurn(t.reqs)
		before := len(res.rows)
		text := t.text
		if i == 0 && pad > 0 {
			text += "\n\n" + padding(pad)
		}
		if _, err := sess.Turn(ctx, text); err != nil {
			return nil, fmt.Errorf("turn %d: %w", turn, err)
		}
		sv.mu.Lock()
		bs, ex := slices.Clone(sv.bytes), slices.Clone(sv.exactFlags)
		res.ranOut = append(res.ranOut, sv.ranOut > 0)
		sv.mu.Unlock()
		for j := range bs {
			if before+j < len(res.rows) {
				res.rows[before+j].bytes = bs[j]
				res.rows[before+j].exact = j < len(ex) && ex[j]
			}
		}
		if len(res.rows) > before {
			res.endAt = append(res.endAt, res.rows[len(res.rows)-1].n)
		} else {
			res.endAt = append(res.endAt, 0)
		}
	}
	sv.mu.Lock()
	res.fast = sv.fast
	sv.mu.Unlock()
	return res, nil
}

// historyMatches reports, for each row of r, whether everything the request's prompt was built from agrees with the log:
// every tool result of the earlier turns and of this turn's earlier requests has the recorded byte size. Only such rows
// say what a recorded prompt cost in bytes; a row after a result that differs (a cut one the log had whole, say) would
// teach the fit the difference instead.
func historyMatches(rs *recSession, r *result) []bool {
	ok := make([]bool, len(r.rows))
	al := aligned(rs, r)
	// priorOK[t]: every result of turns 0..t-1 has its recorded size.
	priorOK := make([]bool, len(rs.turns)+1)
	priorOK[0] = true
	for t := range rs.turns {
		var got []int
		if t < len(r.finished) {
			got = r.finished[t]
		}
		same := priorOK[t]
		n := 0
		for _, q := range rs.turns[t].reqs {
			for _, rec := range q.results {
				if n >= len(got) || got[n] != rec {
					same = false
				}
				n++
			}
		}
		priorOK[t+1] = same
	}
	idx := map[int]int{}
	for i, row := range r.rows {
		t := row.turn - 1
		k := idx[row.turn]
		idx[row.turn]++
		if t < 0 || t >= len(rs.turns) || k >= len(rs.turns[t].reqs) || !al[t] {
			continue
		}
		var got []int
		if t < len(r.finished) {
			got = r.finished[t]
		}
		same := priorOK[t]
		n := 0
		for _, q := range rs.turns[t].reqs[:k] {
			for _, rec := range q.results {
				if n >= len(got) || got[n] != rec {
					same = false
				}
				n++
			}
		}
		ok[i] = same
	}
	return ok
}

// aligned reports, for each recorded turn, whether the replay sent as many conversation requests in it as the log did.
// Requests are paired with the log's by their place in the turn, and only in an aligned turn is that the same request.
func aligned(rs *recSession, r *result) []bool {
	n := make([]int, len(rs.turns))
	for _, row := range r.rows {
		if t := row.turn - 1; t >= 0 && t < len(n) {
			n[t]++
		}
	}
	al := make([]bool, len(rs.turns))
	for t := range rs.turns {
		al[t] = n[t] == len(rs.turns[t].reqs)
	}
	return al
}

// fitFor replays arm A at the recorded window and fits the prompt map to the log's recorded prompts, from the requests
// whose history matches the log (historyMatches), then replays again with that map, until it stops moving (at most four
// passes), starting from a map through the log's first prompt. The loop's behavior depends on the map through the usage
// it reads, which decides which results are cut. It returns the map, how many requests it was fitted on, and the padding.
func fitFor(ctx context.Context, rs *recSession, root string, window int, base replayOpt) (fitPrompt, int, int, error) {
	if rs.measured() {
		return fitMeasured(ctx, rs, root, window, base)
	}
	// The instruction head the logged requests carried is not in the log, and fit_window reads bytes per token from the
	// request and its prompt, so the head's size decides which results get cut. Take the padding, in steps of padStep
	// bytes, at which arm A reproduces the most of the log's tool-result sizes (the smallest such padding on a tie); the
	// map through the log's first prompt is the same for every candidate.
	f := fitPrompt{Slope: headTokensPerByte}
	pad := 0
	var b0 int
	if first, err := replay(ctx, rs, root, armA, window, base.with(f, 0)); err != nil {
		return f, 0, 0, err
	} else if len(first.rows) > 0 {
		b0 = first.rows[0].bytes
	}
	if b0 > 0 && len(rs.turns[0].reqs) > 0 {
		best := -1
		for cand := 0; cand <= padMax; cand += padStep {
			g := fitPrompt{Slope: headTokensPerByte, Intercept: float64(rs.turns[0].reqs[0].prompt) - headTokensPerByte*float64(b0+cand)}
			r, err := replay(ctx, rs, root, armA, window, base.with(g, cand))
			if err != nil {
				return f, 0, 0, err
			}
			if m := resultsMatching(rs, r); m > best {
				best, pad, f = m, cand, g
			}
		}
	}
	used := 0
	for range 4 {
		r, err := replay(ctx, rs, root, armA, window, base.with(f, pad))
		if err != nil {
			return f, used, pad, err
		}
		match := historyMatches(rs, r)
		var xs, ys []float64
		idx := map[int]int{}
		for i, row := range r.rows {
			k := idx[row.turn]
			idx[row.turn]++
			if match[i] && row.turn-1 < len(rs.turns) && k < len(rs.turns[row.turn-1].reqs) && row.bytes > 0 {
				xs = append(xs, float64(row.bytes))
				ys = append(ys, float64(rs.turns[row.turn-1].reqs[k].prompt))
			}
		}
		next := fitOLS(xs, ys)
		used = len(xs)
		moved := absf(next.Slope-f.Slope) > 0.001 || absf(next.Intercept-f.Intercept) > 20
		f = next
		if !moved {
			break
		}
	}
	return f, used, pad, nil
}

// fitMeasured is fitFor for a log that recorded each request's wire bytes. The map is the least-squares line through
// the log's own (bytes, prompt) pairs, so no replayed request is paired with a recorded one to fit it. The padding
// is what makes the replay's first request as many bytes as the log's: the log's request carried the instruction head
// and the replay's does not.
func fitMeasured(ctx context.Context, rs *recSession, root string, window int, base replayOpt) (fitPrompt, int, int, error) {
	var xs, ys []float64
	for _, t := range rs.turns {
		for _, q := range t.reqs {
			if q.prompt > 0 {
				xs, ys = append(xs, float64(q.bytes)), append(ys, float64(q.prompt))
			}
		}
	}
	f := fitOLS(xs, ys)
	r, err := replay(ctx, rs, root, armA, window, base.with(f, 0))
	if err != nil || len(r.rows) == 0 || len(rs.turns[0].reqs) == 0 {
		return f, len(xs), 0, err
	}
	// The padding goes after "\n\n", which the request's JSON carries as four bytes.
	pad := max(0, rs.turns[0].reqs[0].bytes-r.rows[0].bytes-4)
	return f, len(xs), pad, nil
}

func absf(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

// validity compares arm A at the recorded window with the log: the stop reason of each turn, the prompt errors, and how
// many tool-result sizes differ.
type validity struct {
	sameStops           bool
	stopsLog, stopsRepl []string
	maxErr, medErr      int
	paired              int
	resultsPaired       int      // tool results in both, by turn and order
	resultsDiffer       int      // of those, the ones whose byte sizes differ
	resultsMissing      int      // recorded results the replay has no counterpart for
	differing           []string // each differing result: turn, order, recorded bytes, replay bytes
	edgeTurns           []int    // turns left out of the comparison of endings (see checkValidity)
	misaligned          []string // turns whose replay sent a different number of requests than the log: turn, log, replay
	ranOut              []int    // turns whose replay asked for more requests than the log recorded
	exactRows           int      // rows given the log's recorded prompt, which are left out of the residuals
}

// ok is the validity check as a whole: the same endings, the same number of requests in every turn, and no turn that
// ran past its script.
func (v validity) ok() bool { return v.sameStops && len(v.misaligned) == 0 && len(v.ranOut) == 0 }

func checkValidity(rs *recSession, r *result, window, edge int) validity {
	v := validity{sameStops: true}
	for i, t := range rs.turns {
		v.stopsLog = append(v.stopsLog, t.stop)
		if i < len(r.ends) {
			v.stopsRepl = append(v.stopsRepl, r.ends[i])
		}
		// A turn that ended normally with a recorded prompt within edge percent of the window cannot be called either way by
		// an estimate of the prompt: it is left out of the comparison, and named. A turn that ended window_full is always
		// compared: the replay must end it so too.
		peak := 0
		for _, q := range t.reqs {
			peak = max(peak, q.prompt)
		}
		if edge > 0 && t.stop == proto.StopEndTurn && peak*100 >= (100-edge)*window {
			v.edgeTurns = append(v.edgeTurns, i+1)
			continue
		}
		if i >= len(r.ends) || r.ends[i] != t.stop {
			v.sameStops = false
		}
	}
	if len(v.stopsRepl) != len(v.stopsLog) {
		v.sameStops = false
	}
	al := aligned(rs, r)
	for t := range rs.turns {
		if !al[t] {
			n := 0
			for _, row := range r.rows {
				if row.turn == t+1 {
					n++
				}
			}
			v.misaligned = append(v.misaligned, fmt.Sprintf("turn %d: log %d requests, replay %d", t+1, len(rs.turns[t].reqs), n))
		}
		if t < len(r.ranOut) && r.ranOut[t] {
			v.ranOut = append(v.ranOut, t+1)
		}
	}
	var errs []int
	idx := map[int]int{}
	for _, row := range r.rows {
		k := idx[row.turn]
		idx[row.turn]++
		if row.exact {
			v.exactRows++
			continue
		}
		if row.turn-1 < len(rs.turns) && al[row.turn-1] && k < len(rs.turns[row.turn-1].reqs) {
			d := row.prompt - rs.turns[row.turn-1].reqs[k].prompt
			if d < 0 {
				d = -d
			}
			errs = append(errs, d)
		}
	}
	for i, t := range rs.turns {
		var rec []int
		for _, q := range t.reqs {
			rec = append(rec, q.results...)
		}
		var got []int
		if i < len(r.finished) {
			got = r.finished[i]
		}
		for j, n := range rec {
			if j >= len(got) {
				v.resultsMissing++
				continue
			}
			v.resultsPaired++
			if got[j] != n {
				v.resultsDiffer++
				v.differing = append(v.differing, fmt.Sprintf("turn %d result %d: log %d bytes, replay %d", i+1, j+1, n, got[j]))
			}
		}
	}
	sort.Ints(errs)
	v.paired = len(errs)
	if len(errs) > 0 {
		v.maxErr, v.medErr = errs[len(errs)-1], errs[len(errs)/2]
	}
	return v
}

// report writes one replay's tables.
func report(w io.Writer, rs *recSession, r *result) {
	fmt.Fprintf(w, "\n### %s, window %d\n\n", r.arm.name, r.window)
	at90 := 0
	for _, row := range r.rows {
		if row.prompt*100 >= 90*r.window {
			at90++
		}
	}
	ends := slices.Clone(r.ends)
	for t := range ends {
		if t < len(r.ranOut) && r.ranOut[t] {
			ends[t] += " (script ran out: not a finding)"
		}
	}
	fmt.Fprintf(w, "- turns ended: %s; each turn's last request: %v\n", strings.Join(ends, ", "), r.endAt)
	exact := 0
	for _, row := range r.rows {
		if row.exact {
			exact++
		}
	}
	fmt.Fprintf(w, "- requests byte for byte the log's, given its recorded prompt: %d of %d; the rest are the map's estimates\n", exact, len(r.rows))
	fmt.Fprintf(w, "- requests with a prompt at or above 90%% of the window: %d of %d\n", at90, len(r.rows))
	fmt.Fprintf(w, "- tool results replaced with a \"not shown\" note: %d\n", r.notShown)
	if len(r.comps) == 0 {
		fmt.Fprintln(w, "- compactions: none")
	}
	for _, c := range r.comps {
		fmt.Fprintf(w, "- compaction (%s) in turn %d, before request %d, last prompt %d\n", c.kind, c.turn, c.before, c.prompt)
	}
	fmt.Fprintln(w, "\n| turn | request | estimated prompt | % of window |\n|---|---|---|---|")
	for _, row := range r.rows {
		fmt.Fprintf(w, "| %d | %d | %d | %d |\n", row.turn, row.n, row.prompt, row.prompt*100/r.window)
	}
}

func run(args []string, w io.Writer) int {
	fs := flag.NewFlagSet("replayinteractive", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	windows := fs.String("windows", "16384,32768", "the windows to replay at, comma-separated")
	recorded := fs.String("recorded", "", "each session's recorded window, comma-separated, in argument order")
	edge := fs.Int("knife-edge", 0, "leave out of the comparison of turn endings a turn whose recorded prompt came within this percent of the window (0: compare every turn, as registered)")
	asRecorded := fs.Bool("cut-replies-as-recorded", false, "give a recorded max_tokens reply as recorded, as the first version of this tool did (it reads such a reply as window_full wherever the window is)")
	root := fs.String("root", "", "the workspace to run the tools on (default: each session's own)")
	kenMode := fs.String("ken", "bm25", "the ken mode search and symbol run on, as the logged daemon's [ken] mode; off answers them with an error, as the first version did")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "replayinteractive: usage: [-windows A,B] -recorded A,B [-root DIR] SESSION..."))
		return 1
	}
	var wins, recs []int
	for s := range strings.SplitSeq(*windows, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n <= 0 {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, "replayinteractive: bad -windows "+*windows))
			return 1
		}
		wins = append(wins, n)
	}
	for s := range strings.SplitSeq(*recorded, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n <= 0 {
			fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "replayinteractive: -recorded needs each session's window"))
			return 1
		}
		recs = append(recs, n)
	}
	if len(recs) != fs.NArg() {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "replayinteractive: -recorded must give one window per session"))
		return 1
	}
	if *asRecorded {
		fmt.Fprintln(w, "> **WITHDRAWN: NOT A READING.** `-cut-replies-as-recorded` replays each recorded `max_tokens` reply as the log's server cut it, so a\n> `window_full` it produces at the end of a turn comes from that scripted stop, not from the window being modeled. Arm B rows printed\n> below end the same way and are not a reading. The mode exists only to reproduce the earlier run.")
	}
	if *kenMode != "off" {
		// ken's engine never imports the tree-sitter chunker; the binary registers it, as cmd/tack/ken.go does.
		chunk.Register(kensearch.Chunker, treesitter.New(treesitter.WithParseTimeoutMicros(1_000_000)))
	}
	ctx := context.Background()
	valid := true
	var amended []string // turns left out of the comparison of endings by -knife-edge, per session
	for i, path := range fs.Args() {
		rs, err := readSession(path)
		if err != nil {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, "replayinteractive: "+err.Error()))
			return 1
		}
		ws := cmpOr(*root, rs.root)
		ropt := replayOpt{cutAsRecorded: *asRecorded, exact: rs.measured()}
		if *kenMode != "off" {
			k, err := kensearch.Open(ctx, ws, kensearch.Options{Mode: *kenMode, Snapshot: true, Log: io.Discard})
			if err != nil {
				fmt.Fprintln(w, gate.Verdict(gate.Fail, "replayinteractive: opening ken: "+err.Error()))
				return 1
			}
			defer k.Close()
			ropt.search = k
		}
		fit, nfit, pad, err := fitFor(ctx, rs, ws, recs[i], ropt)
		if err != nil {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, "replayinteractive: "+err.Error()))
			return 1
		}
		source := "fitted on %d requests whose history matches the log"
		if rs.measured() {
			source = "fitted on the log's own wire bytes and prompts, %d requests"
		}
		if fit.Bounded {
			source += " (the least-squares line was not believable: this is the bounded ratio fit)"
		}
		fmt.Fprintf(w, "\n## Session %s (%d turns, recorded window %d)\n\nprompt map: tokens = %.1f + %.4f * bytes, "+source+"; the first message is padded by %d bytes for the instruction head\n", rs.id, len(rs.turns), recs[i], fit.Intercept, fit.Slope, nfit, pad)
		base, err := replay(ctx, rs, ws, armA, recs[i], ropt.with(fit, pad))
		if err != nil {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, "replayinteractive: "+err.Error()))
			return 1
		}
		v := checkValidity(rs, base, recs[i], *edge)
		sample := fmt.Sprintf("only the %d the map was fitted on are in-sample; the rest are out-of-sample", nfit)
		if rs.measured() {
			sample = "all in-sample: the map was fitted on every recorded request"
		}
		fmt.Fprintf(w, "\n### Validity: arm A at %d against the log\n\n- stop reasons: log %v, replay %v (same: %v; turns left out as within %d%% of the window: %v)\n- requests byte for byte the log's, given its recorded prompt: %d; prompt fit residuals over the other paired requests, %d (%s): median %d tokens, largest %d\n- tool-result byte sizes against the recorded ones: %d paired, %d differ, %d recorded with no replay counterpart\n",
			recs[i], v.stopsLog, v.stopsRepl, v.sameStops, *edge, v.edgeTurns, v.exactRows, v.paired, sample, v.medErr, v.maxErr, v.resultsPaired, v.resultsDiffer, v.resultsMissing)
		for _, d := range v.differing {
			fmt.Fprintf(w, "  - %s\n", d)
		}
		fmt.Fprintf(w, "- requests per turn: %d turns differ from the log %v; turns that ran past their script: %v\n", len(v.misaligned), v.misaligned, v.ranOut)
		if !v.ok() {
			valid = false
			fmt.Fprintln(w, "- **arm A does not reproduce the log (its turn endings, its requests per turn, or its script): no arm B row is read for this session.**")
		}
		if len(v.edgeTurns) > 0 {
			amended = append(amended, fmt.Sprintf("%s turns %v", rs.id, v.edgeTurns))
		}
		arms := []arm{armA, armB}
		if !v.ok() {
			arms = arms[:1] // no arm B row is read for a session whose arm A does not reproduce the log
		}
		for _, win := range wins {
			for _, a := range arms {
				r, err := replay(ctx, rs, ws, a, win, ropt.with(fit, pad))
				if err != nil {
					fmt.Fprintln(w, gate.Verdict(gate.Fail, "replayinteractive: "+err.Error()))
					return 1
				}
				report(w, rs, r)
			}
		}
	}
	line := finalVerdict(valid, amended, *edge)
	fmt.Fprintln(w, line)
	if !valid || len(amended) > 0 {
		return 1
	}
	return 0
}

// finalVerdict is the command's last line. A pass is only the registered check passed: arm A reproduces every session's
// turn endings with no turn left out. Passing only with turns left out by -knife-edge is an amendment, and is INCONCLUSIVE
// so that it cannot be read as a pass.
func finalVerdict(valid bool, amended []string, edge int) string {
	switch {
	case !valid:
		return gate.Verdict(gate.Inconclusive, "replayinteractive: arm A did not reproduce a log (turn endings, requests per turn, or a turn past its script)")
	case len(amended) > 0:
		return gate.Verdict(gate.Inconclusive, fmt.Sprintf("replayinteractive: arm A reproduces the log's turn endings only under -knife-edge %d, which left out %s: an amendment, not the registered check", edge, strings.Join(amended, "; ")))
	}
	return gate.Verdict(gate.OK, "replayinteractive: replays done; arm A reproduces each log's turn endings and requests per turn")
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func main() { os.Exit(run(os.Args[1:], os.Stdout)) }
