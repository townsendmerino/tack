package loop

import (
	"context"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestUsageOfCarriesTimingsAndDecodeTPS: T0 populates server_id, queue_wait_ms, ttft_ms, prefill_ms, decode_ms and
// computes decode_tps from output tokens and decode_ms, leaving absent fields nil.
func TestUsageOfCarriesTimingsAndDecodeTPS(t *testing.T) {
	q, ttft, pre, dec := 12, 80, 68, 250
	resp := &server.Response{
		ServerID: "msg_abc123",
		Usage: server.Usage{
			InputTokens:  400,
			OutputTokens: 50,
			QueueWaitMS:  &q,
			TTFTMS:       &ttft,
			PrefillMS:    &pre,
			DecodeMS:     &dec,
			Wall:         340 * time.Millisecond,
		},
	}
	u := usageOf(1, "goinfer@nobara", resp)
	if u.ServerID != "msg_abc123" || u.QueueWaitMS == nil || *u.QueueWaitMS != 12 || u.TTFTMS == nil || *u.TTFTMS != 80 ||
		u.PrefillMS == nil || *u.PrefillMS != 68 || u.DecodeMS == nil || *u.DecodeMS != 250 {
		t.Fatalf("unexpected timings: %+v", u)
	}
	if u.DecodeTPS == nil || *u.DecodeTPS != 200.0 {
		t.Fatalf("DecodeTPS = %v, want 200.0", u.DecodeTPS)
	}

	// Zero output tokens or nil decode_ms leaves DecodeTPS nil (absent is not zero).
	noOut := usageOf(2, "local", &server.Response{Usage: server.Usage{InputTokens: 100, OutputTokens: 0, DecodeMS: &dec}})
	if noOut.DecodeTPS != nil {
		t.Fatalf("zero output must leave DecodeTPS nil, got %v", *noOut.DecodeTPS)
	}
	noTimings := usageOf(3, "local", &server.Response{Usage: server.Usage{InputTokens: 100, OutputTokens: 10}})
	if noTimings.QueueWaitMS != nil || noTimings.TTFTMS != nil || noTimings.PrefillMS != nil || noTimings.DecodeMS != nil || noTimings.DecodeTPS != nil {
		t.Fatalf("absent timings must stay nil: %+v", noTimings)
	}
}

// TestToolFinishedRecordsRunMS: a tool call that executes sets RunMS on tool.finished.
func TestToolFinishedRecordsRunMS(t *testing.T) {
	h := newHarness(t, testBudget,
		goinfertest.Calls("", "c1", "read", `{"path":"mcp/token_budget.go"}`),
		goinfertest.Says("done"),
	)
	if _, err := h.sess.Turn(context.Background(), "read file"); err != nil {
		t.Fatal(err)
	}
	fins := h.payloads(proto.EvToolFinished)
	if len(fins) != 1 {
		t.Fatalf("tool.finished count = %d, want 1", len(fins))
	}
	fin := fins[0].(proto.ToolFinished)
	if fin.RunMS == nil || *fin.RunMS < 0 {
		t.Fatalf("expected non-nil RunMS >= 0, got %v", fin.RunMS)
	}
}
