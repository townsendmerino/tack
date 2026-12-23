package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
)

// TestDecodeModelsContextWindowFallbacks: DecodeModels reads context_window first, then falls back to context_length
// and max_model_len so compliant OpenAI-compatible servers report their served window without vendor branching.
func TestDecodeModelsContextWindowFallbacks(t *testing.T) {
	body := `{"object":"list","data":[
		{"id":"goinfer-m","context_window":16384,"context_length":32768,"max_model_len":65536,"fast_model":"goinfer-m-fast"},
		{"id":"ollama-m","context_length":32768},
		{"id":"vllm-m","max_model_len":65536},
		{"id":"both-fallback","context_length":24576,"max_model_len":65536},
		{"id":"unknown-m"}
	]}`
	ms, err := DecodeModels(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	want := []ModelInfo{
		{ID: "goinfer-m", ContextWindow: 16384, FastModel: "goinfer-m-fast"},
		{ID: "ollama-m", ContextWindow: 32768},
		{ID: "vllm-m", ContextWindow: 65536},
		{ID: "both-fallback", ContextWindow: 24576},
		{ID: "unknown-m", ContextWindow: 0},
	}
	if len(ms) != len(want) {
		t.Fatalf("got %d models, want %d: %+v", len(ms), len(want), ms)
	}
	for i := range want {
		if ms[i] != want[i] {
			t.Errorf("model[%d] = %+v, want %+v", i, ms[i], want[i])
		}
	}
}

// TestMarkMalformedInvalidJSONNormalizesInput: truncated or syntactically invalid JSON tool arguments are recorded in
// Malformed with a bounded preview and normalized to "{}" in place so AssistantMessage and ToolCall marshal cleanly and
// Validate accepts the history on subsequent turns.
func TestMarkMalformedInvalidJSONNormalizesInput(t *testing.T) {
	tools := []Tool{{Name: "read", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	huge := `{"path":"` + strings.Repeat("x", 300)
	resp := &Response{
		StopReason: "tool_use",
		Content: []proto.ModelBlock{
			{Type: "tool_use", ID: "c1", Name: "read", Input: json.RawMessage(`{"path":"a.go`)},
			{Type: "tool_use", ID: "c2", Name: "rm", Input: json.RawMessage(`{"path":"/`)},
			{Type: "tool_use", ID: "c3", Name: "read", Input: json.RawMessage(huge)},
			{Type: "tool_use", ID: "c4", Name: "read", Input: json.RawMessage(`null`)},
			{Type: "tool_use", ID: "c5", Name: "read", Input: json.RawMessage(`{"path":"a.go"}`)},
		},
	}
	MarkMalformed(resp, tools)

	if why := resp.Malformed["c1"]; !strings.Contains(why, "not valid JSON") || !strings.Contains(why, `\"path\":\"a.go`) {
		t.Fatalf("c1 malformed = %q; want invalid JSON reason with snippet preview", why)
	}
	if why := resp.Malformed["c2"]; !strings.Contains(why, `no tool named "rm"`) {
		t.Fatalf("c2 malformed = %q; want unoffered tool reason", why)
	}
	if why := resp.Malformed["c3"]; !strings.Contains(why, "not valid JSON") || len(why) > 160 || !strings.Contains(why, "...") {
		t.Fatalf("c3 malformed = %q (len %d); want bounded preview with ellipsis", why, len(why))
	}
	if why := resp.Malformed["c4"]; !strings.Contains(why, "not a JSON object") {
		t.Fatalf("c4 malformed = %q; want non-object reason for null", why)
	}
	if why := resp.Malformed["c5"]; why != "" {
		t.Fatalf("c5 malformed = %q; want valid call untouched", why)
	}

	for i, id := range []string{"c1", "c2", "c3"} {
		if got := string(resp.Content[i].Input); got != "{}" {
			t.Errorf("%s input = %q, want normalized \"{}\"", id, got)
		}
	}
	if got := string(resp.Content[4].Input); got != `{"path":"a.go"}` {
		t.Errorf("c5 input = %q, want original valid JSON", got)
	}

	if _, err := json.Marshal(proto.AssistantMessage{Request: 1, Content: resp.Content, StopReason: resp.StopReason}); err != nil {
		t.Fatalf("marshaling AssistantMessage after MarkMalformed: %v", err)
	}

	var conv Conversation
	conv.Tools = tools
	conv.MaxTokens = 64
	if err := conv.BeginTurn("read a.go", false); err != nil {
		t.Fatal(err)
	}
	if err := conv.AddResponse(resp.Content); err != nil {
		t.Fatal(err)
	}
	var results []ToolResult
	for _, b := range resp.Content {
		if why := resp.Malformed[b.ID]; why != "" {
			results = append(results, ToolResult{ID: b.ID, Result: "error: malformed tool call: " + why, IsError: true})
		} else {
			results = append(results, ToolResult{ID: b.ID, Result: "package a", IsError: false})
		}
	}
	if err := conv.AnswerTools(results); err != nil {
		t.Fatal(err)
	}
	if err := Validate(conv.Request()); err != nil {
		t.Fatalf("Validate on follow-up turn after malformed JSON calls: %v", err)
	}
}
