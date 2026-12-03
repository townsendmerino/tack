package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

func summaryWith(decisions string) string {
	return "## Task\n\nThe user's own text.\n\n## Goal\nfix the parser\n\n## Constraints\n- none\n\n## Done\n- read a.go\n\n## In progress\n- b.go\n\n" +
		"## Decisions\n" + decisions + "\n\n## Files\n- a.go\n\n## Next steps\n- test\n\n## Anchors (exact)\n\nPaths: a.go"
}

// TestLinesCountsWhatTheNextSummaryLacks: a line dropped is counted under its heading and sampled, one that only changed
// case and spacing counts as written but not folded, and one that moved to another heading is not absent. A log with no
// body field has its body read from the summary, without the anchors or the user's text; a fallback breaks the pair, and a
// session logged twice counts once.
func TestLinesCountsWhatTheNextSummaryLacks(t *testing.T) {
	dir := t.TempDir()
	began := map[string]time.Time{"one": time.Unix(1, 0), "two": time.Unix(2, 0)}
	log := func(name string, cs ...proto.Compaction) {
		var b strings.Builder
		for i, c := range cs {
			p, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			ev, err := json.Marshal(proto.Event{Seq: int64(i + 1), Time: began[strings.Split(name, "-")[0]], Type: proto.EvCompaction, Payload: p})
			if err != nil {
				t.Fatal(err)
			}
			b.Write(append(ev, '\n'))
		}
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "events.jsonl"), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first := proto.Compaction{Summary: summaryWith("- keep the old API\n- Use  ken\n- read b.go")}
	second := proto.Compaction{Summary: strings.Replace(summaryWith("- use ken"), "- read a.go", "- read a.go\n- read b.go", 1)}
	log("one", first, proto.Compaction{}, second) // a compaction that only masked is no summary
	log("two", first, proto.Compaction{Summary: "## Task\n\nx\n\n## Anchors (exact)\n\nPaths: a.go"}, second)
	log("two-tack/state/sessions/s_1", first, proto.Compaction{Summary: "## Task\n\nx\n\n## Anchors (exact)\n\nPaths: a.go"}, second) // the same session, as tack's state keeps it
	l, err := countLines(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l.sessions != 2 || l.summaries != 5 || l.noBody != 1 || l.pairs != 1 {
		t.Fatalf("sessions %d, summaries %d, no body %d, pairs %d; want 2, 5, 1, 1", l.sessions, l.summaries, l.noBody, l.pairs)
	}
	if got := *l.by["Decisions"]; got != (tally{3, 2, 1}) {
		t.Errorf("Decisions %+v; want 3 lines, 2 absent as written, 1 folded", got)
	}
	if got := *l.by["Goal"]; got != (tally{1, 0, 0}) {
		t.Errorf("Goal %+v; want its one line kept", got)
	}
	if len(l.gone) != 1 || l.gone[0].line != "- keep the old API" || l.gone[0].heading != "Decisions" || strings.Contains(l.gone[0].later, "Anchors") {
		t.Fatalf("absent lines %+v; want the one dropped decision", l.gone)
	}
}

// TestLinesSampleIsTheSeeds: the sample is the same for a seed and differs for another, and the mode gives no PASS: a
// person reads the lines.
func TestLinesSampleIsTheSeeds(t *testing.T) {
	var all []gone
	for _, c := range "abcdefghijklmnopqrstuvwxyz" {
		all = append(all, gone{line: "- " + string(c)})
	}
	one := sampleText(all, 10, 1)
	if one != sampleText(all, 10, 1) || one == sampleText(all, 10, 2) || strings.Count(one, "LINE: ") != 10 {
		t.Fatalf("the sample does not follow its seed:\n%s", one)
	}
	var w strings.Builder
	if code := run([]string{"-lines", "-logs", t.TempDir(), "-out", filepath.Join(t.TempDir(), "s")}, &w); code != 2 || !strings.Contains(w.String(), "0 absent lines") {
		t.Fatalf("no logs: exit %d, %s", code, w.String())
	}
}
