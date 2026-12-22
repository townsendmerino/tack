package server

import (
	"strings"
	"testing"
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
