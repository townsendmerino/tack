package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fixtureRepo is a git repository with one commit holding a search package, and its revision.
func fixtureRepo(t *testing.T) (dir, rev string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "internal", "search"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := "package search\n\nimport \"github.com/townsendmerino/aikit/v2/bm25\"\n\n" +
		"func (ix *Index) searchCore() { _ = fuse.RRFWeighted; _ = bm25.Tokenize; _ = fit_reply_tokens }\n"
	if err := os.WriteFile(filepath.Join(dir, "internal", "search", "index.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "fixture")
	return dir, git("rev-parse", "HEAD")
}

// writeEvents writes a session log of the given events, each a type and a payload.
func writeEvents(t *testing.T, evs ...any) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "events.jsonl")
	var b strings.Builder
	for i := 0; i+1 < len(evs); i += 2 {
		j, _ := json.Marshal(map[string]any{"type": evs[i], "payload": evs[i+1]})
		b.Write(append(j, '\n'))
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func user(s string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}}
}

func reply(stop, text string) map[string]any {
	return map[string]any{"stop_reason": stop, "content": []any{map[string]any{"type": "text", "text": text}}}
}

// TestGradeCountsGroundedNames: of an answered prompt's inline-code spans, paths (with a line suffix, or by their file
// name alone) and identifiers (dotted ones by their parts, import paths by their text) that occur at the revision are
// grounded; invented ones are not; plain words, commands and fenced code are not counted. A cancelled turn and a cut
// reply under minCutAnswer are not answered, and their spans are not counted.
func TestGradeCountsGroundedNames(t *testing.T) {
	dir, rev := fixtureRepo(t)
	r, err := openRepo(dir, rev)
	if err != nil {
		t.Fatal(err)
	}
	text := "Start at `internal/search/index.go:12-40`, in `index.go`. `Index.searchCore` calls `fuse.RRFWeighted`, " +
		"and the package is `github.com/townsendmerino/aikit/v2/bm25`. Invented: `rrfFused`, `TestHybridRRF`, " +
		"`github.com/axa-group/nlp.go/pkg/bm25`, `internal/search/rerank.go`. Skipped: `search`, `go test ./...`, `--json`.\n" +
		"```go\nvar s = `notReal9`\n```\n"
	ev := writeEvents(t,
		"user.message", user("first"), "assistant.message", reply("tool_use", "`ShouldNotCount1`"),
		"assistant.message", reply("end_turn", text),
		"user.message", user("second, cancelled"),
		"user.message", user("third, cut short"), "assistant.message", reply("max_tokens", "`CutShort1`"))
	g, err := gradeConversation("c", ev, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g.Prompts != 3 || g.Answered != 1 {
		t.Fatalf("prompts %d, answered %d; want 3, 1", g.Prompts, g.Answered)
	}
	wantBad := []string{"rrfFused", "TestHybridRRF", "github.com/axa-group/nlp.go/pkg/bm25", "internal/search/rerank.go"}
	if g.Spans != 9 || g.Grounded != 5 || !slices.Equal(g.Ungrounded, wantBad) {
		t.Errorf("spans %d, grounded %d, not found %q; want 9, 5, %q", g.Spans, g.Grounded, g.Ungrounded, wantBad)
	}
}

// TestALongCutReplyIsAnAnswer: a reply cut at max_tokens with at least minCutAnswer characters counts as answered.
func TestALongCutReplyIsAnAnswer(t *testing.T) {
	ev := writeEvents(t, "user.message", user("q"), "assistant.message", reply("max_tokens", strings.Repeat("x", minCutAnswer)))
	as, err := answers(ev)
	if err != nil || len(as) != 1 || !as[0].Answered {
		t.Fatalf("%+v, %v", as, err)
	}
}

// TestRunGradesAManifest: the command's run reads a drivesessions manifest and returns a cell per conversation and a
// total, and an empty manifest is an error.
func TestRunGradesAManifest(t *testing.T) {
	dir, rev := fixtureRepo(t)
	ev := writeEvents(t, "user.message", user("q"), "assistant.message", reply("end_turn", "`Index.searchCore` and `madeUp9`"))
	m := filepath.Join(t.TempDir(), "manifest.json")
	b, _ := json.Marshal(map[string]any{"conversations": []any{map[string]any{"name": "c", "repo": dir, "rev": rev, "events": ev}}})
	os.WriteFile(m, b, 0o644)
	cells, grades, err := run(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cells) != 2 || cells[1].Name != "total" || len(grades) != 1 || grades[0].Grounded != 1 || grades[0].Spans != 2 {
		t.Fatalf("cells %+v, grades %+v", cells, grades)
	}
	os.WriteFile(m, []byte(`{"conversations":[]}`), 0o644)
	if _, _, err := run(m, nil); err == nil {
		t.Errorf("an empty manifest graded without error")
	}
}

// TestAnUnscoredPromptIsAnsweredNotGraded: a prompt named in -unscored counts toward answered and its names are not
// graded; a scripted prompt never sent counts as not answered. A word with "_" is found whole, never by a part of it.
// An -unscored name the manifest lacks is an error.
func TestAnUnscoredPromptIsAnsweredNotGraded(t *testing.T) {
	dir, rev := fixtureRepo(t)
	ev := writeEvents(t, "user.message", user("explain"), "assistant.message", reply("end_turn", "`Index.searchCore` reads `fit_reply_tokens`, not `reply_tok`"),
		"user.message", user("plan"), "assistant.message", reply("end_turn", "add `TestRecencyBoost9`"))
	m := filepath.Join(t.TempDir(), "manifest.json")
	b, _ := json.Marshal(map[string]any{"conversations": []any{map[string]any{"name": "c", "repo": dir, "rev": rev, "events": ev, "scripted": 3}}})
	os.WriteFile(m, b, 0o644)
	skip, err := parseUnscored("c:2")
	if err != nil {
		t.Fatal(err)
	}
	_, grades, err := run(m, skip)
	if err != nil || grades[0].Prompts != 3 || grades[0].Answered != 2 || grades[0].Spans != 3 || grades[0].Grounded != 2 {
		t.Fatalf("grades %+v, %v; want 2 of 3 answered, 2 of 3 grounded", grades, err)
	}
	bad, _ := parseUnscored("typo:2")
	if _, _, err := run(m, bad); err == nil {
		t.Errorf("an -unscored name the manifest lacks graded without error")
	}
	if _, err := parseUnscored("c:0"); err == nil {
		t.Errorf("prompt 0 parsed")
	}
}
