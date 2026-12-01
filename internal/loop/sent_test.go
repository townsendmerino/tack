package loop

import (
	"context"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestRequestSentCarriesThePromptEstimate: each request.sent says how large its prompt is, in tokens as tack estimates
// it before sending, so a client can show it while the server reads. The first, with nothing reported yet, is from the
// request's bytes; the second builds on the first response's reported prompt, adding what came since.
func TestRequestSentCarriesThePromptEstimate(t *testing.T) {
	h := newHarness(t, Budget{},
		goinfertest.Calls("Reading it.", "r1", "read", `{"path":"mcp/token_budget.go"}`),
		goinfertest.Says("It is a stub."))
	if _, err := h.sess.Turn(context.Background(), "What does applyTokenBudget do?"); err != nil {
		t.Fatal(err)
	}
	ps := h.payloads(proto.EvRequestSent)
	if len(ps) != 2 {
		t.Fatalf("%d request.sent", len(ps))
	}
	first, second := ps[0].(proto.RequestSent), ps[1].(proto.RequestSent)
	us := h.payloads(proto.EvUsage)
	if len(us) == 0 {
		t.Fatal("no usage")
	}
	reported := us[0].(proto.Usage).Prompt
	if first.Prompt <= 0 || reported <= 0 || second.Prompt <= reported {
		t.Errorf("prompt estimates %d then %d, the first response reporting %d", first.Prompt, second.Prompt, reported)
	}
	if lo, hi := len(h.script.Requests[0])/5, len(h.script.Requests[0]); first.Prompt < lo || first.Prompt > hi {
		t.Errorf("first estimate %d for a %d-byte request", first.Prompt, len(h.script.Requests[0]))
	}
}

// TestThePromptEstimateComesDownAfterACompaction: a request that a compaction made smaller than the last measured one
// is estimated at the last reported prompt scaled to its bytes, not at the larger prompt before it, so a 30k prompt
// compacted to 5k does not still show ~30k; one that grew adds its new bytes at fitDefaultRate.
func TestThePromptEstimateComesDownAfterACompaction(t *testing.T) {
	var s Session
	s.estPrompt, s.estBytes = 30000, 60000 // 2 bytes a token, as dense code runs
	if got := s.promptEstimate(12000); got != 6000 {
		t.Errorf("a request compacted to a fifth: %d, want 6000", got)
	}
	if got := s.promptEstimate(63000); got != 31000 {
		t.Errorf("a request grown by 3,000 bytes: %d, want 31000", got)
	}
}

// TestNoWindowLeavesTheWindowStateAlone: with no window known, the window's own mark (winPrompt, winBytes, which
// overWindow reads) stays unset, as before the estimate existed, so a window learned later starts checking from
// scratch; only the display estimate's mark is kept.
func TestNoWindowLeavesTheWindowStateAlone(t *testing.T) {
	h := newHarness(t, Budget{}, goinfertest.Calls("", "r1", "read", `{"path":"mcp/token_budget.go"}`), goinfertest.Says("ok"))
	h.script.Window = 0
	if _, err := h.sess.Turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if h.sess.winPrompt != 0 || h.sess.winBytes != 0 || h.sess.estPrompt <= 0 || h.sess.estBytes <= 0 {
		t.Errorf("window mark %d/%d, estimate mark %d/%d", h.sess.winPrompt, h.sess.winBytes, h.sess.estPrompt, h.sess.estBytes)
	}
}
