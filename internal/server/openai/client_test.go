package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
)

// sse is a stream of chunks, as the API sends them, then [DONE].
func sse(chunks ...string) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\n\n")
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

// Hand-written wire fixtures in the shape OpenAI documents for chat.completion.chunk.
var (
	textStream = sse(
		`{"choices":[{"index":0,"delta":{"role":"assistant","content":"It is "},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"content":"in a.go."},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":1200,"completion_tokens":6,"prompt_tokens_details":{"cached_tokens":1000}}}`)
	toolStream = sse(
		`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read","arguments":""}}]},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":900,"completion_tokens":12}}`)
)

// fake serves streams in order, and records each request's body and headers.
type fake struct {
	mu      sync.Mutex
	streams []string
	status  int
	header  http.Header
	bodies  []map[string]any
	auth    []string
	reqIDs  []string
	paths   []string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.URL.Path)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.reqIDs = append(f.reqIDs, r.Header.Get("X-Request-Id"))
	if r.URL.Path == "/v1/models" {
		io.WriteString(w, `{"object":"list","data":[{"id":"qwen","object":"model","context_window":16384,"fast_model":"qwen-fast"}]}`)
		return
	}
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	f.bodies = append(f.bodies, body)
	maps.Copy(w.Header(), f.header)
	if f.status != 0 {
		w.WriteHeader(f.status)
		io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit"}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	io.WriteString(w, f.streams[0])
	f.streams = f.streams[1:]
}

func client(t *testing.T, f *fake) *Client {
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	return New("openai@test", ts.URL, "k3y", ts.Client())
}

func readTool() server.Tool {
	return server.Tool{Name: "read", Description: "Read a file.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)}
}

// TestTheRequestIsChatCompletions: the system prompt, a tool call and its result, a nudge and the tools go as the API
// takes them; a thinking block is not sent; tool_choice any is required; the key is a Bearer token.
func TestTheRequestIsChatCompletions(t *testing.T) {
	f := &fake{streams: []string{textStream}}
	c := client(t, f)
	temp := 0.7
	req := server.Request{Model: "qwen", System: "You are tack.", MaxTokens: 256, Temperature: &temp, ToolChoice: "any",
		Tools: []server.Tool{readTool()},
		Messages: []server.Message{
			{Role: server.User, Content: []server.Block{server.TextBlock("Where is A?")}},
			{Role: server.Assistant, Content: []server.Block{{ModelBlock: proto.ModelBlock{Type: "thinking", Thinking: "hm"}},
				{ModelBlock: proto.ModelBlock{Type: "tool_use", ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":"a.go"}`)}}}},
			{Role: server.User, Content: []server.Block{server.ToolResultBlock("call_1", "package a", false), server.TextBlock("Answer now.")}},
		}}
	if _, err := c.Stream(context.Background(), req, func(server.Delta) {}); err != nil {
		t.Fatal(err)
	}
	b := f.bodies[0]
	got, _ := json.Marshal(b["messages"])
	want := `[{"content":"You are tack.","role":"system"},{"content":"Where is A?","role":"user"},` +
		`{"content":null,"role":"assistant","tool_calls":[{"function":{"arguments":"{\"path\":\"a.go\"}","name":"read"},"id":"call_1","type":"function"}]},` +
		`{"content":"package a","role":"tool","tool_call_id":"call_1"},{"content":"Answer now.","role":"user"}]`
	if string(got) != want {
		t.Errorf("messages:\n got %s\nwant %s", got, want)
	}
	tools, _ := json.Marshal(b["tools"])
	if f.paths[0] != "/v1/chat/completions" || b["tool_choice"] != "required" || b["stream"] != true || b["max_tokens"] != 256.0 ||
		b["temperature"] != 0.7 || !strings.Contains(string(tools), `"type":"function"`) || f.auth[0] != "Bearer k3y" {
		t.Errorf("request %v (tools %s), path %s, auth %q", b, tools, f.paths[0], f.auth[0])
	}
	if so, _ := json.Marshal(b["stream_options"]); string(so) != `{"include_usage":true}` {
		t.Errorf("stream_options %s", so)
	}
}

// TestAStreamBecomesAResponse: text deltas, a tool call whose arguments come in pieces, the finish reason and the usage,
// with cached tokens as reuse.
func TestAStreamBecomesAResponse(t *testing.T) {
	f := &fake{streams: []string{textStream, toolStream}}
	c := client(t, f)
	var deltas []string
	r, err := c.Stream(context.Background(), server.Request{Model: "qwen", MaxTokens: 64, Tools: []server.Tool{readTool()},
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("q")}}}},
		func(d server.Delta) { deltas = append(deltas, d.Kind+":"+d.Text) })
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Content) != 1 || r.Content[0].Text != "It is in a.go." || r.StopReason != "end_turn" ||
		strings.Join(deltas, "|") != "text:It is |text:in a.go." {
		t.Errorf("text response %+v, deltas %q", r, deltas)
	}
	if r.Usage.Reused == nil || *r.Usage.Reused != 1000 || r.Usage.InputTokens != 200 || r.Usage.OutputTokens != 6 {
		t.Errorf("usage %+v: want 200 prefilled of 1,200, 1,000 reused", r.Usage)
	}
	r, err = c.Stream(context.Background(), server.Request{Model: "qwen", MaxTokens: 64, Tools: []server.Tool{readTool()},
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("q")}}}}, func(server.Delta) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Content) != 1 || r.Content[0].Type != "tool_use" || r.Content[0].ID != "call_1" || r.Content[0].Name != "read" ||
		string(r.Content[0].Input) != `{"path":"a.go"}` || r.StopReason != "tool_use" || len(r.Malformed) != 0 ||
		r.Usage.Reused != nil || r.Usage.InputTokens != 900 {
		t.Errorf("tool response %+v", r)
	}
}

func TestReasoningIsThinking(t *testing.T) {
	f := &fake{streams: []string{sse(
		`{"choices":[{"index":0,"delta":{"reasoning_content":"look in a.go"},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"content":"a.go"},"finish_reason":"stop"}]}`)}}
	var kinds []string
	r, err := client(t, f).Stream(context.Background(), server.Request{Model: "qwen", MaxTokens: 8,
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("q")}}}},
		func(d server.Delta) { kinds = append(kinds, d.Kind) })
	if err != nil || len(r.Content) != 2 || r.Content[0].Type != "thinking" || r.Content[0].Thinking != "look in a.go" ||
		strings.Join(kinds, ",") != "thinking,text" {
		t.Errorf("%v: %+v, %q", err, r, kinds)
	}
}

// TestABadStreamOrCallIsCaught: a stream with no finish reason, a chunk that is not JSON, an unknown tool and
// arguments that are not an object.
func TestABadStreamOrCallIsCaught(t *testing.T) {
	q := server.Request{Model: "qwen", MaxTokens: 8, Tools: []server.Tool{readTool()},
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("q")}}}}
	for name, s := range map[string]string{
		"no finish": sse(`{"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null}]}`),
		"not JSON":  "data: {oops\n\n",
	} {
		if _, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), q, func(server.Delta) {}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	bad := sse(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"rm","arguments":"{}"}},` +
		`{"index":1,"id":"c2","function":{"name":"read","arguments":"[1]"}}]},"finish_reason":"tool_calls"}]}`)
	r, err := client(t, &fake{streams: []string{bad}}).Stream(context.Background(), q, func(server.Delta) {})
	if err != nil || r.Malformed["c1"] == "" || r.Malformed["c2"] == "" || r.Content[0].ID != "c1" || r.Content[1].ID != "c2" {
		t.Errorf("%v: %+v", err, r)
	}
}

func TestAnErrorIsAServerError(t *testing.T) {
	f := &fake{status: 429, header: http.Header{"Retry-After": {"7"}}}
	_, err := client(t, f).Stream(context.Background(), server.Request{Model: "qwen", MaxTokens: 8,
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("q")}}}}, func(server.Delta) {})
	var se *server.Error
	if !errors.As(err, &se) || se.Status != 429 || se.Type != "rate_limit" || se.Message != "slow down" || se.RetryAfter.Seconds() != 7 {
		t.Errorf("error %#v", err)
	}
}

func TestModelsAndNoCount(t *testing.T) {
	c := client(t, &fake{})
	ms, err := c.Models(context.Background())
	if err != nil || len(ms) != 1 || ms[0].ID != "qwen" || ms[0].ContextWindow != 16384 || ms[0].FastModel != "qwen-fast" {
		t.Errorf("models %+v, %v", ms, err)
	}
	if _, err := c.CountTokens(context.Background(), server.Request{}); !errors.Is(err, ErrNoCount) {
		t.Errorf("CountTokens: %v", err)
	}
}

func simple() server.Request {
	return server.Request{Model: "qwen", MaxTokens: 8, Tools: []server.Tool{readTool()},
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("q")}}}}
}

// TestAnErrorInTheStreamIsAServerError: an error event mid-stream is the server's error, not a stream with no end.
func TestAnErrorInTheStreamIsAServerError(t *testing.T) {
	s := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"error\":{\"message\":\"the model crashed\",\"type\":\"server_error\"}}\n\n"
	_, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), func(server.Delta) {})
	var se *server.Error
	if !errors.As(err, &se) || se.Type != "server_error" || se.Message != "the model crashed" {
		t.Errorf("error %#v", err)
	}
}

// TestAnEventCanSpanLines: an event's data: lines join with newlines (the SSE spec), lines may end in CRLF, and the last
// event needs no blank line after it.
func TestAnEventCanSpanLines(t *testing.T) {
	s := "data: {\"choices\":[{\"index\":0,\r\ndata: \"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\r\n\r\n: a comment\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1}}"
	r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), func(server.Delta) {})
	if err != nil || len(r.Content) != 1 || r.Content[0].Text != "hi" || r.Usage.InputTokens != 5 {
		t.Errorf("%v: %+v", err, r)
	}
}

// TestAFailedToolResultSaysSo: the API has no error flag on a tool message, so a failed result says it in its text.
func TestAFailedToolResultSaysSo(t *testing.T) {
	f := &fake{streams: []string{textStream}}
	req := simple()
	req.Messages = append(req.Messages,
		server.Message{Role: server.Assistant, Content: []server.Block{{ModelBlock: proto.ModelBlock{Type: "tool_use", ID: "c1", Name: "read", Input: json.RawMessage(`{}`)}}}},
		server.Message{Role: server.User, Content: []server.Block{server.ToolResultBlock("c1", "no such file", true)}})
	if _, err := client(t, f).Stream(context.Background(), req, func(server.Delta) {}); err != nil {
		t.Fatal(err)
	}
	msgs, _ := json.Marshal(f.bodies[0]["messages"])
	if !strings.Contains(string(msgs), `"content":"error: no such file","role":"tool"`) {
		t.Errorf("messages %s", msgs)
	}
}

// TestCallsWithNoIndexOrIDStayApart: chunks with no index are told apart by their ids, and a call with no id gets one.
func TestCallsWithNoIndexOrIDStayApart(t *testing.T) {
	s := sse(`{"choices":[{"index":0,"delta":{"tool_calls":[{"id":"a","function":{"name":"read","arguments":"{\"path\":"}}]},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"\"x\"}"}}]},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"id":"b","function":{"name":"read","arguments":"{\"path\":\"y\"}"}}]},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":2,"function":{"name":"read","arguments":"{\"path\":\"z\"}"}}]},"finish_reason":"tool_calls"}]}`)
	r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), func(server.Delta) {})
	if err != nil || len(r.Content) != 3 || r.Content[0].ID != "a" || string(r.Content[0].Input) != `{"path":"x"}` ||
		r.Content[1].ID != "b" || r.Content[2].ID != "call_2" || string(r.Content[2].Input) != `{"path":"z"}` {
		t.Errorf("%v: %+v", err, r.Content)
	}
}

// TestADroppedBodyIsNotAServerError: a stream cut mid-way is a plain error, as goinfer's client gives, so the loop
// treats it the same: not retried, a server failure for the turn.
func TestADroppedBodyIsNotAServerError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000") // promises more than it sends
		io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"},\"finish_reason\":null}]}\n\n")
	}))
	t.Cleanup(ts.Close)
	_, err := New("o", ts.URL, "", ts.Client()).Stream(context.Background(), simple(), func(server.Delta) {})
	var se *server.Error
	if err == nil || errors.As(err, &se) {
		t.Errorf("error %#v; want a plain error", err)
	}
}

// TestATextDeltasIndexIsItsBlock: a text delta's index is its block's in the response: 0 alone, 1 after thinking.
func TestATextDeltasIndexIsItsBlock(t *testing.T) {
	for name, c := range map[string]struct {
		stream string
		want   int
	}{
		"alone":          {sse(`{"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}]}`), 0},
		"after thinking": {sse(`{"choices":[{"index":0,"delta":{"reasoning_content":"r"},"finish_reason":null}]}`, `{"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}]}`), 1},
	} {
		got := -1
		r, err := client(t, &fake{streams: []string{c.stream}}).Stream(context.Background(), simple(), func(d server.Delta) {
			if d.Kind == "text" {
				got = d.Index
			}
		})
		if err != nil || got != c.want || r.Content[got].Type != "text" {
			t.Errorf("%s: text delta index %d, want %d (%v, %+v)", name, got, c.want, err, r)
		}
	}
}

// TestWireBytesIsTheBodyStreamPosts: WireBytes is the length of the body the server receives from Stream, and the client is a
// server.Sizer.
func TestWireBytesIsTheBodyStreamPosts(t *testing.T) {
	var got []int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, len(b))
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, textStream)
	}))
	defer ts.Close()
	c := New("openai@test", ts.URL, "k3y", ts.Client())
	var _ server.Sizer = c
	req := server.Request{Model: "qwen", System: "You are tack.", MaxTokens: 256, Tools: []server.Tool{readTool()},
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock("Where is A?")}}}}
	n, err := c.WireBytes(req)
	if err != nil || n == 0 {
		t.Fatalf("WireBytes = %d, %v", n, err)
	}
	var streamed strings.Builder
	if _, err := c.Stream(context.Background(), req, func(d server.Delta) { streamed.WriteString(d.Text) }); err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "It is in a.go." {
		t.Fatalf("the delta callback saw %q, want the streamed text", streamed.String())
	}
	if len(got) != 1 || got[0] != n {
		t.Fatalf("Stream posted %v bytes; WireBytes said %d", got, n)
	}
}

// TestRequestIDHeader: Request.RequestID goes as X-Request-Id when non-empty and is omitted when empty.
func TestRequestIDHeader(t *testing.T) {
	f := &fake{streams: []string{textStream, textStream}}
	c := client(t, f)
	req := simple()
	req.RequestID = "s_01ABC.3"
	if _, err := c.Stream(context.Background(), req, func(server.Delta) {}); err != nil {
		t.Fatal(err)
	}
	req.RequestID = ""
	if _, err := c.Stream(context.Background(), req, func(server.Delta) {}); err != nil {
		t.Fatal(err)
	}
	if len(f.reqIDs) != 2 || f.reqIDs[0] != "s_01ABC.3" || f.reqIDs[1] != "" {
		t.Fatalf("X-Request-Id headers = %q, want [\"s_01ABC.3\" \"\"]", f.reqIDs)
	}
}

// TestCombinedFinalChunkUsageAndClamp: a final SSE chunk carrying both finish_reason and usage with cached_tokens
// records reuse cleanly, and InputTokens never goes negative if cached_tokens exceeds prompt_tokens.
func TestCombinedFinalChunkUsageAndClamp(t *testing.T) {
	combined := sse(
		`{"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":800}}}`)
	overCached := sse(
		`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":150}}}`)

	r, err := client(t, &fake{streams: []string{combined}}).Stream(context.Background(), simple(), func(server.Delta) {})
	if err != nil {
		t.Fatal(err)
	}
	if r.StopReason != "end_turn" || r.Usage.Reused == nil || *r.Usage.Reused != 800 || r.Usage.InputTokens != 200 || r.Usage.OutputTokens != 4 {
		t.Fatalf("combined chunk usage = %+v (stop %q), want reused=800 input=200 output=4", r.Usage, r.StopReason)
	}
	r2, err := client(t, &fake{streams: []string{overCached}}).Stream(context.Background(), simple(), func(server.Delta) {})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Usage.InputTokens != 0 || r2.Usage.Reused == nil || *r2.Usage.Reused != 150 {
		t.Fatalf("over-cached usage = %+v, want InputTokens clamped to 0 and Reused=150", r2.Usage)
	}
}

// TestReasoningFallbackField: delta.reasoning streams as thinking when delta.reasoning_content is absent.
func TestReasoningFallbackField(t *testing.T) {
	s := sse(
		`{"choices":[{"index":0,"delta":{"reasoning":"plan step"},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}`)
	var kinds []string
	r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), func(d server.Delta) {
		kinds = append(kinds, d.Kind+":"+d.Text)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Content) != 2 || r.Content[0].Type != "thinking" || r.Content[0].Thinking != "plan step" ||
		strings.Join(kinds, "|") != "thinking:plan step|text:done" {
		t.Fatalf("content=%+v deltas=%q", r.Content, kinds)
	}
}

// TestFractionalTimings: goinfer emits sub-millisecond float64 timings; OpenAI SSE parsing rounds them to integer ms.
func TestFractionalTimings(t *testing.T) {
	s := sse(
		`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2},"timings":{"queue_wait_ms":0.001,"ttft_ms":42.6,"prefill_ms":37.279,"decode_ms":200.5}}`)
	r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), func(server.Delta) {})
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.QueueWaitMS == nil || *r.Usage.QueueWaitMS != 0 ||
		r.Usage.TTFTMS == nil || *r.Usage.TTFTMS != 43 ||
		r.Usage.PrefillMS == nil || *r.Usage.PrefillMS != 37 ||
		r.Usage.DecodeMS == nil || *r.Usage.DecodeMS != 201 {
		t.Fatalf("unexpected fractional timings: %+v", r.Usage)
	}
}

// TestBaseURLNormalization: baseURL values ending in /v1 or /v1/ hit /v1/models and /v1/chat/completions rather than
// /v1/v1/*, including behind a reverse-proxy path prefix, while a host literally named "v1" is preserved.
func TestBaseURLNormalization(t *testing.T) {
	for _, suffix := range []string{"", "/", "/v1", "/v1/"} {
		f := &fake{streams: []string{textStream}}
		ts := httptest.NewServer(f)
		t.Cleanup(ts.Close)
		c := New("openai@test", ts.URL+suffix, "k3y", ts.Client())
		if _, err := c.Models(context.Background()); err != nil {
			t.Fatalf("suffix %q Models: %v", suffix, err)
		}
		if _, err := c.Stream(context.Background(), simple(), nil); err != nil {
			t.Fatalf("suffix %q Stream: %v", suffix, err)
		}
		if len(f.paths) != 2 || f.paths[0] != "/v1/models" || f.paths[1] != "/v1/chat/completions" {
			t.Errorf("suffix %q hit paths %v, want [/v1/models /v1/chat/completions]", suffix, f.paths)
		}
	}

	var subPaths []string
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subPaths = append(subPaths, r.URL.Path)
		io.WriteString(w, `{"object":"list","data":[{"id":"qwen"}]}`)
	}))
	t.Cleanup(sub.Close)
	if _, err := New("openai@sub", sub.URL+"/proxy/v1/", "", sub.Client()).Models(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(subPaths) != 1 || subPaths[0] != "/proxy/v1/models" {
		t.Fatalf("prefixed /v1/ hit %v, want [/proxy/v1/models]", subPaths)
	}

	if got := New("openai@host", "http://v1/", "", nil).baseURL; got != "http://v1" {
		t.Errorf("host named v1 normalized to %q, want http://v1", got)
	}
}

// TestInlineThinkTagsInContent: when a template emits <think>...</think> inside delta.content instead of
// reasoning_content, thinking routes to a thinking block and thinking deltas without leaking raw tags into text.
func TestInlineThinkTagsInContent(t *testing.T) {
	t.Run("split across chunk boundaries", func(t *testing.T) {
		s := sse(
			`{"choices":[{"index":0,"delta":{"content":"<th"},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"ink>\nlook in "},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"a.go</th"},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"ink>\n\nIt is "},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"in a.go."},"finish_reason":"stop"}]}`,
		)
		var thinkDeltas, textDeltas strings.Builder
		var textIdx []int
		r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), func(d server.Delta) {
			switch d.Kind {
			case "thinking":
				if d.Index != 0 {
					t.Errorf("thinking delta index = %d, want 0", d.Index)
				}
				thinkDeltas.WriteString(d.Text)
			case "text":
				textIdx = append(textIdx, d.Index)
				textDeltas.WriteString(d.Text)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Content) != 2 || r.Content[0].Type != "thinking" || r.Content[0].Thinking != "look in a.go" ||
			r.Content[1].Type != "text" || r.Content[1].Text != "It is in a.go." {
			t.Fatalf("content = %+v", r.Content)
		}
		if thinkDeltas.String() != r.Content[0].Thinking || textDeltas.String() != r.Content[1].Text {
			t.Fatalf("deltas thinking=%q text=%q did not match blocks %+v", thinkDeltas.String(), textDeltas.String(), r.Content)
		}
		for _, idx := range textIdx {
			if idx != 1 {
				t.Fatalf("text delta indices = %v, want all 1", textIdx)
			}
		}
	})

	t.Run("empty think block produces no thinking block", func(t *testing.T) {
		s := sse(
			`{"choices":[{"index":0,"delta":{"content":"<think>\n\n</think>\n\n"},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"It is in a.go."},"finish_reason":"stop"}]}`,
		)
		var kinds []string
		var idx int
		r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), func(d server.Delta) {
			kinds = append(kinds, d.Kind)
			idx = d.Index
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Content) != 1 || r.Content[0].Type != "text" || r.Content[0].Text != "It is in a.go." ||
			strings.Join(kinds, ",") != "text" || idx != 0 {
			t.Fatalf("content = %+v, kinds = %v, idx = %d", r.Content, kinds, idx)
		}
	})

	t.Run("think before tool call leaves no blank text block", func(t *testing.T) {
		s := sse(
			`{"choices":[{"index":0,"delta":{"content":"<think>read a.go first</think>\n\n"},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"read","arguments":"{\"path\":\"a.go\"}"}}]},"finish_reason":"tool_calls"}]}`,
		)
		r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Content) != 2 || r.Content[0].Type != "thinking" || r.Content[0].Thinking != "read a.go first" ||
			r.Content[1].Type != "tool_use" || r.Content[1].Name != "read" {
			t.Fatalf("content = %+v", r.Content)
		}
	})

	t.Run("unclosed think on max_tokens stays in thinking", func(t *testing.T) {
		s := sse(
			`{"choices":[{"index":0,"delta":{"content":"<think>still thinking</th"},"finish_reason":"length"}]}`,
		)
		r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Content) != 1 || r.Content[0].Type != "thinking" || r.Content[0].Thinking != "still thinking</th" {
			t.Fatalf("content = %+v", r.Content)
		}
	})

	t.Run("literal think tag inside normal text is preserved", func(t *testing.T) {
		s := sse(
			`{"choices":[{"index":0,"delta":{"content":"Parse <think>x</think> tags."},"finish_reason":"stop"}]}`,
		)
		r, err := client(t, &fake{streams: []string{s}}).Stream(context.Background(), simple(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Content) != 1 || r.Content[0].Type != "text" || r.Content[0].Text != "Parse <think>x</think> tags." {
			t.Fatalf("content = %+v", r.Content)
		}
	})

	t.Run("chunk splitting invariance at 1-byte boundaries", func(t *testing.T) {
		cases := []string{
			"<think>\nlook in a.go\n</think>\n\nIt is in a.go.",
			"<think>\n\n</think>\n\nIt is in a.go.",
			"<think>  indented</think>  answer",
			"<think>example</think>\n\n<think>literal answer</think>",
			"<code>not think</code>",
		}
		for _, raw := range cases {
			wholeJSON, _ := json.Marshal(raw)
			whole := sse(`{"choices":[{"index":0,"delta":{"content":` + string(wholeJSON) + `},"finish_reason":"stop"}]}`)

			var byteChunks []string
			for i := range len(raw) {
				bJSON, _ := json.Marshal(raw[i : i+1])
				byteChunks = append(byteChunks, `{"choices":[{"index":0,"delta":{"content":`+string(bJSON)+`},"finish_reason":null}]}`)
			}
			byteChunks = append(byteChunks, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
			byByte := sse(byteChunks...)

			var wThink, wText, bThink, bText strings.Builder
			rWhole, err := client(t, &fake{streams: []string{whole}}).Stream(context.Background(), simple(), func(d server.Delta) {
				if d.Kind == "thinking" {
					wThink.WriteString(d.Text)
				} else {
					wText.WriteString(d.Text)
				}
			})
			if err != nil {
				t.Fatalf("%q whole: %v", raw, err)
			}
			rByte, err := client(t, &fake{streams: []string{byByte}}).Stream(context.Background(), simple(), func(d server.Delta) {
				if d.Kind == "thinking" {
					bThink.WriteString(d.Text)
				} else {
					bText.WriteString(d.Text)
				}
			})
			if err != nil {
				t.Fatalf("%q byte-by-byte: %v", raw, err)
			}
			g1, _ := json.Marshal(rWhole.Content)
			g2, _ := json.Marshal(rByte.Content)
			if string(g1) != string(g2) || wThink.String() != bThink.String() || wText.String() != bText.String() {
				t.Fatalf("%q mismatch:\n whole=%s (think=%q text=%q)\n  byte=%s (think=%q text=%q)",
					raw, g1, wThink.String(), wText.String(), g2, bThink.String(), bText.String())
			}
		}
	})
}

// TestStreamOptionsFallbackOn400: a strict server rejecting stream_options with HTTP 400 is retried without
// stream_options and remembered for subsequent calls (including WireBytes), while unrelated 400 errors are not retried.
func TestStreamOptionsFallbackOn400(t *testing.T) {
	var calls int
	var lastBytes int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		lastBytes = len(raw)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if _, has := body["stream_options"]; has {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"Unrecognized request argument supplied: stream_options","type":"invalid_request_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, textStream)
	}))
	t.Cleanup(ts.Close)

	c := New("openai@strict", ts.URL, "", ts.Client())
	r, err := c.Stream(context.Background(), simple(), nil)
	if err != nil {
		t.Fatalf("first Stream with stream_options fallback: %v", err)
	}
	if calls != 2 || len(r.Content) != 1 || r.Content[0].Text != "It is in a.go." {
		t.Fatalf("calls=%d content=%+v", calls, r.Content)
	}
	wb, err := c.WireBytes(simple())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stream(context.Background(), simple(), nil); err != nil {
		t.Fatalf("second Stream: %v", err)
	}
	if calls != 3 || wb != lastBytes {
		t.Fatalf("calls=%d (want 3, no extra 400), WireBytes=%d lastBytes=%d", calls, wb, lastBytes)
	}

	otherCalls := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherCalls++
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"message":"prompt is too long","type":"invalid_request_error"}}`)
	}))
	t.Cleanup(other.Close)
	if _, err := New("openai@other", other.URL, "", other.Client()).Stream(context.Background(), simple(), nil); err == nil || otherCalls != 1 {
		t.Fatalf("unrelated 400: err=%v calls=%d, want 1 call and error", err, otherCalls)
	}
}

// TestTruncatedToolCallJSONMarshalsAndValidates: truncated JSON arguments from parseStream + MarkMalformed record a
// malformed reason with a snippet preview, normalize Input to "{}", marshal into proto.AssistantMessage, and pass
// server.Validate on the next turn.
func TestTruncatedToolCallJSONMarshalsAndValidates(t *testing.T) {
	truncated := sse(
		`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_trunc","type":"function","function":{"name":"read","arguments":"{\"path\":\"a.go"}}]},"finish_reason":"tool_calls"}]}`,
	)
	c := client(t, &fake{streams: []string{truncated}})
	req := simple()
	r, err := c.Stream(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	why := r.Malformed["call_trunc"]
	if why == "" || !strings.Contains(why, "a.go") {
		t.Fatalf("Malformed = %v; want call_trunc reason quoting truncated JSON", r.Malformed)
	}
	if len(r.Content) != 1 || string(r.Content[0].Input) != "{}" {
		t.Fatalf("Content = %+v; want Input normalized to \"{}\"", r.Content)
	}
	if _, err := json.Marshal(proto.AssistantMessage{Request: 1, Content: r.Content, StopReason: r.StopReason}); err != nil {
		t.Fatalf("json.Marshal(AssistantMessage): %v", err)
	}
	var conv server.Conversation
	conv.Model, conv.MaxTokens, conv.Tools = "qwen", 64, req.Tools
	_ = conv.BeginTurn("q", false)
	if err := conv.AddResponse(r.Content); err != nil {
		t.Fatal(err)
	}
	if err := conv.AnswerTools([]server.ToolResult{{ID: "call_trunc", Result: "error: malformed tool call: " + why, IsError: true}}); err != nil {
		t.Fatal(err)
	}
	if err := server.Validate(conv.Request()); err != nil {
		t.Fatalf("server.Validate on follow-up request: %v", err)
	}
}
