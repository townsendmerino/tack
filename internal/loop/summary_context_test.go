package loop

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// big reports a prompt of tokens for a reply of blocks, so the summary is due in a window the in-context request fits.
func big(tokens int, stop string, blocks ...proto.ModelBlock) goinfertest.Reply {
	return goinfertest.Reply{Body: goinfertest.SSEWithReuse(stop, tokens, 0, 20, blocks...)}
}

func bigReadCall(id string) goinfertest.Reply {
	return big(36500, "tool_use", proto.ModelBlock{Type: "tool_use", ID: id, Name: "read", Input: json.RawMessage(bigRead)})
}

// contextHarness is summaryHarness with SummaryInContext on and a window the in-context request fits: every prompt is
// reported at 36,500 tokens of 48,000, past maskShare, with room left for the summarizer's reply. summary is the
// summarizer's replies: the in-context one, then the chunked ones when it falls back.
func contextHarness(t *testing.T, summary ...goinfertest.Reply) *harness {
	t.Helper()
	replies := append([]goinfertest.Reply{bigReadCall("t1"), bigReadCall("t2"), bigReadCall("t3"), bigReadCall("t4")}, summary...)
	h := maskHarness(t, false, 48000, append(replies, bigReadCall("t5"), goinfertest.Says("done"))...)
	h.sess.cfg.Summarize, h.sess.cfg.SummaryInContext = true, true
	h.sess = New(h.sess.cfg)
	if _, err := h.sess.Turn(context.Background(), "read big.txt five times"); err != nil {
		t.Fatal(err)
	}
	return h
}

type wireRequest struct {
	Model    string            `json:"model"`
	System   json.RawMessage   `json:"system"`
	Tools    json.RawMessage   `json:"tools"`
	Messages []json.RawMessage `json:"messages"`
}

func decodeRequest(t *testing.T, raw json.RawMessage) wireRequest {
	t.Helper()
	var r wireRequest
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestAnInContextSummaryExtendsTheConversation: with SummaryInContext, the summarizer's request is the conversation's
// next request with the ask added at its end, to the thinking-off alias: the same system prompt, tools and messages, so
// the server reuses the prefix it holds. The last request before it is a prefix of it, and no chunked call is made.
func TestAnInContextSummaryExtendsTheConversation(t *testing.T) {
	h := contextHarness(t, goinfertest.Says(body("read big.txt four times")))
	reqs := h.script.Requests
	if len(reqs) != 7 {
		t.Fatalf("%d requests, want 7: four reads, the summary, the fifth read and the answer", len(reqs))
	}
	for _, r := range reqs {
		if strings.Contains(string(r), "Previous summary:") {
			t.Fatalf("a chunked summarizer call was made")
		}
	}
	last, sum := decodeRequest(t, reqs[3]), decodeRequest(t, reqs[4])
	if sum.Model != "m-fast" || string(sum.System) != string(last.System) || string(sum.Tools) != string(last.Tools) {
		t.Errorf("summary request: model %q, same system %v, same tools %v", sum.Model,
			string(sum.System) == string(last.System), string(sum.Tools) == string(last.Tools))
	}
	if len(sum.Messages) != len(last.Messages)+2 {
		t.Fatalf("summary request has %d messages, want the last request's %d plus its reply and the results",
			len(sum.Messages), len(last.Messages))
	}
	for i := range last.Messages {
		if string(sum.Messages[i]) != string(last.Messages[i]) {
			t.Fatalf("message %d differs from the last request's", i)
		}
	}
	tail := string(sum.Messages[len(sum.Messages)-1])
	if !strings.Contains(tail, `"tool_result"`) || !strings.Contains(tail, "Write the running summary") {
		t.Errorf("the last message should carry the results and then the ask: %.300s", tail)
	}
	var comps []proto.Compaction
	for _, p := range h.payloads(proto.EvCompaction) {
		comps = append(comps, p.(proto.Compaction))
	}
	if len(comps) != 1 || comps[0].Trigger != "summary" || !strings.Contains(comps[0].Summary, body("read big.txt four times")) {
		t.Fatalf("compactions %+v", comps)
	}
	if next := string(reqs[5]); strings.Contains(next, "Write the running summary") {
		t.Errorf("the ask stayed in the conversation")
	}
	h.checkRebuild(t)
}

// TestAnInContextSummaryThatCallsAToolFallsBack: a summarizer reply that calls a tool is not a summary, though it has one; the chunked
// summarizer writes it instead.
func TestAnInContextSummaryThatCallsAToolFallsBack(t *testing.T) {
	h := contextHarness(t, goinfertest.Calls(body("read big.txt four times"), "x1", "read", bigRead), goinfertest.Says(body("read big.txt once")))
	var chunked int
	for _, r := range h.script.Requests {
		if strings.Contains(string(r), "Previous summary:") {
			chunked++
		}
	}
	if chunked == 0 {
		t.Fatalf("no chunked summarizer call after the in-context one called a tool")
	}
	var comps []proto.Compaction
	for _, p := range h.payloads(proto.EvCompaction) {
		comps = append(comps, p.(proto.Compaction))
	}
	if len(comps) != 1 || !strings.Contains(comps[0].Summary, body("read big.txt once")) {
		t.Fatalf("compactions %+v", comps)
	}
	h.checkRebuild(t)
}
