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
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/kenrun"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/shell"
)

var update = flag.Bool("update", false, "re-record testdata/run-ken.json against the scripted model")

const kenQuestion = kenrun.Question

// kenScript is the model's side of the recorded run: grep for the definition, read it, answer. It is scripted (a
// stand-in for a model, through goinfertest's goinfer-framed server); re-recording against a real model with
// `tack run --record` replaces it without changing the test.
func kenScript() *goinfertest.Scripted {
	return goinfertest.NewScripted("qwen2.5-7b-instruct-q4_k_m", 16384,
		goinfertest.Calls("", "toolu_1", "grep", `{"pattern":"func applyTokenBudget"}`),
		goinfertest.Calls("", "toolu_2", "read", `{"path":"mcp/token_budget.go","offset":62,"limit":22}`),
		goinfertest.Says("`applyTokenBudget` is defined at mcp/token_budget.go:70. It returns the kept prefix of the "+
			"results, how many were dropped, and the approximate token total of the kept set."))
}

// writeConfig writes a config for a server at url. It ends with a [run] table that pins profile "none", so a test turns on
// exactly the settings it appends and a cassette replays the requests it was recorded with; a test appends [run] keys,
// not a [run] header.
func writeConfig(t *testing.T, url string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	body := "state_dir = \"" + filepath.Join(dir, "state") + "\"\n[servers.local]\nkind = \"goinfer-remote\"\nurl = \"" + url + "\"\n" +
		"[run]\nprofile = \"none\"\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRunAnswersAQuestionAboutKenFromACassette is P0's exit check (DESIGN §16): tack run answers a question about ken
// from a cassette, through the whole --no-daemon path: the CLI, the protocol over a pipe, the core, the loop, and the
// real grep and read tools over a slice of ken. The replay is strict, so the test also fails if anything tack sends
// to the model changes: the system prompt, the tool schemas, or the tool results.
func TestRunAnswersAQuestionAboutKenFromACassette(t *testing.T) {
	cass := filepath.Join("testdata", "run-ken.json")
	ws := filepath.Join("testdata", "ken")
	var stdout, stderr bytes.Buffer
	var code int
	if *update {
		script := kenScript()
		ts := httptest.NewServer(script)
		defer ts.Close()
		code = dispatch([]string{"run", "--config", writeConfig(t, ts.URL), "--workspace", ws, "--record", cass, kenQuestion}, &stdout, &stderr)
		if script.Left() != 0 {
			t.Fatalf("%d scripted replies unused", script.Left())
		}
	} else {
		code = dispatch([]string{"run", "--config", writeConfig(t, "http://cassette.invalid"), "--workspace", ws, "--replay", cass, kenQuestion}, &stdout, &stderr)
	}
	if code != exitOK {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if why := kenrun.Check(stdout.String(), stderr.String()); why != nil {
		t.Fatalf("%s\nstdout:\n%s\nstderr:\n%s", strings.Join(why, "; "), stdout.String(), stderr.String())
	}
}

func TestRunJSONIsCleanEvents(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := dispatch([]string{"run", "--json", "--config", writeConfig(t, "http://cassette.invalid"), "--workspace",
		filepath.Join("testdata", "ken"), "--replay", filepath.Join("testdata", "run-ken.json"), kenQuestion}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if !strings.Contains(lines[len(lines)-1], `"type":"turn.end"`) {
		t.Fatalf("last line %q", lines[len(lines)-1])
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, `{"seq":`) {
			t.Fatalf("stdout carries something other than events: %q", l)
		}
	}
}

func TestRunUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := dispatch([]string{"run"}, &out, &errb); code != exitUsage {
		t.Fatalf("no question: exit %d", code)
	}
	if code := dispatch([]string{"frobnicate"}, &out, &errb); code != exitUsage {
		t.Fatalf("unknown command: exit %d", code)
	}
}

// TestRunFitWindowReachesTheLoop: [run] fit_window in config.toml reaches the loop through tack run and the core. With a
// window the scripted model has nearly filled, a long read comes back as the nearly-full note with the setting on, and
// as the plain capped output with it off.
func TestRunFitWindowReachesTheLoop(t *testing.T) {
	ws := t.TempDir()
	var big strings.Builder
	for range 300 {
		big.WriteString("a line of a long file, long enough to count\n")
	}
	if err := os.WriteFile(filepath.Join(ws, "big.txt"), []byte(big.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(fit bool) string {
		t.Helper()
		// The scripted model reports 100 prompt and 20 output tokens; with max_tokens 256 and the 512-token margin, this
		// window leaves 100 tokens, under the 1 KiB minimum at any rate the loop allows.
		script := goinfertest.NewScripted("m", 100+20+256+512+100,
			goinfertest.Calls("", "toolu_1", "read", `{"path":"big.txt","offset":1,"limit":300}`), goinfertest.Says("ok"))
		ts := httptest.NewServer(script)
		defer ts.Close()
		cfg := writeConfig(t, ts.URL)
		f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(f, "max_tokens = 256\nfit_window = %v\n", fit)
		f.Close()
		var stdout, stderr bytes.Buffer
		if code := dispatch([]string{"run", "--json", "--config", cfg, "--workspace", ws, "read big.txt"}, &stdout, &stderr); code != exitOK {
			t.Fatalf("fit_window %v: exit %d: %s", fit, code, stderr.String())
		}
		for l := range strings.SplitSeq(stdout.String(), "\n") {
			if strings.Contains(l, `"type":"tool.finished"`) {
				return l
			}
		}
		t.Fatalf("fit_window %v: no tool.finished in\n%s", fit, stdout.String())
		return ""
	}
	if on := run(true); !strings.Contains(on, "[window nearly full: this output") {
		t.Errorf("fit_window = true did not reach the loop: %.300s", on)
	}
	if off := run(false); strings.Contains(off, "window nearly full") || !strings.Contains(off, "a line of a long file") {
		t.Errorf("fit_window = false changed the result: %.300s", off)
	}
}

// TestRunStopRepeatsExitsNine: [run] stop_repeats reaches the loop through tack run, and a turn the repeat rule ends
// exits with exitRepeatLoop. Off, the same model runs to its own answer and exits 0.
func TestRunStopRepeatsExitsNine(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n"), 0o644)
	run := func(on bool) int {
		t.Helper()
		var replies []goinfertest.Reply
		for i := 0; i <= 8; i++ {
			replies = append(replies, goinfertest.Calls("", fmt.Sprintf("g%d", i), "grep", `{"pattern":"nothing matches this"}`))
		}
		script := goinfertest.NewScripted("m", 16384, append(replies, goinfertest.Says("gave up"))...)
		ts := httptest.NewServer(script)
		defer ts.Close()
		cfg := writeConfig(t, ts.URL)
		f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
		fmt.Fprintf(f, "stop_repeats = %v\n", on)
		f.Close()
		var stdout, stderr bytes.Buffer
		return dispatch([]string{"run", "--json", "--config", cfg, "--workspace", ws, "find it"}, &stdout, &stderr)
	}
	if code := run(true); code != exitRepeatLoop {
		t.Errorf("stop_repeats = true: exit %d, want %d", code, exitRepeatLoop)
	}
	if code := run(false); code != exitOK {
		t.Errorf("stop_repeats = false: exit %d, want 0", code)
	}
}

// TestReplayRepeatsMatchesTheLiveRule: the same scripted loop through tack run, once with stop_repeats off and once
// on, with result_notes off and then on. Replaying the off run's events (pilot.ReplayRepeats) stops at the request
// where the live rule ended the on run, and counts every later request of the off run as saved; notes, whose repeat
// counts change every call, do not move the stop.
func TestReplayRepeatsMatchesTheLiveRule(t *testing.T) {
	for _, notes := range []bool{false, true} {
		replayMatchesLive(t, notes)
	}
}

func replayMatchesLive(t *testing.T, notes bool) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n"), 0o644)
	run := func(on bool) string {
		t.Helper()
		replies := []goinfertest.Reply{goinfertest.Calls("", "r0", "read", `{"path":"a.go"}`)}
		for i := range 12 { // two calls a response: one repeats unchanged, one varies
			replies = append(replies, goinfertest.Calls("", fmt.Sprintf("g%d", i), "grep", `{"pattern":"nothing matches this"}`,
				fmt.Sprintf("v%d", i), "glob", fmt.Sprintf(`{"pattern":"*%d.go"}`, i)))
		}
		script := goinfertest.NewScripted("m", 16384, append(replies, goinfertest.Says("gave up"))...)
		ts := httptest.NewServer(script)
		defer ts.Close()
		cfg := writeConfig(t, ts.URL)
		f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
		fmt.Fprintf(f, "stop_repeats = %v\nresult_notes = %v\nmax_tool_calls = 100\n", on, notes)
		f.Close()
		var stdout, stderr bytes.Buffer
		dispatch([]string{"run", "--json", "--config", cfg, "--workspace", ws, "find it"}, &stdout, &stderr)
		p := filepath.Join(t.TempDir(), "events.jsonl")
		os.WriteFile(p, stdout.Bytes(), 0o644)
		return p
	}
	off, err := pilot.ReplayRepeats(run(false), nil)
	if err != nil {
		t.Fatal(err)
	}
	onPath := run(true)
	if b, _ := os.ReadFile(onPath); notes != strings.Contains(string(b), loop.GrepEmptyNote) {
		t.Fatalf("result_notes = %v, but the live events carry the empty-grep note: %v", notes, !notes)
	}
	on, err := pilot.ReplayRepeats(onPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !off.Stopped || off.StopRequest != on.Requests || off.StopTool != "grep" || off.Repeats != 8 {
		t.Fatalf("notes %v: replay of the off run %+v; the live rule ended the on run after request %d", notes, off, on.Requests)
	}
	if off.SavedRequests != off.Requests-on.Requests || off.SavedSecs < 0 {
		t.Fatalf("saved %d requests (%v s); the off run sent %d, the on run %d", off.SavedRequests, off.SavedSecs, off.Requests, on.Requests)
	}
}

// TestRunNoInstructionsOverridesWhole: [run] no_instructions keeps the workspace's CLAUDE.md out of the first message
// even under --instructions whole, as calibration §4.8's arm B needs; without it, the file is loaded whole.
func TestRunNoInstructionsOverridesWhole(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("Rule: stage explicit paths.\n"), 0o644)
	first := func(none bool) string {
		t.Helper()
		ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
		defer ts.Close()
		cfg := writeConfig(t, ts.URL)
		f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
		fmt.Fprintf(f, "no_instructions = %v\n", none)
		f.Close()
		var stdout, stderr bytes.Buffer
		if code := dispatch([]string{"run", "--json", "--instructions", "whole", "--config", cfg, "--workspace", ws, "hi"}, &stdout, &stderr); code != exitOK {
			t.Fatalf("no_instructions %v: exit %d: %s", none, code, stderr.String())
		}
		return userMessageLine(stdout.String())
	}
	if l := first(false); !strings.Contains(l, "Rule: stage explicit paths.") {
		t.Errorf("whole: the first message lacks CLAUDE.md: %s", l)
	}
	if l := first(true); strings.Contains(l, "Rule: stage explicit paths.") || strings.Contains(l, "Project instructions") {
		t.Errorf("no_instructions: the first message carries CLAUDE.md: %s", l)
	}
}

// TestPreflightClosesItsKit: the preflight's edit kit is closed when the preflight ends, pass or fail, so its sandbox
// temporary directory does not outlive it.
func TestPreflightClosesItsKit(t *testing.T) {
	for _, exit := range []int{0, 1} {
		closed := 0
		edit := func(root string, _ sandbox.Target) (core.EditKit, error) {
			return core.EditKit{Shell: fixedShell{exit: exit}, Close: func() error { closed++; return nil }}, nil
		}
		runPreflight(context.Background(), edit, t.TempDir(), "go version", io.Discard)
		if closed != 1 {
			t.Errorf("preflight exiting %d closed its kit %d times, want 1", exit, closed)
		}
	}
}

type fixedShell struct{ exit int }

func (s fixedShell) Run(context.Context, string, time.Duration) (shell.Result, error) {
	return shell.Result{Exit: s.exit, Output: "go version go1\n"}, nil
}

// TestRunInstructionsHead: [run] instructions_head loads the instruction file's budgeted head, not the whole file, under
// --instructions whole, framed as reference notes and placed before the statement, which ends the message under "Task:".
func TestRunInstructionsHead(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("# notes\n\n## Rules\n\nStage explicit paths.\n\n## Tests\n\nRun the canary.\n"), 0o644)
	ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
	defer ts.Close()
	cfg := writeConfig(t, ts.URL)
	f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	fmt.Fprint(f, "instructions_head = true\n")
	f.Close()
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"run", "--json", "--instructions", "whole", "--config", cfg, "--workspace", ws, "hi"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	first := userMessageLine(stdout.String())
	if !strings.Contains(first, "Stage explicit paths.") || strings.Contains(first, "Run the canary.") || !strings.Contains(first, "## Tests") {
		t.Fatalf("the first message is not the head: %s", first)
	}
	var ev struct {
		Payload struct {
			Content []struct{ Text string }
		}
	}
	if err := json.Unmarshal([]byte(first), &ev); err != nil || len(ev.Payload.Content) != 1 {
		t.Fatalf("first event: %v %s", err, first)
	}
	if msg := ev.Payload.Content[0].Text; !strings.HasPrefix(msg, "Project notes from CLAUDE.md, for reference:\n\n") || !strings.HasSuffix(msg, "\n\nTask: hi") {
		t.Fatalf("the notes come first and the task last, labelled:\n%s", msg)
	}
}

// TestRunInjectContext: [run] inject_context puts the code ken finds for the statement into the first message, after the
// instruction head and before the task, which still ends the message; with it off, the message carries none.
func TestRunInjectContext(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("# notes\n\nStage explicit paths.\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module m\n"), 0o644)
	os.MkdirAll(filepath.Join(ws, "pkg"), 0o755)
	os.WriteFile(filepath.Join(ws, "pkg", "a.go"), []byte("package pkg\n\n// Target is the code to fix.\nfunc Target() int { return 1 }\n"), 0o644)
	statement := "Fix `pkg.Target` so it returns 2."
	firstMessage := func(inject bool) string {
		ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
		defer ts.Close()
		cfg := writeConfig(t, ts.URL)
		f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
		fmt.Fprintf(f, "instructions_head = true\ninject_context = %v\n", inject)
		f.Close()
		var stdout, stderr bytes.Buffer
		if code := dispatch([]string{"run", "--json", "--instructions", "whole", "--config", cfg, "--workspace", ws, statement}, &stdout, &stderr); code != exitOK {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		var ev struct {
			Payload struct {
				Content []struct{ Text string }
			}
		}
		first := userMessageLine(stdout.String())
		if err := json.Unmarshal([]byte(first), &ev); err != nil || len(ev.Payload.Content) != 1 {
			t.Fatalf("first event: %v %s", err, first)
		}
		return ev.Payload.Content[0].Text
	}
	msg := firstMessage(true)
	head, code, task := strings.Index(msg, "Stage explicit paths."), strings.Index(msg, "Code that may be relevant"), strings.Index(msg, "\n\nTask: ")
	if head < 0 || code < head || task < code || !strings.HasSuffix(msg, "\n\nTask: "+statement) ||
		!strings.Contains(msg, "pkg/a.go, lines 3-4:\n```go\n// Target is the code to fix.\nfunc Target() int { return 1 }\n```") {
		t.Fatalf("want the head, then the code, then the task:\n%s", msg)
	}
	if msg := firstMessage(false); strings.Contains(msg, "Code that may be relevant") || !strings.HasSuffix(msg, "\n\nTask: "+statement) {
		t.Fatalf("inject_context off still injects, or moves the task:\n%s", msg)
	}
}

// TestRunRepoMap: [run] repo_map puts the workspace's map into the first message after the instruction head; with
// inject_context too, the order is head, map, injected code, task; with it off, there is no map.
func TestRunRepoMap(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("# notes\n\nStage explicit paths.\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module m\n"), 0o644)
	os.MkdirAll(filepath.Join(ws, "pkg"), 0o755)
	os.WriteFile(filepath.Join(ws, "pkg", "a.go"), []byte("package pkg\n\n// Target is the code to fix.\nfunc Target() int { return 1 }\n"), 0o644)
	statement := "Fix `pkg.Target` so it returns 2."
	firstMessage := func(settings string) string {
		ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
		defer ts.Close()
		cfg := writeConfig(t, ts.URL)
		f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
		fmt.Fprintf(f, "instructions_head = true\n%s", settings)
		f.Close()
		var stdout, stderr bytes.Buffer
		if code := dispatch([]string{"run", "--json", "--instructions", "whole", "--config", cfg, "--workspace", ws, statement}, &stdout, &stderr); code != exitOK {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		var ev struct {
			Payload struct {
				Content []struct{ Text string }
			}
		}
		first := userMessageLine(stdout.String())
		if err := json.Unmarshal([]byte(first), &ev); err != nil || len(ev.Payload.Content) != 1 {
			t.Fatalf("first event: %v %s", err, first)
		}
		return ev.Payload.Content[0].Text
	}
	msg := firstMessage("repo_map = true\n")
	head, m, task := strings.Index(msg, "Stage explicit paths."), strings.Index(msg, "Repository map ("), strings.Index(msg, "\n\nTask: ")
	if head < 0 || m < head || task < m || !strings.Contains(msg, "\npkg/a.go: Target\n\nTask: ") || !strings.HasSuffix(msg, "Task: "+statement) {
		t.Fatalf("want the head, then the map, then the task:\n%s", msg)
	}
	msg = firstMessage("repo_map = true\ninject_context = true\n")
	m, code := strings.Index(msg, "Repository map ("), strings.Index(msg, "Code that may be relevant")
	if m < 0 || code < m || strings.Index(msg, "\n\nTask: ") < code {
		t.Fatalf("want the map before the injected code, and both before the task:\n%s", msg)
	}
	if msg := firstMessage(""); strings.Contains(msg, "Repository map (") {
		t.Fatalf("repo_map off still maps:\n%s", msg)
	}
}

// userMessageLine is the first user.message line of tack run --json's output: the session's first message as the
// model was sent it. The log's first event is session.created.
func userMessageLine(out string) string {
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, `"type":"user.message"`) {
			return line
		}
	}
	return ""
}

// TestRunSummaryRetrieveNeedsNoKen: [run] summary_retrieve re-retrieves after a summary with no [ken] section, from an
// index of its own that adds no tool (C12's arm C, calibration §18): the compaction's summary ends with the open
// thread's current code, and the requests offer no search tool. Without the index, C would run exactly as B.
func TestRunSummaryRetrieveNeedsNoKen(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module m\n"), 0o644)
	os.MkdirAll(filepath.Join(ws, "mcp"), 0o755)
	os.WriteFile(filepath.Join(ws, "mcp", "token_budget.go"), []byte("package mcp\n\n// applyTokenBudget trims hits to the budget.\nfunc applyTokenBudget() {}\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "big.txt"), []byte(strings.Repeat("filler line of the big file\n", 300)), 0o644)
	read := json.RawMessage(`{"path":"big.txt","offset":1,"limit":300}`)
	grows := func(id string) goinfertest.Reply {
		return goinfertest.Reply{Body: goinfertest.SSEWithReuse("tool_use", 7000, 0, 20, proto.ModelBlock{Type: "tool_use", ID: id, Name: "read", Input: read})}
	}
	var sum strings.Builder
	for _, h := range loop.SummaryHeadings {
		sum.WriteString("## " + h + "\n\n")
		switch h {
		case "Next steps":
			sum.WriteString("find applyTokenBudget\n\n")
		default:
			sum.WriteString("(none)\n\n")
		}
	}
	script := goinfertest.NewScripted("m", 8000, grows("t1"), grows("t2"), grows("t3"), grows("t4"),
		goinfertest.Says(strings.TrimSpace(sum.String())), grows("t5"), goinfertest.Says("done"))
	ts := httptest.NewServer(script)
	defer ts.Close()
	cfg := writeConfig(t, ts.URL)
	f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	fmt.Fprint(f, "summarize = true\nsummary_retrieve = true\n")
	f.Close()
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"run", "--json", "--config", cfg, "--workspace", ws, "read big.txt"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var summary string
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		var ev struct {
			Type    proto.EventType  `json:"type"`
			Payload proto.Compaction `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == proto.EvCompaction && ev.Payload.Summary != "" {
			summary = ev.Payload.Summary
		}
	}
	if !strings.Contains(summary, "(re-read at compaction)") || !strings.Contains(summary, "func applyTokenBudget() {}") {
		t.Fatalf("no retrieved section in the summary with no [ken]:\n%s\nstderr:\n%s", summary, stderr.String())
	}
	for _, body := range script.Requests {
		if b := string(body); strings.Contains(b, `"name":"search"`) || strings.Contains(b, `"name":"symbol"`) {
			t.Fatalf("summary_retrieve's index gave the model a ken tool:\n%.400s", body)
		}
	}
}

// TestRunSummaryStatements: [run] summary_statements reaches the loop from the config file: the summarizer's request forces
// the update_summary call, and the logged summary has the line it adds.
func TestRunSummaryStatements(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "big.txt"), []byte(strings.Repeat("filler line of the big file\n", 300)), 0o644)
	read := json.RawMessage(`{"path":"big.txt","offset":1,"limit":300}`)
	grows := func(id string) goinfertest.Reply {
		return goinfertest.Reply{Body: goinfertest.SSEWithReuse("tool_use", 7000, 0, 20, proto.ModelBlock{Type: "tool_use", ID: id, Name: "read", Input: read})}
	}
	script := goinfertest.NewScripted("m", 8000, grows("t1"), grows("t2"), grows("t3"), grows("t4"),
		goinfertest.Calls("", "s1", "update_summary", `{"add":[{"heading":"Done","text":"read the filler"}],"change":[],"end":[]}`),
		grows("t5"), goinfertest.Says("done"))
	ts := httptest.NewServer(script)
	defer ts.Close()
	cfg := writeConfig(t, ts.URL)
	f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	fmt.Fprint(f, "summarize = true\nsummary_statements = true\n")
	f.Close()
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"run", "--json", "--config", cfg, "--workspace", ws, "read big.txt"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `## Done\n- read the filler`) {
		t.Fatalf("no summary written by statements:\n%s", stderr.String())
	}
}

// TestRunSummaryRetrieveReadsTheCurrentCode: a file that matched when summary_retrieve's index opened and was changed
// on disk after (here between two requests) comes back in the summary's section as it is now, not as it was at Open: the
// section is "current code". This run is read-only, so it covers the hit-file sync only; a file the session wrote,
// edited or changed by bash is covered in internal/loop (TestRetrieveSyncsTheFilesTheSessionChanged,
// TestABashCallMayHaveChangedAnyFile).
func TestRunSummaryRetrieveReadsTheCurrentCode(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module m\n"), 0o644)
	os.MkdirAll(filepath.Join(ws, "mcp"), 0o755)
	src := filepath.Join(ws, "mcp", "token_budget.go")
	os.WriteFile(src, []byte("package mcp\n\n// applyTokenBudget trims hits to the budget.\nfunc applyTokenBudget() {}\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "big.txt"), []byte(strings.Repeat("filler line of the big file\n", 300)), 0o644)
	read := json.RawMessage(`{"path":"big.txt","offset":1,"limit":300}`)
	grows := func(id string) goinfertest.Reply {
		return goinfertest.Reply{Body: goinfertest.SSEWithReuse("tool_use", 7000, 0, 20, proto.ModelBlock{Type: "tool_use", ID: id, Name: "read", Input: read})}
	}
	var sum strings.Builder
	for _, h := range loop.SummaryHeadings {
		sum.WriteString("## " + h + "\n\n")
		if h == "Next steps" {
			sum.WriteString("find applyTokenBudget\n\n")
		} else {
			sum.WriteString("(none)\n\n")
		}
	}
	script := goinfertest.NewScripted("m", 8000, grows("t1"), grows("t2"), grows("t3"), grows("t4"),
		goinfertest.Says(strings.TrimSpace(sum.String())), grows("t5"), goinfertest.Says("done"))
	n := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			if n++; n == 2 { // after the index opened, before the summary: the model's edit, made on disk
				os.WriteFile(src, []byte("package mcp\n\n// applyTokenBudget trims hits to the budget.\nfunc applyTokenBudget() int { return 7 }\n"), 0o644)
			}
		}
		script.ServeHTTP(w, r)
	}))
	defer ts.Close()
	cfg := writeConfig(t, ts.URL)
	f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	fmt.Fprint(f, "summarize = true\nsummary_retrieve = true\n")
	f.Close()
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"run", "--json", "--config", cfg, "--workspace", ws, "read big.txt"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var summary string
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		var ev struct {
			Type    proto.EventType  `json:"type"`
			Payload proto.Compaction `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == proto.EvCompaction && ev.Payload.Summary != "" {
			summary = ev.Payload.Summary
		}
	}
	if !strings.Contains(summary, "func applyTokenBudget() int { return 7 }") || strings.Contains(summary, "func applyTokenBudget() {}") {
		t.Fatalf("the section is not the current code:\n%s", summary)
	}
}

// TestWriteConfigPinsNoProfile: the config every cassette and single-feature test here runs with resolves to profile
// "none" with no switch on, so a cassette replays the requests it was recorded with, whatever the default profile is.
// An appended [run] key lands in that table.
func TestWriteConfigPinsNoProfile(t *testing.T) {
	cfg := writeConfig(t, "http://cassette.invalid")
	c, err := config.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.AppliedProfile() != "none" || len(c.Run.On()) != 0 {
		t.Fatalf("profile %q, on %v; want none and nothing on", c.Run.AppliedProfile(), c.Run.On())
	}
	f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("verify_done = true\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if c, err = config.Load(cfg); err != nil || !slices.Equal(c.Run.On(), []string{"verify_done"}) {
		t.Fatalf("an appended key: %v, %v", c, err)
	}
}

// TestRunUnderTheDefaultProfile: tack run with a config that names no profile, so bundle-v1 applies. A plain run, with
// no --instructions, loads the instruction file's budgeted head, as the measured runs had it. An explicit
// --instructions whole loads the whole file even though the profile turns on instructions_head; an instructions_head the
// file sets still gives the head, as in the registered arms; and an old config with no_instructions = true still loads
// and keeps the file out, over the profile's head.
func TestRunUnderTheDefaultProfile(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("# notes\n\n## Rules\n\nStage explicit paths.\n\n## Tests\n\nRun the canary.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first := func(run string, flags ...string) string {
		t.Helper()
		ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
		defer ts.Close()
		dir := t.TempDir()
		cfg := filepath.Join(dir, "config.toml")
		body := "state_dir = \"" + filepath.Join(dir, "state") + "\"\n[servers.local]\nkind = \"goinfer-remote\"\nurl = \"" + ts.URL + "\"\n" + run
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := config.Load(cfg)
		if err != nil {
			t.Fatalf("%q: %v", run, err)
		}
		if c.Run.AppliedProfile() != config.DefaultProfile || c.Run.Profile != "" {
			t.Fatalf("%q: applied %q, file's %q", run, c.Run.AppliedProfile(), c.Run.Profile)
		}
		var stdout, stderr bytes.Buffer
		args := append(append([]string{"run", "--json"}, flags...), "--config", cfg, "--workspace", ws, "hi")
		if code := dispatch(args, &stdout, &stderr); code != exitOK {
			t.Fatalf("%q %q: exit %d: %s", run, flags, code, stderr.String())
		}
		return userMessageLine(stdout.String())
	}
	if l := first(""); !strings.Contains(l, "Stage explicit paths.") || strings.Contains(l, "Run the canary.") || !strings.Contains(l, "## Tests") {
		t.Errorf("a plain run under bundle-v1: not the head, as the measured runs had it: %s", l)
	}
	if l := first("", "--instructions", "whole"); !strings.Contains(l, "Stage explicit paths.") || !strings.Contains(l, "Run the canary.") {
		t.Errorf("--instructions whole under bundle-v1: not the whole file: %s", l)
	}
	if l := first("[run]\ninstructions_head = true\n", "--instructions", "whole"); !strings.Contains(l, "Stage explicit paths.") || strings.Contains(l, "Run the canary.") {
		t.Errorf("instructions_head set in the file: not the head: %s", l)
	}
	if l := first("[run]\nno_instructions = true\n", "--instructions", "whole"); strings.Contains(l, "Stage explicit paths.") || strings.Contains(l, "## Tests") {
		t.Errorf("no_instructions: the first message carries CLAUDE.md: %s", l)
	}
	if l := first("[run]\nno_instructions = true\n"); strings.Contains(l, "Stage explicit paths.") || strings.Contains(l, "## Tests") {
		t.Errorf("no_instructions, plain run: the first message carries CLAUDE.md: %s", l)
	}
}

// TestRunSectionsUnderTheProfile: --instructions sections with instructions_head also on (bundle-v1's) reads the file by
// section, as it does with no profile: the head applies only to a whole-file load, so the first message under bundle-v1
// is byte for byte the one under profile none, and it is not the head.
func TestRunSectionsUnderTheProfile(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("# notes\n\n## Rules\n\nStage explicit paths.\n\n## Tests\n\nRun the canary.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first := func(run string) string {
		t.Helper()
		ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
		defer ts.Close()
		dir := t.TempDir()
		cfg := filepath.Join(dir, "config.toml")
		body := "state_dir = \"" + filepath.Join(dir, "state") + "\"\n[servers.local]\nkind = \"goinfer-remote\"\nurl = \"" + ts.URL + "\"\n" + run
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := dispatch([]string{"run", "--json", "--instructions", "sections", "--config", cfg, "--workspace", ws, "hi"}, &stdout, &stderr); code != exitOK {
			t.Fatalf("%q: exit %d: %s", run, code, stderr.String())
		}
		var ev struct {
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(userMessageLine(stdout.String())), &ev); err != nil {
			t.Fatal(err)
		}
		return string(ev.Payload)
	}
	bundle, none := first(""), first("[run]\nprofile = \"none\"\n")
	if bundle != none {
		t.Errorf("sections under bundle-v1 differ from none:\nbundle-v1: %s\nnone:      %s", bundle, none)
	}
	if strings.Contains(bundle, "Other sections of CLAUDE.md") {
		t.Errorf("sections under bundle-v1 gave the head: %s", bundle)
	}
}

// TestRunPipedStdinAndPromptFlag: piped stdin works alone or combined with an argument / -p prompt (separated by
// "\n\n"), and flags placed after the positional prompt are parsed rather than rejected.
func TestRunPipedStdinAndPromptFlag(t *testing.T) {
	ws := t.TempDir()
	runWith := func(stdin string, args ...string) (int, string, string) {
		t.Helper()
		ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
		defer ts.Close()
		cfg := writeConfig(t, ts.URL)
		var stdout, stderr bytes.Buffer
		fullArgs := append(append([]string{}, args...), "--json", "--config", cfg, "--workspace", ws)
		var r io.Reader
		if stdin != "" {
			r = strings.NewReader(stdin)
		}
		code := runCmdWithStdin(fullArgs, r, &stdout, &stderr)
		return code, userMessageLine(stdout.String()), stderr.String()
	}

	// Piped stdin alone.
	if code, msg, errs := runWith("from pipe\n"); code != exitOK || !strings.Contains(msg, `"text":"from pipe"`) {
		t.Errorf("piped stdin alone: code=%d msg=%s err=%s", code, msg, errs)
	}

	// Positional prompt + piped stdin (and flags AFTER positional prompt!).
	if code, msg, errs := runWith("stack trace line", "Explain this failure:"); code != exitOK || !strings.Contains(msg, `Explain this failure:\n\nstack trace line`) {
		t.Errorf("arg + piped stdin: code=%d msg=%s err=%s", code, msg, errs)
	}

	// -p prompt + piped stdin.
	if code, msg, errs := runWith("diff body", "-p", "Review diff:"); code != exitOK || !strings.Contains(msg, `Review diff:\n\ndiff body`) {
		t.Errorf("-p + piped stdin: code=%d msg=%s err=%s", code, msg, errs)
	}

	// Real OS pipe through dispatchMain (hasPipedStdin).
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pw.WriteString("via real os.Pipe\n"); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	defer pr.Close()
	ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("ok")))
	defer ts.Close()
	cfg := writeConfig(t, ts.URL)
	var pOut, pErr bytes.Buffer
	if code := dispatchMain([]string{"run", "Prefix:", "--json", "--config", cfg, "--workspace", ws}, pr, &pOut, &pErr); code != exitOK ||
		!strings.Contains(userMessageLine(pOut.String()), `Prefix:\n\nvia real os.Pipe`) {
		t.Errorf("dispatchMain with os.Pipe: code=%d out=%s err=%s", code, pOut.String(), pErr.String())
	}
}

// TestRunPrintsSessionIDOnStderr: non-JSON `tack run` prints `tack: session s_...` on stderr so the user has the
// session ID for `tack rewind` and `tack trace`, while `--json` does not.
func TestRunPrintsSessionIDOnStderr(t *testing.T) {
	ws := t.TempDir()
	ts := httptest.NewServer(goinfertest.NewScripted("m", 16384, goinfertest.Says("done"), goinfertest.Says("done")))
	defer ts.Close()
	cfg := writeConfig(t, ts.URL)

	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"run", "--config", cfg, "--workspace", ws, "hi"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("run: %d %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "tack: session s_") {
		t.Errorf("non-json stderr missing session ID:\n%s", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"run", "--json", "--config", cfg, "--workspace", ws, "hi"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("run --json: %d %s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "tack: session s_") {
		t.Errorf("--json stderr unexpectedly printed session banner:\n%s", stderr.String())
	}
}
