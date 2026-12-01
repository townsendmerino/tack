package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadSentKeepsTheConversationsRequests: count_tokens, GETs, a forced named tool (the handoff's findings) and a -fast
// model (a summarizer) are not conversation requests; the rest are kept in order with their bytes and max_tokens.
func TestReadSentKeepsTheConversationsRequests(t *testing.T) {
	dir := t.TempDir()
	put := func(n, meta, body string) {
		os.WriteFile(filepath.Join(dir, n+".meta"), []byte(meta), 0o644)
		os.WriteFile(filepath.Join(dir, n+".req.json"), []byte(body), 0o644)
	}
	put("0001", "GET /v1/models 200", `{}`)
	put("0002", "POST /v1/messages 200 ttfb_ms=1", `{"model":"qwen","max_tokens":2048}`)
	put("0003", "POST /v1/messages/count_tokens 200", `{"model":"qwen"}`)
	put("0004", "POST /v1/messages 200", `{"model":"qwen","max_tokens":196,"tool_choice":{"type":"tool","name":"findings"}}`)
	put("0005", "POST /v1/messages 200", `{"model":"qwen-fast","max_tokens":4000}`)
	put("0006", "POST /v1/messages 200", `{"model":"qwen","max_tokens":2048,"x":"yy"}`)
	s, err := readSent(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 2 || s[0].maxTokens != 2048 || s[1].bytes != len(`{"model":"qwen","max_tokens":2048,"x":"yy"}`) {
		t.Errorf("sent %+v", s)
	}
}

func TestDistLine(t *testing.T) {
	if got := (dist{-1, 2, 3, 4, 10}).line("x"); got != "x: n=5 p10=-1 p50=3 p90=10 p99=10 max=10 mean=4, over zero 4 (80%)" {
		t.Errorf("line = %q", got)
	}
}
