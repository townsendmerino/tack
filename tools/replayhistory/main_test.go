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

// TestReplayFailsOnAMiss: a stub naming the wrong request, and an item whose words history cannot find, each fail the
// cell, so the replay checks history against the log and not against itself.
func TestReplayFailsOnAMiss(t *testing.T) {
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(string) string{
		// Request 4 read only lines 101-200, so it does not hold the masked read's first line.
		"a stub naming the wrong request": func(s string) string { return strings.Replace(s, "(request 1, ", "(request 4, ", 1) },
		// A result of a call named history, with text nothing else holds: the tool skips its own calls' results, while the
		// replay counts it as an item.
		"an item history cannot find by its words": func(s string) string {
			return s + `{"seq":900,"time":"2026-12-01T00:00:00Z","type":"assistant.message","payload":{"request":9,"content":[{"type":"tool_use","id":"x1","name":"history","input":{}}],"stop_reason":"tool_use"}}` + "\n" +
				`{"seq":901,"time":"2026-12-01T00:00:00Z","type":"tool.finished","payload":{"id":"x1","outcome":"ok","result":"a sentence no other item holds","truncated":false}}` + "\n"
		},
		"a masked result history cannot find": func(s string) string {
			// The masked read's result is recorded once in its tool.finished; giving that event an unknown type hides it
			// from history while the compaction still names it.
			i := strings.Index(s, `"type":"tool.finished"`)
			return s[:i] + `"type":"tool.hidden"` + s[i+len(`"type":"tool.finished"`):]
		},
	} {
		p := filepath.Join(t.TempDir(), "events.jsonl")
		if err := os.WriteFile(p, []byte(edit(string(b))), 0o644); err != nil {
			t.Fatal(err)
		}
		if c := replay(p); c.Outcome != gate.Fail {
			t.Errorf("%s: %s %+v", name, c.Outcome, c.Fields)
		}
	}
}
