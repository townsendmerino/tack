package loop

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

func sseCallWithPromptAndInterp(id, name, inputJSON string, promptTokens int, interpJSON string) goinfertest.Reply {
	body := goinfertest.SSEWithReuse("tool_use", promptTokens, 0, 20, proto.ModelBlock{
		Type:  "tool_use",
		ID:    id,
		Name:  name,
		Input: json.RawMessage(inputJSON),
	})
	if interpJSON != "" {
		body = strings.Replace(body, `"type":"message_delta"`, `"type":"message_delta","interp":`+interpJSON, 1)
	}
	return goinfertest.Reply{Body: body}
}

func TestSalienceMask_protectsHighDensityOlderObservationThroughTurn(t *testing.T) {
	// Build two older bash outputs (> maskMinBytes=300):
	// - c1 (request 1): compact ~460-byte focused failure with HIGH per-token salience density (0.20 / 40 = 0.0050).
	// - c2 (request 2): verbose ~550-byte dump with higher raw salience sum (0.25) but LOW per-token density (0.25 / 250 = 0.0010).
	// Requests 3, 4, 5 run short recent commands so by request 6 both c1 and c2 are older than maskKeepRequests (3)
	// and prompt tokens cross maskShare (75% of 4000 = 3000), triggering compaction before request 6.
	focusedOut := "FAIL: TestCriticalInvariant expected 42 got 41\n" + strings.Repeat("stackframe critical.go:17\n", 16)
	verboseOut := "PASS: verbose log header\n" + strings.Repeat("noisy unrelated log line 0123456789\n", 15)

	makeReplies := func(withSalience bool) []goinfertest.Reply {
		interp := ""
		if withSalience {
			interp = `{"attn_layers_covered":10,"total_layers":40,"block_salience":[` +
				`{"msg_idx":2,"block_idx":0,"type":"tool_result","tool_use_id":"c1","utf16_lo":0,"utf16_hi":100,"tokens":40,"salience":0.20},` +
				`{"msg_idx":4,"block_idx":0,"type":"tool_result","tool_use_id":"c2","utf16_lo":0,"utf16_hi":100,"tokens":250,"salience":0.25}` +
				`]}`
		}
		return []goinfertest.Reply{
			sseCallWithPromptAndInterp("c1", "bash", `{"command":"printf %s `+focusedOut+`"}`, 800, ""),
			sseCallWithPromptAndInterp("c2", "bash", `{"command":"printf %s `+verboseOut+`"}`, 1400, ""),
			sseCallWithPromptAndInterp("c3", "bash", `{"command":"echo step3"}`, 1800, ""),
			sseCallWithPromptAndInterp("c4", "bash", `{"command":"echo step4"}`, 2200, ""),
			sseCallWithPromptAndInterp("c5", "bash", `{"command":"echo step5"}`, 3200, interp),
			goinfertest.Says("all done"),
		}
	}

	// Note: bash printf args cannot contain raw newlines inside JSON string without escaping, so write two files in ws and cat them!
	setupFiles := func(h *harness) {
		writeFile(t, filepath.Join(h.ws.Root(), "focused.log"), focusedOut)
		writeFile(t, filepath.Join(h.ws.Root(), "verbose.log"), verboseOut)
	}
	makeCatReplies := func(withSalience bool) []goinfertest.Reply {
		interp := ""
		if withSalience {
			interp = `{"attn_layers_covered":10,"total_layers":40,"block_salience":[` +
				`{"msg_idx":2,"block_idx":0,"type":"tool_result","tool_use_id":"c1","utf16_lo":0,"utf16_hi":100,"tokens":40,"salience":0.20},` +
				`{"msg_idx":4,"block_idx":0,"type":"tool_result","tool_use_id":"c2","utf16_lo":0,"utf16_hi":100,"tokens":250,"salience":0.25}` +
				`]}`
		}
		return []goinfertest.Reply{
			sseCallWithPromptAndInterp("c1", "bash", `{"command":"cat focused.log"}`, 800, ""),
			sseCallWithPromptAndInterp("c2", "bash", `{"command":"cat verbose.log"}`, 1400, ""),
			sseCallWithPromptAndInterp("c3", "bash", `{"command":"echo step3"}`, 1800, ""),
			sseCallWithPromptAndInterp("c4", "bash", `{"command":"echo step4"}`, 2200, ""),
			sseCallWithPromptAndInterp("c5", "bash", `{"command":"echo step5"}`, 3200, interp),
			goinfertest.Says("all done"),
		}
	}
	_ = makeReplies

	// Control: MaskObservations without SalienceMask stubs BOTH old outputs c1 and c2.
	ctrl := bashHarness(t, proto.ModeAsk, &approver{answer: Approval{Allow: true}}, makeCatReplies(false)...)
	ctrl.script.Window = 4000
	ctrl.sess.cfg.MaskObservations = true
	setupFiles(ctrl)
	if stop, err := ctrl.sess.Turn(context.Background(), "investigate"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("ctrl stop=%q err=%v", stop, err)
	}
	ctrlFinal := string(ctrl.script.Requests[len(ctrl.script.Requests)-1])
	if strings.Contains(ctrlFinal, "stackframe critical.go:17") || strings.Contains(ctrlFinal, "noisy unrelated log line") {
		t.Fatalf("ctrl expected both c1 and c2 stubbed in request 6: %s", ctrlFinal)
	}

	// Treatment: SalienceMask stubs low-density c2 (even though its raw salience sum 0.25 > 0.20!) and keeps high-density c1 whole.
	trt := bashHarness(t, proto.ModeAsk, &approver{answer: Approval{Allow: true}}, makeCatReplies(true)...)
	trt.script.Window = 4000
	trt.sess.cfg.MaskObservations = true
	setupFiles(trt)
	trt.sess.cfg.SalienceMask = true
	if stop, err := trt.sess.Turn(context.Background(), "investigate"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("trt stop=%q err=%v", stop, err)
	}
	if len(trt.script.Requests) != 6 {
		t.Fatalf("trt requests=%d, want 6", len(trt.script.Requests))
	}
	// Requests 1..3 have no observation aged <= req-3 yet, so block_salience must stay off there and turn on by request 4/5.
	for i := range 3 {
		if strings.Contains(string(trt.script.Requests[i]), `"block_salience":true`) {
			t.Fatalf("request %d unexpectedly requested block_salience before any observation aged", i+1)
		}
	}
	if !strings.Contains(string(trt.script.Requests[4]), `"block_salience":true`) {
		t.Fatalf("request 5 did not request block_salience: %s", trt.script.Requests[4])
	}
	// Request 6 already measured salience for c1 and c2 on request 5, so it must not re-request block_salience redundantly.
	if strings.Contains(string(trt.script.Requests[5]), `"block_salience":true`) {
		t.Fatalf("request 6 redundantly re-requested block_salience: %s", trt.script.Requests[5])
	}
	trtFinal := string(trt.script.Requests[5])
	if !strings.Contains(trtFinal, "stackframe critical.go:17") {
		t.Fatalf("SalienceMask evicted high-density c1 from request 6: %s", trtFinal)
	}
	if strings.Contains(trtFinal, "noisy unrelated log line") {
		t.Fatalf("SalienceMask failed to stub low-density c2 in request 6: %s", trtFinal)
	}
}
