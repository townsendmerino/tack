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
