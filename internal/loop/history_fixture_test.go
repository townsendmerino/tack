package loop

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

var historyFixture = flag.String("history-fixture", "", "write the masked-and-summarized session's log here, for tools/replayhistory's test")

// TestASessionThatMasksAndSummarizes: a session with masking, summarizing and history on, over the real loop, masks a
// superseded read and then summarizes the turns before it. The test checks both happened; with -history-fixture it
// writes the log, which tools/replayhistory's test replays against the stubs' request numbers and the summary's
// covered events.
func TestASessionThatMasksAndSummarizes(t *testing.T) {
	// Each response reports a larger prompt, as a growing session does, so masking's regrowth lets a summary come due.
	read := func(id, in string, prompt int) goinfertest.Reply {
		return goinfertest.Reply{Body: goinfertest.SSEWithReuse("tool_use", prompt, 0, 5,
			proto.ModelBlock{Type: "tool_use", ID: id, Name: "read", Input: json.RawMessage(in)})}
	}
	h := maskHarness(t, true, 120,
		read("t1", bigRead, 100), read("t2", bigRead, 100), // t1 is masked before request 3
		// Ranges no later read covers: nothing more to mask. The prompt holds until six responses are open, then regrows,
		// so the summary before request 7 folds the first three, the masked read among them.
		read("t3", `{"path":"big.txt","offset":1,"limit":100}`, 100), read("t4", `{"path":"big.txt","offset":101,"limit":100}`, 100),
		read("t5", `{"path":"big.txt","offset":201,"limit":100}`, 100), read("t6", `{"path":"big.txt","offset":1,"limit":50}`, 120),
		goinfertest.Says(body("read big.txt; the port in the task is 8091")), // the summary before request 7
		read("t7", `{"path":"big.txt","offset":51,"limit":50}`, 60),
		goinfertest.Says("done"))
	cfg := h.sess.cfg
	cfg.Summarize, cfg.History, cfg.Tools = true, true, tools.New(tools.Options{History: h.log.Events})
	h.sess = New(cfg)
	if _, err := h.sess.Turn(context.Background(), "The server listens on port 8091; read big.txt five times."); err != nil {
		t.Fatal(err)
	}
	masked, summarized := 0, 0
	for _, p := range h.payloads(proto.EvCompaction) {
		c := p.(proto.Compaction)
		masked += len(c.Masked)
		summarized += len(c.Summarized)
	}
	if masked == 0 || summarized == 0 {
		t.Fatalf("masked %d results, summarized %d events; the fixture needs both", masked, summarized)
	}
	if *historyFixture == "" {
		return
	}
	evs, err := h.log.Events()
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for _, ev := range evs {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, b...), '\n')
	}
	if err := os.WriteFile(*historyFixture, out, 0o644); err != nil {
		t.Fatal(err)
	}
}
