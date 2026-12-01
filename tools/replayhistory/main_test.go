package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/tools/gate"
)

const fixture = "testdata/masked-summarized.jsonl"

func field(c gate.Cell, key string) string {
	for _, f := range c.Fields {
		if f.Key == key {
			return f.Value
		}
	}
	return ""
}

// TestReplayTheFixture: the fixture session, written by internal/loop's TestASessionThatMasksAndSummarizes over the real
// loop, masked a read and summarized three items; history returns the masked one by the request its stub names and
// every item by its words.
func TestReplayTheFixture(t *testing.T) {
	c := replay(fixture)
	if c.Outcome != gate.OK || field(c, "masked") != "1" || field(c, "masked_by_stub_request") != "1" ||
		field(c, "summarized") != "3" || field(c, "summarized_by_words") != "3" {
		t.Errorf("%s %+v %s", c.Outcome, c.Fields, c.Detail)
	}
}

// TestReplayFailsOnAMiss: each kind of miss fails the cell, and for the reason it names, so the replay checks history
// against the log and not against itself.
func TestReplayFailsOnAMiss(t *testing.T) {
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	orig := string(b)
	long := strings.Repeat("unrepeated words ", 400) // a first line longer than history's cap: never shown whole
	for _, c := range []struct {
		name, reason string
		edit         func(string) string
	}{
		// Request 4 read only lines 101-200, so it does not hold the masked read's first line.
		{"a stub naming the wrong request", "by its stub's request 4",
			func(s string) string { return strings.Replace(s, "(request 1, ", "(request 4, ", 1) }},
		// The masked call renamed history: the replay still has its result from the log, but history skips its own
		// calls' results, so asking request 1 reaches history and comes back without it.
		{"a masked result history does not return", "masked t1 by its stub's request 1",
			func(s string) string {
				return strings.Replace(s, `"id":"t1","name":"read"`, `"id":"t1","name":"history"`, 1)
			}},
		// A result whose first line is longer than the cap: history finds it, but cut, so its first line never shows.
		{"an item history cannot show by its words", "by words",
			func(s string) string {
				return s + `{"seq":900,"time":"2026-12-01T00:00:00Z","type":"assistant.message","payload":{"request":9,"content":[{"type":"tool_use","id":"x1","name":"read","input":{}}],"stop_reason":"tool_use"}}` + "\n" +
					`{"seq":901,"time":"2026-12-01T00:00:00Z","type":"tool.finished","payload":{"id":"x1","outcome":"ok","result":"` + long + `","truncated":false}}` + "\n"
			}},
	} {
		edited := c.edit(orig)
		if edited == orig {
			t.Fatalf("%s: the edit changed nothing", c.name)
		}
		p := filepath.Join(t.TempDir(), "events.jsonl")
		if err := os.WriteFile(p, []byte(edited), 0o644); err != nil {
			t.Fatal(err)
		}
		if cell := replay(p); cell.Outcome != gate.Fail || !strings.Contains(cell.Detail, c.reason) {
			t.Errorf("%s: %s, detail %q; want a failure naming %q", c.name, cell.Outcome, cell.Detail, c.reason)
		}
	}
}

// TestReplaySkipsHistorysOwnResults: a history call's result is not an item, as the history tool itself skips it, so a
// log in which the model called history replays clean.
func TestReplaySkipsHistorysOwnResults(t *testing.T) {
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b) + `{"seq":900,"time":"2026-12-01T00:00:00Z","type":"assistant.message","payload":{"request":9,"content":[{"type":"tool_use","id":"h1","name":"history","input":{"words":"port"}}],"stop_reason":"tool_use"}}` + "\n" +
		`{"seq":901,"time":"2026-12-01T00:00:00Z","type":"tool.finished","payload":{"id":"h1","outcome":"ok","result":"[request 1, user message]\nThe server listens on port 8091","truncated":false}}` + "\n"
	p := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := replay(p); c.Outcome != gate.OK || field(c, "items") != "8" {
		t.Errorf("%s items %s: %s", c.Outcome, field(c, "items"), c.Detail)
	}
}
