package main

import (
	"os"
	"path/filepath"
	"strconv"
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

// TestPairingGuards: a request paired with another's prompt shows an implausible rate, and requests out of order are
// not numbered.
func TestPairingGuards(t *testing.T) {
	s := []sent{{bytes: 4000}, {bytes: 8000}}
	if !plausible(s, conv{prompt: []int{1200, 2400}}) {
		t.Error("a sound pairing read as implausible")
	}
	if plausible(s, conv{prompt: []int{1200, 200}}) {
		t.Error("40 bytes a token read as plausible")
	}
	if plausible(s, conv{prompt: []int{1200, 9000}}) {
		t.Error("under one byte a token read as plausible")
	}
	if !plausible(s, conv{prompt: []int{1200, 0}}) {
		t.Error("an unreported prompt made the pairing implausible")
	}
}

func TestReadConvNumbering(t *testing.T) {
	write := func(reqs ...int) string {
		p := filepath.Join(t.TempDir(), "events.jsonl")
		var b []byte
		for i, r := range reqs {
			b = append(b, []byte(`{"seq":`+itoa(i+1)+`,"time":"2026-11-30T00:00:00Z","type":"request.sent","cause":0,"payload":{"request":`+itoa(r)+`}}`+"\n")...)
		}
		b = append(b, []byte("not json\n")...)
		os.WriteFile(p, b, 0o644)
		return p
	}
	c, err := readConv(write(1, 0, 2, 3))
	if err != nil || !c.numbered || len(c.prompt) != 3 || c.dropped != 1 {
		t.Errorf("1, 0, 2, 3: %+v, %v", c, err)
	}
	if c, _ := readConv(write(1, 3, 2)); c.numbered {
		t.Error("1, 3, 2 read as numbered")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
