package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// probeServer answers every /v1/messages request with body and keeps the last request.
func probeServer(t *testing.T, body string) (*goinfer.Client, *map[string]any) {
	t.Helper()
	var last map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &last)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(ts.Close)
	return goinfer.New("goinfer@test", ts.URL, "", nil), &last
}

// TestFirstTokenSeesAReplyThatOpensWithThinking: the first-token probe allows ttftMaxTokens and times the first
// streamed delta of either kind, so a reply whose opening tokens never stream as text (Harmony's channel header) is
// still timed. It asks for thinking only when told to (Arm.ProbeThinking): asking turns the template's thinking on.
// A reply that streams nothing is an error.
func TestFirstTokenSeesAReplyThatOpensWithThinking(t *testing.T) {
	srv, last := probeServer(t, goinfertest.SSEWithReuse("max_tokens", 100, 0, 16,
		proto.ModelBlock{Type: "thinking", Thinking: "The user"}, proto.ModelBlock{Type: "text", Text: "Hi"}))
	d, kind, err := firstToken(context.Background(), srv, "m", "sys", "hello", true)
	if err != nil || kind != "thinking" || d <= 0 {
		t.Fatalf("first token %s, kind %q, err %v", d, kind, err)
	}
	if mt, _ := (*last)["max_tokens"].(float64); int(mt) != ttftMaxTokens || ttftMaxTokens < 8 {
		t.Errorf("max_tokens %v, want ttftMaxTokens (%d), room for a header that never streams", (*last)["max_tokens"], ttftMaxTokens)
	}
	if th, _ := (*last)["thinking"].(map[string]any); th["type"] != "enabled" {
		t.Errorf("told to, the probe did not ask for thinking: %v", (*last)["thinking"])
	}
	if _, _, err := firstToken(context.Background(), srv, "m", "sys", "hello", false); err != nil {
		t.Fatal(err)
	}
	if th, _ := (*last)["thinking"].(map[string]any); th["type"] != "disabled" {
		t.Errorf("by default the probe must send thinking disabled, as the smoke and tack's turns do: %v", (*last)["thinking"])
	}
	srv, _ = probeServer(t, goinfertest.SSEWithReuse("max_tokens", 100, 0, 16))
	if _, _, err := firstToken(context.Background(), srv, "m", "sys", "hello", false); err == nil || !strings.Contains(err.Error(), "no text, thinking or tool call") {
		t.Errorf("a reply that streamed nothing: err %v", err)
	}
}

// TestFirstTokenSeesAReplyThatOpensWithToolUse: when a model answers the TTFT probe with a tool call short enough to
// complete inside ttftMaxTokens, goinfer buffers the call and emits a tool_use block with no text or thinking delta.
// firstToken records first_kind "tool_use" and uses the server's reported ttft_ms when present (falling back to wall
// duration otherwise), without altering replies that stream text or thinking first.
func TestFirstTokenSeesAReplyThatOpensWithToolUse(t *testing.T) {
	call := proto.ModelBlock{Type: "tool_use", ID: "c1", Name: "glob", Input: json.RawMessage(`{"pattern":"*.go"}`)}
	withTimings := strings.Replace(goinfertest.SSE("tool_use", call),
		`"type":"message_delta"`, `"type":"message_delta","timings":{"ttft_ms":412.4}`, 1)
	srv, _ := probeServer(t, withTimings)
	d, kind, err := firstToken(context.Background(), srv, "m", "sys", "hello", false)
	if err != nil || kind != "tool_use" || d != 412*time.Millisecond {
		t.Fatalf("tool_use with server ttft_ms: first %s, kind %q, err %v", d, kind, err)
	}

	// Without server timings (e.g. scripted stand-ins), wall duration still gives a positive reading.
	srv, _ = probeServer(t, goinfertest.Calls("", "c1", "glob", `{"pattern":"*.go"}`).Body)
	d, kind, err = firstToken(context.Background(), srv, "m", "sys", "hello", false)
	if err != nil || kind != "tool_use" || d <= 0 {
		t.Fatalf("tool_use without server timings: first %s, kind %q, err %v", d, kind, err)
	}

	// When prose streams before the tool call, onDelta's live arrival time and kind still win.
	leadWithCall := strings.Replace(goinfertest.SSE("tool_use", proto.ModelBlock{Type: "text", Text: "Checking"}, call),
		`"type":"message_delta"`, `"type":"message_delta","timings":{"ttft_ms":950}`, 1)
	srv, _ = probeServer(t, leadWithCall)
	d, kind, err = firstToken(context.Background(), srv, "m", "sys", "hello", false)
	if err != nil || kind != "text" || d >= 500*time.Millisecond {
		t.Fatalf("text before tool_use must keep streamed delta timing: first %s, kind %q, err %v", d, kind, err)
	}
}

// TestDecodeRefusesTokensThatNeverStreamed: the decode probe times thinking and text alike, asks for thinking only
// when told to, and refuses a reply that counted more tokens than it streamed characters (reasoning held back): an
// error, not an inflated rate.
func TestDecodeRefusesTokensThatNeverStreamed(t *testing.T) {
	long := strings.Repeat("word ", 80) // 400 characters
	srv, last := probeServer(t, goinfertest.SSEWithReuse("max_tokens", 50, 0, 100,
		proto.ModelBlock{Type: "thinking", Thinking: long}, proto.ModelBlock{Type: "text", Text: long}))
	s, err := decodeOnce(context.Background(), srv, "m", true)
	if err != nil || s.Rate <= 0 || s.Tokens != 100 || s.Thinking != 400 || s.TextChars != 400 {
		t.Fatalf("a reply that streamed everything: %+v, err %v", s, err)
	}
	if th, _ := (*last)["thinking"].(map[string]any); th["type"] != "enabled" {
		t.Errorf("told to, the probe did not ask for thinking: %v", (*last)["thinking"])
	}
	if _, err := decodeOnce(context.Background(), srv, "m", false); err != nil {
		t.Fatal(err)
	}
	if th, _ := (*last)["thinking"].(map[string]any); th["type"] != "disabled" {
		t.Errorf("by default the probe must send thinking disabled: %v", (*last)["thinking"])
	}
	// 256 tokens counted, 40 characters streamed: most of the reply never reached the stream.
	srv, _ = probeServer(t, goinfertest.SSEWithReuse("max_tokens", 50, 0, 256,
		proto.ModelBlock{Type: "text", Text: "Once upon"}, proto.ModelBlock{Type: "text", Text: " a time, a keeper lit a"}))
	if s, err := decodeOnce(context.Background(), srv, "m", false); err == nil || !strings.Contains(err.Error(), "held tokens back") {
		t.Errorf("a reply that held tokens back: %+v, err %v", s, err)
	}
}
