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

// TestOriginalSize: a whole result is its own length less notes; a note, a fit cut and a cap cut say the original size.
func TestOriginalSize(t *testing.T) {
	for in, want := range map[string]int{
		"abc":                   3,
		"abc\n\n[tack: a note]": 3,
		"[window nearly full: this output (5000 bytes, 80 lines) is not shown. Finish up: x]":  5000,
		"head\n[… cut 4000 of 9000 bytes (1 of 2 lines) to fit the window; narrow it …]\ntail": 9000,
		"head\n[… 100 bytes omitted …]\ntail":                                                  108,
	} {
		if got := originalSize(in); got != want {
			t.Errorf("originalSize(%q) = %d, want %d", in, got, want)
		}
	}
}

// TestFitResponse: results take the room in order; a long one is cut while 1 KiB or more is left, and becomes a note
// below that; one under 1 KiB always passes whole.
func TestFitResponse(t *testing.T) {
	o := fitResponse([]int{500, 3000, 3000, 900}, 3000)
	// 500 whole (2500 left); 3000 cut to 2500 (0 left); 3000 a note; 900 whole.
	if o.notes != 1 || o.cuts != 1 || o.shown != 500+2500+markerBytes+noteBytes+900 {
		t.Errorf("outcome %+v", o)
	}
	if o := fitResponse([]int{20000}, 1<<20); o.cuts != 1 || o.shown != maxResultBytes+markerBytes {
		t.Errorf("over the result cap: %+v", o)
	}
}

// TestRoomFor: the room grows by the allowance given back, at the request's scaled rate.
func TestRoomFor(t *testing.T) {
	// 12,000 bytes for 4,000 tokens: 3.0 a token, scaled 2.55.
	a, b := roomFor(16384, 4000, 50, 12000, 2048), roomFor(16384, 4000, 50, 12000, 512)
	rate := 0.85 * 12000.0 / 4000.0
	if a != int(float64(16384-4000-50-2048-512)*rate) || b-a < int(1536*rate)-1 || b-a > int(1536*rate)+1 {
		t.Errorf("room %d and %d", a, b)
	}
}

// TestOverrunCheckFloorAndGuards: today's rule (A = 2,048) adds no overrun by construction; a smaller allowance's extra
// bytes are counted when the prompt shrank before the next request (a compaction) and when the response showed only a
// note, at the most tokens a byte tack assumes, where the first reading missed the one and inflated the other.
func TestOverrunCheckFloorAndGuards(t *testing.T) {
	note := "[window nearly full: this output (20000 bytes, 400 lines) is not shown. Finish up: x]"
	run := func(next int) (*reserveArm, *reserveArm) {
		arms := []*reserveArm{{a: 2048}, {a: 304}}
		s := []sent{{bytes: 120000}, {bytes: 120000}}
		c := conv{prompt: []int{15000, next}, output: []int{30, 30}, results: [][]string{{note}, nil}}
		replayReserve(arms, 16384, s, c)
		return arms[0], arms[1]
	}
	// A compaction: the next prompt is no larger. The 304 arm shows about 3,400 bytes more, about 1,700 tokens at the
	// most tack assumes: an overrun.
	today, small := run(15000)
	if today.overruns != 0 || small.overruns != 1 {
		t.Errorf("after a compaction: overruns %d at 2,048 (want 0), %d at 304 (want 1)", today.overruns, small.overruns)
	}
	if small.overrunsOld != 0 {
		t.Errorf("the first reading counted %d; it is kept to show it missed this one", small.overrunsOld)
	}
	// Room to spare: no arm overruns.
	if today, small := run(12000); today.overruns != 0 || small.overruns != 0 {
		t.Errorf("with room: overruns %d and %d", today.overruns, small.overruns)
	}
}
