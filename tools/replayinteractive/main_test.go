package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/townsendmerino/aikit/chunk/treesitter/v2"
	"github.com/townsendmerino/aikit/v2/chunk"

	"github.com/townsendmerino/tack/internal/kensearch"
	"github.com/townsendmerino/tack/internal/proto"
)

// ev is one events.jsonl line.
func ev(seq int, typ string, payload any) string {
	b, _ := json.Marshal(payload)
	return fmt.Sprintf(`{"seq":%d,"time":"2026-12-01T00:00:00Z","type":%q,"payload":%s}`, seq, typ, b)
}

// logOf writes a one-turn session log in which the model reads each of paths in turn, then answers, and returns its
// directory. prompts[i] is the prompt the log recorded for request i+1.
func logOf(t *testing.T, root string, paths []string, prompts []int, end string) string {
	t.Helper()
	var lines []string
	seq := 1
	add := func(typ string, p any) { lines = append(lines, ev(seq, string(typ), p)); seq++ }
	add("session.created", proto.SessionCreated{Workspace: root, Model: "main", Mode: "plan"})
	add("user.message", proto.UserMessage{Content: []proto.ContentBlock{{Type: "text", Text: "look at the files"}}})
	for i, p := range paths {
		id := fmt.Sprintf("t%d", i)
		in, _ := json.Marshal(map[string]any{"path": p})
		add("assistant.message", proto.AssistantMessage{Request: i + 1, StopReason: "tool_use",
			Content: []proto.ModelBlock{{Type: "tool_use", ID: id, Name: "read", Input: in}}})
		add("usage", proto.Usage{Request: i + 1, Prompt: prompts[i], Output: 20})
		add("tool.finished", proto.ToolFinished{ID: id, Outcome: "ok", Result: strings.Repeat("x", 100)})
	}
	n := len(paths) + 1
	add("assistant.message", proto.AssistantMessage{Request: n, StopReason: "end_turn",
		Content: []proto.ModelBlock{{Type: "text", Text: "done"}}})
	add("usage", proto.Usage{Request: n, Prompt: prompts[len(prompts)-1], Output: 5})
	add("turn.end", proto.TurnEnd{StopReason: end})
	dir := filepath.Join(t.TempDir(), "s_test")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// workspace holds n files of lines lines each, f0.txt to f<n-1>.txt, and returns its root.
func workspace(t *testing.T, n, lines int) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var names []string
	for i := range n {
		var b strings.Builder
		for l := range lines {
			fmt.Fprintf(&b, "line %d of file %d: some text that is long enough to be worth a few tokens\n", l, i)
		}
		name := fmt.Sprintf("f%d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	return root, names
}

// withBundle is a with the bundle's window settings on, as the product's arms have them.
func withBundle(a arm) arm {
	a.fit, a.stop, a.notes = true, true, true
	return a
}

func peak(r *result) int {
	m := 0
	for _, row := range r.rows {
		m = max(m, row.prompt)
	}
	return m
}

func TestReadSessionTurnsRequestsAndResults(t *testing.T) {
	root, names := workspace(t, 2, 10)
	dir := logOf(t, root, names, []int{900, 1800, 2000}, "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rs.root != root || len(rs.turns) != 1 || rs.turns[0].text != "look at the files" || rs.turns[0].stop != "end_turn" {
		t.Fatalf("session %+v", rs)
	}
	reqs := rs.turns[0].reqs
	if len(reqs) != 3 || reqs[0].prompt != 900 || reqs[1].prompt != 1800 || reqs[2].stop != "end_turn" {
		t.Fatalf("requests %+v", reqs)
	}
	if len(reqs[0].results) != 1 || reqs[0].results[0] != 100 {
		t.Fatalf("results of request 1: %v", reqs[0].results)
	}
}

func TestFitOLSRecoversTheLine(t *testing.T) {
	f := fitOLS([]float64{100, 200, 400}, []float64{80, 110, 170}) // tokens = 50 + 0.3*bytes
	if d := f.Slope - 0.3; d > 1e-9 || d < -1e-9 || f.Intercept < 49.999 || f.Intercept > 50.001 || f.Bounded {
		t.Fatalf("fit %+v", f)
	}
	if g := fitOLS(nil, nil); g.Slope != 0.25 {
		t.Fatalf("empty fit %+v", g)
	}
	if g := fitOLS([]float64{5, 5}, []float64{9, 11}); g.Slope != 0.25 || g.tokens(5) != 10 {
		t.Fatalf("one-x fit %+v tokens(5)=%d", g, g.tokens(5))
	}
}

// TestLeanResultsLowerThePrompt: arm B's lean_results cuts whole-file reads, so the same recorded calls give a lower
// peak prompt than arm A's. The same arm twice gives the same peak, so the difference is the setting and not noise.
func TestLeanResultsLowerThePrompt(t *testing.T) {
	root, names := workspace(t, 4, 200)
	dir := logOf(t, root, names, []int{900, 1800, 2700, 3600, 4500}, "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitPrompt{Slope: 0.25}
	run := func(a arm) *result {
		r, err := replay(context.Background(), rs, root, a, 1<<20, replayOpt{fit: fit})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a1, a2, lean := run(armA), run(armA), run(withBundle(arm{lean: true}))
	if peak(a1) != peak(a2) {
		t.Fatalf("arm A twice: peaks %d and %d", peak(a1), peak(a2))
	}
	if peak(lean) >= peak(a1)-1000 {
		t.Fatalf("lean_results peak %d, arm A peak %d: expected at least 1,000 tokens lower", peak(lean), peak(a1))
	}
}

// TestSummaryFiresWhenMaskingCannotHelp: reads of different files give masking nothing to stub, so past 75% of a small
// window arm B summarizes; arm A makes no compaction.
func TestSummaryFiresWhenMaskingCannotHelp(t *testing.T) {
	root, names := workspace(t, 14, 60)
	prompts := make([]int, len(names)+1)
	dir := logOf(t, root, names, prompts, "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitPrompt{Slope: 0.25}
	const window = 16384
	b, err := replay(context.Background(), rs, root, withBundle(arm{summarize: true}), window, replayOpt{fit: fit})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range b.comps {
		kinds = append(kinds, c.kind)
	}
	if !contains(kinds, "summary") {
		t.Fatalf("no summary compaction in %v (peak %d of %d); ends %v; rows %+v", kinds, peak(b), window, b.ends, b.rows)
	}
	a, err := replay(context.Background(), rs, root, armA, window, replayOpt{fit: fit})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.comps) != 0 {
		t.Fatalf("arm A compacted: %v", a.comps)
	}
	// The summaries went to the summarizer's model (the -fast alias), and arm A made no such request.
	if b.fast == 0 || a.fast != 0 {
		t.Fatalf("summarizer requests: arm with summarize %d, arm A %d; want some, and none", b.fast, a.fast)
	}
}

func contains(xs []string, x string) bool {
	return slices.Contains(xs, x)
}

// TestValidityNoticesADifferentEnding: a log that ended window_full against a replay that ended end_turn is not
// reproduced, and run() then reads no arm B row and returns INCONCLUSIVE; the same log marked end_turn passes.
func TestValidityNoticesADifferentEnding(t *testing.T) {
	root, names := workspace(t, 4, 20)
	prompts := []int{400, 1000, 1600, 2200, 2500}
	dir := logOf(t, root, names, prompts, "window_full")
	rs, _ := readSession(dir)
	r, err := replay(context.Background(), rs, root, armA, 100000, replayOpt{fit: fitPrompt{Slope: 0.25}})
	if err != nil {
		t.Fatal(err)
	}
	if v := checkValidity(rs, r, 100000, 0); v.sameStops {
		t.Fatalf("replay ended %v against the log's %v and the check said they match", v.stopsRepl, v.stopsLog)
	}
	var out bytes.Buffer
	code := run([]string{"-windows", "100000", "-recorded", "100000", dir}, &out)
	if code == 0 || !strings.Contains(out.String(), "VERDICT: INCONCLUSIVE") || !strings.Contains(out.String(), "no arm B row is read") {
		t.Fatalf("exit %d, output:\n%s", code, out.String())
	}
	if strings.Contains(out.String(), "### B (") {
		t.Fatalf("an arm B table was printed for a session whose arm A does not reproduce the log:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "### A (") {
		t.Fatalf("arm A's tables are missing:\n%s", out.String())
	}
}

// TestRunReportsAndPassesWhenArmAMatches drives the command through its arguments, as a user does.
func TestRunReportsAndPassesWhenArmAMatches(t *testing.T) {
	root, names := workspace(t, 3, 20)
	dir := logOf(t, root, names[:3], []int{400, 1000, 1600, 1900}, "end_turn")
	var out bytes.Buffer
	if code := run([]string{"-windows", "100000", "-recorded", "100000", "-root", root, dir}, &out); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	s := out.String()
	for _, want := range []string{"Validity: arm A at 100000", "A (bundle-v1), window 100000", "B (interactive-v1), window 100000",
		"| 1 | 1 |", "VERDICT: PASS"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

func TestRunRequiresARecordedWindowPerSession(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"-recorded", "16384", "a", "b"}, &out); code == 0 || !strings.Contains(out.String(), "INCONCLUSIVE") {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
}

// TestFitRecoversTheMapFromMatchingRows: with recorded prompts that are an exact affine function of the replay's bytes
// and results that all match, fitFor returns that function; with one recorded result changed, the rows after it are
// left out of the fit (historyMatches), so the changed result does not bend the line.
func TestFitRecoversTheMapFromMatchingRows(t *testing.T) {
	root, names := workspace(t, 6, 40)
	dir := logOf(t, root, names, make([]int, len(names)+1), "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	truth := fitPrompt{Intercept: 300, Slope: 0.3}
	first, err := replay(context.Background(), rs, root, armA, 1<<20, replayOpt{fit: truth})
	if err != nil {
		t.Fatal(err)
	}
	for k, row := range first.rows {
		rs.turns[0].reqs[k].prompt = truth.tokens(row.bytes)
	}
	// Each recorded result is what the real read returns, so the recorded sizes are the replay's.
	for k := range rs.turns[0].reqs {
		for j := range rs.turns[0].reqs[k].results {
			rs.turns[0].reqs[k].results[j] = first.finished[0][k+j]
		}
	}
	got, n, pad, err := fitFor(context.Background(), rs, root, 1<<20, replayOpt{})
	if err != nil {
		t.Fatal(err)
	}
	// Every padding reproduces this log's results (nothing is ever cut), so the search keeps the smallest, none, and the
	// map's intercept carries the 300 tokens.
	if n != len(first.rows) || absf(got.Slope-0.3) > 0.005 || absf(got.Intercept-300) > 30 || pad != 0 {
		t.Fatalf("fit %+v, padding %d, on %d rows; want about {300 0.3}, no padding, on %d", got, pad, n, len(first.rows))
	}
	rs.turns[0].reqs[2].results[0]++ // the log's third result differs from the replay's
	r, err := replay(context.Background(), rs, root, armA, 1<<20, replayOpt{fit: truth})
	if err != nil {
		t.Fatal(err)
	}
	match := historyMatches(rs, r)
	for k, ok := range match {
		if want := k <= 2; ok != want { // rows 0 to 2 precede the differing result; rows after it are out
			t.Fatalf("row %d: history matches = %v, want %v (%v)", k, ok, want, match)
		}
	}
}

// TestKnifeEdgeTurnIsLeftOutOfTheEndings: a one-request turn recorded at 99.7% of the window ended end_turn in the log; a
// replay whose estimate puts it over ends it window_full. As registered (edge 0) that is a different ending; with
// -knife-edge 3 the turn is left out and named, and the rest still compares.
func TestKnifeEdgeTurnIsLeftOutOfTheEndings(t *testing.T) {
	rs := &recSession{turns: []recTurn{
		{stop: "end_turn", reqs: []recReq{{prompt: 1000}}},
		{stop: "end_turn", reqs: []recReq{{prompt: 16339}}},
	}}
	r := &result{ends: []string{"end_turn", "window_full"}}
	if v := checkValidity(rs, r, 16384, 0); v.sameStops {
		t.Fatalf("edge 0: endings %v against %v reported the same", v.stopsRepl, v.stopsLog)
	}
	v := checkValidity(rs, r, 16384, 3)
	if !v.sameStops || len(v.edgeTurns) != 1 || v.edgeTurns[0] != 2 {
		t.Fatalf("edge 3: same %v, left out %v", v.sameStops, v.edgeTurns)
	}
	// A turn the log ended window_full is compared even at the edge: the replay must end it so too.
	rs2 := &recSession{turns: []recTurn{{stop: "window_full", reqs: []recReq{{prompt: 16380}}}}}
	if v := checkValidity(rs2, &result{ends: []string{"end_turn"}}, 16384, 3); v.sameStops || len(v.edgeTurns) != 0 {
		t.Fatalf("a window_full turn was left out or its different ending missed: %+v", v)
	}
	r.ends[0] = "window_full" // a turn well inside the window that differs is still caught
	if v := checkValidity(rs, r, 16384, 3); v.sameStops {
		t.Fatal("edge 3: a different ending away from the edge went unnoticed")
	}
}

// TestAReplyCutAtTheWindowIsNotCutWhereThereIsRoom: the log's last reply ended max_tokens because the window ran out. The
// scripted server gives it as end_turn where the prompt and the reply fit the window, and as max_tokens where they do not.
func TestAReplyCutAtTheWindowIsNotCutWhereThereIsRoom(t *testing.T) {
	stopFor := func(window, output int) string {
		sv := &scripted{window: window, fit: fitPrompt{Slope: 0.25}}
		sv.setTurn([]recReq{{stop: "max_tokens", output: output, reply: []proto.ModelBlock{{Type: "text", Text: "the answer"}}}})
		ts := httptest.NewServer(sv)
		defer ts.Close()
		body := `{"model":"replay","messages":[{"role":"user","content":"` + strings.Repeat("x", 3000) + `"}]}` // about 750 tokens
		resp, err := http.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		for _, stop := range []string{"max_tokens", "end_turn"} {
			if strings.Contains(string(b), `"stop_reason":"`+stop+`"`) {
				return stop
			}
		}
		t.Fatalf("no stop reason in %s", b)
		return ""
	}
	if got := stopFor(100000, 286); got != "end_turn" {
		t.Errorf("with room the reply stopped %q, want end_turn", got)
	}
	if got := stopFor(900, 286); got != "max_tokens" { // 750 + 286 does not fit in 900
		t.Errorf("with the window gone the reply stopped %q, want max_tokens", got)
	}
	// A reply that used all of max_tokens was cut by that cap, not by the window, and stays max_tokens where there is room.
	if got := stopFor(100000, maxOutputTokens); got != "max_tokens" {
		t.Errorf("a reply that used the whole output cap stopped %q with room, want max_tokens", got)
	}
}

// profilesInConfig reads the Profiles table out of internal/config/config.go as text, since a replay tool may not import the
// package: the quoted setting names of each profile.
func profilesInConfig(t *testing.T) map[string][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "config", "config.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "var Profiles = map[string][]string{")
	if i < 0 {
		t.Fatal("internal/config/config.go has no Profiles table")
	}
	body := src[i:]
	body = body[:strings.Index(body, "\n}\n")]
	out := map[string][]string{}
	name := ""
	for _, line := range strings.Split(body, "\n")[1:] {
		if m := regexp.MustCompile(`^\t"([a-z0-9-]+)": `).FindStringSubmatch(line); m != nil {
			name = m[1]
			out[name] = nil
		}
		for _, q := range regexp.MustCompile(`"([a-z_]+)"`).FindAllStringSubmatch(strings.TrimPrefix(line, "\t\""+name+"\": "), -1) {
			if name != "" && q[1] != name {
				out[name] = append(out[name], q[1])
			}
		}
	}
	return out
}

// TestArmsAreTheProfiles: the copy of the two profiles in the tool is the profiles internal/config names, so the arms cannot
// drift from them; a profile setting the replay neither applies nor lists as not applicable is an error.
func TestArmsAreTheProfiles(t *testing.T) {
	cfg := profilesInConfig(t)
	for _, name := range []string{"bundle-v1", "interactive-v1"} {
		if !slices.Equal(cfg[name], profileSettings[name]) {
			t.Errorf("profile %s: internal/config names %v, the tool's copy has %v", name, cfg[name], profileSettings[name])
		}
	}
	a, err := armOf("A", "bundle-v1")
	if err != nil || !(a.fit && a.stop && a.notes) || a.lean || a.mask || a.summarize {
		t.Fatalf("bundle-v1: %+v, %v", a, err)
	}
	b, err := armOf("B", "interactive-v1")
	if err != nil || !(b.fit && b.stop && b.notes && b.lean && b.mask && b.summarize) {
		t.Fatalf("interactive-v1: %+v, %v", b, err)
	}
	if _, err := armOf("X", "no-such-profile"); err == nil {
		t.Fatal("an unknown profile gave an arm")
	}
	if _, err := armFromSettings("X", "p", []string{"fit_window", "a_new_setting"}); err == nil {
		t.Fatal("a profile setting the replay does not know was accepted")
	}
}

// TestHistoryMatchesCarriesADifferenceIntoLaterTurns: one result that differs from the log in turn 1 takes out every row of
// turn 2 (their history is no longer the log's), and the rows of turn 1 before it stay.
func TestHistoryMatchesCarriesADifferenceIntoLaterTurns(t *testing.T) {
	rs := &recSession{turns: []recTurn{
		{reqs: []recReq{{results: []int{100}}, {results: []int{200}}}},
		{reqs: []recReq{{results: []int{300}}, {results: []int{400}}}},
	}}
	rows := []reqRow{{turn: 1, n: 1}, {turn: 1, n: 2}, {turn: 2, n: 3}, {turn: 2, n: 4}}
	same := &result{rows: rows, finished: [][]int{{100, 200}, {300, 400}}}
	if got := historyMatches(rs, same); !(got[0] && got[1] && got[2] && got[3]) {
		t.Fatalf("every result matches, rows %v", got)
	}
	diff := &result{rows: rows, finished: [][]int{{100, 150}, {300, 400}}} // turn 1's second result differs
	got := historyMatches(rs, diff)
	if !got[0] || !got[1] || got[2] || got[3] {
		t.Fatalf("turn 1's second result differs: want rows [true true false false], got %v", got)
	}
}

// TestKnifeEdgeVerdictIsNeverAPass: passing only with turns left out is INCONCLUSIVE and names the amendment; a plain
// pass says PASS; a failed check says it did not reproduce.
func TestKnifeEdgeVerdictIsNeverAPass(t *testing.T) {
	if v := finalVerdict(true, nil, 0); !strings.Contains(v, "VERDICT: PASS") {
		t.Errorf("registered pass: %s", v)
	}
	v := finalVerdict(true, []string{"s_x turns [3]"}, 3)
	if !strings.Contains(v, "INCONCLUSIVE") || !strings.Contains(v, "-knife-edge 3") || !strings.Contains(v, "not the registered check") {
		t.Errorf("amended pass: %s", v)
	}
	if v := finalVerdict(false, nil, 0); !strings.Contains(v, "INCONCLUSIVE") || !strings.Contains(v, "did not reproduce") {
		t.Errorf("failed check: %s", v)
	}
}

// TestReadSessionRefusesToolsThatCouldChangeSomething: the replay runs logged calls with the real tools and no permission
// engine, so a log with a bash call or an edit is refused whole, naming the tool, and run() fails the replay.
func TestReadSessionRefusesToolsThatCouldChangeSomething(t *testing.T) {
	for _, tool := range []string{"bash", "edit", "write", "task"} {
		root, _ := workspace(t, 1, 5)
		dir := logOf(t, root, []string{"f0.txt"}, []int{400, 800}, "end_turn")
		b, _ := os.ReadFile(filepath.Join(dir, "events.jsonl"))
		bad := strings.Replace(string(b), `"name":"read"`, `"name":"`+tool+`"`, 1)
		if bad == string(b) {
			t.Fatal("the log has no read call to replace")
		}
		os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(bad), 0o644)
		if _, err := readSession(dir); err == nil || !strings.Contains(err.Error(), `"`+tool+`"`) {
			t.Fatalf("%s: readSession gave %v, want an error naming the tool", tool, err)
		}
		var out bytes.Buffer
		if code := run([]string{"-recorded", "16384", dir}, &out); code == 0 || !strings.Contains(out.String(), "VERDICT: FAIL") || !strings.Contains(out.String(), tool) {
			t.Fatalf("%s: run exit %d, output:\n%s", tool, code, out.String())
		}
	}
}

// TestAsRecordedModePrintsTheWithdrawnBanner: the mode that replays the scripted max_tokens stop says on its output that it
// is not a reading.
func TestAsRecordedModePrintsTheWithdrawnBanner(t *testing.T) {
	root, names := workspace(t, 2, 10)
	dir := logOf(t, root, names, []int{400, 900, 1300}, "end_turn")
	var out bytes.Buffer
	run([]string{"-cut-replies-as-recorded", "-windows", "100000", "-recorded", "100000", "-root", root, dir}, &out)
	if !strings.Contains(out.String(), "WITHDRAWN: NOT A READING") {
		t.Fatalf("no banner:\n%s", out.String())
	}
	out.Reset()
	run([]string{"-windows", "100000", "-recorded", "100000", "-root", root, dir}, &out)
	if strings.Contains(out.String(), "WITHDRAWN") {
		t.Fatalf("the default mode printed the banner:\n%s", out.String())
	}
}

// TestFitOLSBoundsAnUnbelievableLine: a line steeper than maxSlope, or one with a negative intercept, is not used; the
// bounded ratio fit through the totals is, held inside [minSlope, maxSlope], and marked.
func TestFitOLSBoundsAnUnbelievableLine(t *testing.T) {
	for name, pts := range map[string][2][]float64{
		"too steep":          {{100, 200, 400}, {200, 400, 800}},    // 2 tokens a byte
		"negative intercept": {{1000, 1010, 1020}, {100, 400, 700}}, // slope 30, intercept far below zero
		"negative slope":     {{1000, 2000, 3000}, {900, 600, 300}}, // fewer tokens for more bytes
	} {
		f := fitOLS(pts[0], pts[1])
		if !f.Bounded || f.Intercept != 0 || f.Slope < minSlope || f.Slope > maxSlope {
			t.Errorf("%s: fit %+v, want a bounded ratio fit", name, f)
		}
	}
}

// sentLog writes the one-turn log logOf writes, with a request.sent before each request carrying bytes[i], as tack has
// recorded since #277.
func sentLog(t *testing.T, root string, paths []string, prompts, sent []int, end string) string {
	t.Helper()
	dir := logOf(t, root, paths, prompts, end)
	b, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	req := 0
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.Contains(l, `"type":"assistant.message"`) {
			out = append(out, ev(0, "request.sent", proto.RequestSent{Request: req + 1, Server: "s", Model: "m", Bytes: sent[req]}))
			req++
		}
		out = append(out, l)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestFitMeasuredUsesTheLogsBytes: a log carrying wire bytes is fitted on its own (bytes, prompt) pairs, and the first
// message is padded so the replay's first request has exactly the log's bytes: the head the log's request carried.
func TestFitMeasuredUsesTheLogsBytes(t *testing.T) {
	root, names := workspace(t, 3, 20)
	bare := logOf(t, root, names, make([]int, len(names)+1), "end_turn")
	rs0, err := readSession(bare)
	if err != nil {
		t.Fatal(err)
	}
	if rs0.measured() {
		t.Fatal("a log with no request.sent bytes reads as measured")
	}
	first, err := replay(context.Background(), rs0, root, armA, 1<<20, replayOpt{fit: fitPrompt{Slope: 0.3}})
	if err != nil {
		t.Fatal(err)
	}
	const head = 1500 // what the log's requests carried that the replay's do not
	truth := fitPrompt{Intercept: 200, Slope: 0.3}
	sent, prompts := make([]int, len(first.rows)), make([]int, len(first.rows))
	for k, row := range first.rows {
		sent[k] = row.bytes + head
		prompts[k] = truth.tokens(sent[k])
	}
	dir := sentLog(t, root, names, prompts, sent, "end_turn")
	rs, err := readSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !rs.measured() || rs.turns[0].reqs[1].bytes != sent[1] {
		t.Fatalf("bytes not read: %+v", rs.turns[0].reqs)
	}
	got, n, pad, err := fitFor(context.Background(), rs, root, 1<<20, replayOpt{})
	if err != nil {
		t.Fatal(err)
	}
	if n != len(sent) || absf(got.Slope-0.3) > 0.001 || absf(got.Intercept-200) > 2 || got.Bounded {
		t.Fatalf("fit %+v on %d requests; want {200 0.3} on %d", got, n, len(sent))
	}
	r, err := replay(context.Background(), rs, root, armA, 1<<20, replayOpt{fit: got, pad: pad})
	if err != nil {
		t.Fatal(err)
	}
	if r.rows[0].bytes != sent[0] {
		t.Fatalf("padded by %d: the replay's first request is %d bytes, the log's %d", pad, r.rows[0].bytes, sent[0])
	}
}

// TestRunningPastTheScriptIsMarkedAndInvalid: the log's turn ended on a tool call's reply with nothing after it, so the
// replay's loop asks for a second request the script does not hold. That turn is marked as run out, its request count
// differs from the log's, its rows are left out of the residuals, and run reads no arm B row.
func TestRunningPastTheScriptIsMarkedAndInvalid(t *testing.T) {
	root, names := workspace(t, 1, 5)
	in, _ := json.Marshal(map[string]any{"path": names[0]})
	rs := &recSession{root: root, turns: []recTurn{{text: "read it", stop: "end_turn", reqs: []recReq{
		{reply: []proto.ModelBlock{{Type: "tool_use", ID: "c", Name: "read", Input: in}}, stop: "tool_use", prompt: 500, results: []int{1}},
	}}}}
	r, err := replay(context.Background(), rs, root, armA, 1<<20, replayOpt{fit: fitPrompt{Slope: 0.3}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ranOut) != 1 || !r.ranOut[0] {
		t.Fatalf("ranOut %v: the turn's second request was past the script", r.ranOut)
	}
	v := checkValidity(rs, r, 1<<20, 0)
	if v.ok() || len(v.ranOut) != 1 || len(v.misaligned) != 1 || v.paired != 0 {
		t.Fatalf("validity %+v: want not ok, turn 1 run out and misaligned, no rows paired", v)
	}
	if !v.sameStops {
		t.Fatalf("endings %v and %v: this test needs them equal, so only the new checks can fail it", v.stopsLog, v.stopsRepl)
	}
	var out bytes.Buffer
	report(&out, rs, r)
	if !strings.Contains(out.String(), "script ran out") {
		t.Fatalf("report does not mark the turn:\n%s", out.String())
	}
	if match := historyMatches(rs, r); slices.Contains(match, true) {
		t.Fatalf("rows of a misaligned turn count as matching: %v", match)
	}
}

// TestSearchRunsOnKen: with a searcher, a recorded search call is run against ken over the workspace and returns its
// hits; without one it is an error result, as the first version answered it. A log whose model leaned on search could
// not be reproduced without it.
func TestSearchRunsOnKen(t *testing.T) {
	root := t.TempDir()
	src := "package demo\n\n// Rank orders the hits by their score.\nfunc Rank(scores []float64) []int {\n\treturn nil\n}\n"
	if err := os.WriteFile(filepath.Join(root, "rank.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	chunk.Register(kensearch.Chunker, treesitter.New())
	k, err := kensearch.Open(context.Background(), root, kensearch.Options{Mode: "bm25", Log: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	rs := &recSession{root: root, turns: []recTurn{{text: "find it", stop: "end_turn", reqs: []recReq{
		{reply: []proto.ModelBlock{{Type: "tool_use", ID: "c", Name: "search", Input: json.RawMessage(`{"query":"Rank scores"}`)}}, stop: "tool_use", results: []int{1}},
		{reply: []proto.ModelBlock{{Type: "text", Text: "found"}}, stop: "end_turn"},
	}}}}
	got := func(o replayOpt) int {
		r, err := replay(context.Background(), rs, root, armA, 1<<20, o)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.finished) != 1 || len(r.finished[0]) != 1 {
			t.Fatalf("results %v", r.finished)
		}
		return r.finished[0][0]
	}
	with, without := got(replayOpt{fit: fitPrompt{Slope: 0.3}, search: k}), got(replayOpt{fit: fitPrompt{Slope: 0.3}})
	if with <= without || with < len("rank.go") {
		t.Fatalf("search result %d bytes with ken, %d without: want ken's hits, larger than the error", with, without)
	}
}

// TestExactPromptWhereTheRequestIsTheLogs: with exact on, a replayed request whose wire bytes equal the log's request
// in the same place is given the log's recorded prompt, however far that is from the map; a request whose bytes differ
// gets the map's estimate. The recorded prompts here are the map plus an offset no line could fit, so only the
// recorded value can match them.
func TestExactPromptWhereTheRequestIsTheLogs(t *testing.T) {
	root, names := workspace(t, 3, 20)
	rs0, err := readSession(logOf(t, root, names, make([]int, len(names)+1), "end_turn"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := replay(context.Background(), rs0, root, armA, 1<<20, replayOpt{fit: fitPrompt{Slope: 0.3}})
	if err != nil {
		t.Fatal(err)
	}
	const head = 800
	fit := fitPrompt{Intercept: 100, Slope: 0.3}
	sent, prompts := make([]int, len(first.rows)), make([]int, len(first.rows))
	for k, row := range first.rows {
		sent[k] = row.bytes + head
		prompts[k] = fit.tokens(sent[k]) + 37*(k+1)
	}
	sent[2]++ // the log's third request is one byte larger than the replay's will be
	rs, err := readSession(sentLog(t, root, names, prompts, sent, "end_turn"))
	if err != nil {
		t.Fatal(err)
	}
	pad := head - 4
	r, err := replay(context.Background(), rs, root, armA, 1<<20, replayOpt{fit: fit, pad: pad, exact: true})
	if err != nil {
		t.Fatal(err)
	}
	for k, row := range r.rows {
		if k == 2 {
			if row.exact || row.prompt != fit.tokens(row.bytes) {
				t.Errorf("request 3 (bytes %d, log %d): exact %v, prompt %d; want the map's %d", row.bytes, sent[k], row.exact, row.prompt, fit.tokens(row.bytes))
			}
			continue
		}
		if !row.exact || row.prompt != prompts[k] {
			t.Errorf("request %d (bytes %d, log %d): exact %v, prompt %d; want the recorded %d", k+1, row.bytes, sent[k], row.exact, row.prompt, prompts[k])
		}
	}
	if off, err := replay(context.Background(), rs, root, armA, 1<<20, replayOpt{fit: fit, pad: pad}); err != nil {
		t.Fatal(err)
	} else if off.rows[0].exact || off.rows[0].prompt == prompts[0] {
		t.Errorf("exact off: request 1 got the recorded prompt %d", off.rows[0].prompt)
	}
}

// TestCountTokensFindsTheLogsRequest: count_tokens's body lacks the stream field /v1/messages carries, so a count of a
// body streamFieldBytes shorter than the log's next request is that request, and gets its recorded prompt.
func TestCountTokensFindsTheLogsRequest(t *testing.T) {
	s := &scripted{fit: fitPrompt{Slope: 0.25}, exact: true}
	s.setTurn([]recReq{{bytes: 1000, prompt: 777}})
	count := func(n int) int {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader(strings.Repeat("x", n))))
		var out struct {
			InputTokens int `json:"input_tokens"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out.InputTokens
	}
	if got := count(1000 - streamFieldBytes); got != 777 {
		t.Errorf("the log's request, counted: %d, want 777", got)
	}
	if got := count(1000); got != s.fit.tokens(1000+streamFieldBytes) {
		t.Errorf("a different request, counted: %d, want the map's %d", got, s.fit.tokens(1000+streamFieldBytes))
	}
}
