package goinfer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/server"
)

func TestClient_interpAndExcludeCallsWireRoundTrip(t *testing.T) {
	var bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\n")
		fmt.Fprint(w, `data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":100}}}`+"\n\n")
		fmt.Fprint(w, "event: content_block_start\n")
		fmt.Fprint(w, `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"read","input":{}}}`+"\n\n")
		fmt.Fprint(w, "event: content_block_delta\n")
		fmt.Fprint(w, `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"b.go\"}"}}`+"\n\n")
		fmt.Fprint(w, "event: content_block_stop\n")
		fmt.Fprint(w, `data: {"type":"content_block_stop","index":0}`+"\n\n")
		fmt.Fprint(w, "event: message_delta\n")
		fmt.Fprint(w, `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":20,"cache_read_input_tokens":80,"output_tokens":12},"interp":{"tool_vote":[{"tool":"read","confidence":0.56,"distribution":{"grep":0.06,"edit":0.38,"read":0.56}}],"attn_layers_covered":10,"total_layers":40,"block_salience":[{"msg_idx":0,"block_idx":0,"type":"text","utf16_lo":0,"utf16_hi":12,"tokens":4,"salience":0.25}]}}`+"\n\n")
		fmt.Fprint(w, "event: message_stop\n")
		fmt.Fprint(w, `data: {"type":"message_stop"}`+"\n\n")
	}))
	defer ts.Close()

	cl := New("goinfer@test", ts.URL, "", nil)
	baseReq := server.Request{
		Model:     "qwen",
		MaxTokens: 64,
		Tools:     []server.Tool{{Name: "read", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		Messages:  []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("hi")}}},
	}

	// 1. Default off omits goinfer_interp completely.
	if _, err := cl.Stream(context.Background(), baseReq, nil); err != nil {
		t.Fatalf("Stream unarmed: %v", err)
	}
	if strings.Contains(bodies[0], "goinfer_interp") {
		t.Fatalf("unarmed wire request included goinfer_interp: %s", bodies[0])
	}

	// 2. Armed request sends goinfer_interp and parses sorted tool votes + salience.
	armed := baseReq
	armed.Interp = true
	armed.ExcludeCalls = []server.ExcludedCall{{Name: "read", Input: json.RawMessage(`{"path":"a.go"}`)}}
	wb, err := cl.WireBytes(armed)
	if err != nil {
		t.Fatalf("WireBytes: %v", err)
	}
	resp, err := cl.Stream(context.Background(), armed, nil)
	if err != nil {
		t.Fatalf("Stream armed: %v", err)
	}
	if wb != len(bodies[1]) {
		t.Fatalf("WireBytes = %d, sent %d", wb, len(bodies[1]))
	}
	if !strings.Contains(bodies[1], `"tool_vote":true`) || !strings.Contains(bodies[1], `"exclude_tool_calls"`) {
		t.Fatalf("armed wire request missing goinfer_interp fields: %s", bodies[1])
	}
	in := resp.Usage.Interp
	if in == nil || in.ChosenTool != "read" || in.AttnLayersCovered != 10 || in.TotalLayers != 40 {
		t.Fatalf("parsed Interp = %+v", in)
	}
	if len(in.Votes) != 3 || in.Votes[0].Tool != "read" || in.Votes[1].Tool != "edit" || in.Votes[2].Tool != "grep" {
		t.Fatalf("Votes not sorted descending: %+v", in.Votes)
	}
	if len(in.Blocks) != 1 || in.Blocks[0].UTF16Hi != 12 {
		t.Fatalf("Blocks = %+v", in.Blocks)
	}
}
