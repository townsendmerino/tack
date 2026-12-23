// Package openai is tack's model server over an OpenAI-compatible /v1/chat/completions (DESIGN §6.4; P1 step 7): goinfer's
// own, or any server speaking that API. It implements server.Server, so the loop is the same over it as over goinfer's
// Messages API (package goinfer).
//
// What the wire cannot carry: thinking. A thinking block in the history is not sent back (the API has no field for it,
// and no signature to keep), and Request.Thinking asks for nothing; a server's reasoning_content (or a leading
// <think>...</think> block in content when a template omits reasoning_content) is streamed as thinking and kept in the
// response. CountTokens has no endpoint here and says so; only the eval harness calls it.
package openai

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
)

// Client is one OpenAI-compatible server.
type Client struct {
	name, baseURL, apiKey string
	http                  *http.Client
	now                   func() time.Time
	noStreamOptions       atomic.Bool
}

// New is a client of the server at baseURL (trailing slashes and a trailing /v1 path segment are stripped so either a
// root URL or an OpenAI /v1 URL works), named name in events; apiKey, when set, goes as a Bearer token. hc nil means
// http.DefaultClient.
func New(name, baseURL, apiKey string, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{name: name, baseURL: normalizeBaseURL(baseURL), apiKey: apiKey, http: hc, now: time.Now}
}

func normalizeBaseURL(raw string) string {
	u := strings.TrimRight(raw, "/")
	if before, ok := strings.CutSuffix(u, "/v1"); ok && !strings.HasSuffix(before, ":/") {
		u = strings.TrimRight(before, "/")
	}
	return u
}

// Name implements server.Server.
func (c *Client) Name() string { return c.name }

// ErrNoCount is CountTokens's answer: the API has no count endpoint.
var ErrNoCount = errors.New("openai: an OpenAI-compatible server has no endpoint to count tokens")

// CountTokens implements server.Server: there is no endpoint for it.
func (c *Client) CountTokens(context.Context, server.Request) (int, error) { return 0, ErrNoCount }

type wireFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Arguments   *string         `json:"arguments,omitempty"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireMessage struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content"`
	ToolCalls  []wireCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type wireRequest struct {
	Model         string          `json:"model"`
	Messages      []wireMessage   `json:"messages"`
	Tools         []wireTool      `json:"tools,omitempty"`
	ToolChoice    string          `json:"tool_choice,omitempty"`
	MaxTokens     int             `json:"max_tokens,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	TopK          *int            `json:"top_k,omitempty"`
	Stream        bool            `json:"stream"`
	StreamOptions *map[string]any `json:"stream_options,omitempty"`
}

// toWire is req as the chat completions API takes it. A user message's tool results become tool messages, in order,
// and its text, if any, a user message after them; an assistant message keeps its text and its tool calls.
func toWire(req server.Request) wireRequest {
	w := wireRequest{Model: req.Model, MaxTokens: req.MaxTokens, Temperature: req.Temperature, TopP: req.TopP, TopK: req.TopK,
		Stream: true, StreamOptions: &map[string]any{"include_usage": true}}
	switch req.ToolChoice {
	case "any":
		w.ToolChoice = "required"
	case "none":
		w.ToolChoice = "none"
	}
	if req.System != "" {
		w.Messages = append(w.Messages, wireMessage{Role: "system", Content: new(req.System)})
	}
	for _, t := range req.Tools {
		w.Tools = append(w.Tools, wireTool{Type: "function", Function: wireFunction{Name: t.Name, Description: t.Description, Parameters: t.InputSchema}})
	}
	for _, m := range req.Messages {
		var texts []string
		var calls []wireCall
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				texts = append(texts, b.Text)
			case "tool_use":
				args := string(b.Input)
				calls = append(calls, wireCall{ID: b.ID, Type: "function", Function: wireFunction{Name: b.Name, Arguments: &args}})
			case "tool_result":
				result := b.Result
				if b.IsError && !strings.HasPrefix(result, "error") { // the API has no error flag on a tool message
					result = "error: " + result
				}
				w.Messages = append(w.Messages, wireMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: new(result)})
			}
		}
		switch {
		case m.Role == server.Assistant:
			msg := wireMessage{Role: "assistant", ToolCalls: calls}
			if len(texts) > 0 || len(calls) == 0 {
				msg.Content = new(strings.Join(texts, ""))
			}
			w.Messages = append(w.Messages, msg)
		case len(texts) > 0:
			w.Messages = append(w.Messages, wireMessage{Role: "user", Content: new(strings.Join(texts, "\n\n"))})
		}
	}
	return w
}

func (c *Client) wire(req server.Request) wireRequest {
	w := toWire(req)
	if c.noStreamOptions.Load() {
		w.StreamOptions = nil
	}
	return w
}

// WireBytes implements server.Sizer: the length of the body Stream posts for req.
func (c *Client) WireBytes(req server.Request) (int, error) {
	b, err := json.Marshal(c.wire(req))
	return len(b), err
}

// Stream implements server.Server: POST /v1/chat/completions with stream on. If a strict OpenAI-compatible server
// rejects stream_options with HTTP 400, the client retries once without stream_options and omits it on later calls.
func (c *Client) Stream(ctx context.Context, req server.Request, onDelta func(server.Delta)) (*server.Response, error) {
	if err := server.Validate(req); err != nil {
		return nil, err
	}
	start := c.now()
	w := c.wire(req)
	resp, err := c.post(ctx, "/v1/chat/completions", w, req.RequestID)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest && w.StreamOptions != nil {
		se := readError(resp)
		resp.Body.Close()
		if strings.Contains(strings.ToLower(se.Error()), "stream_options") {
			c.noStreamOptions.Store(true)
			w.StreamOptions = nil
			resp, err = c.post(ctx, "/v1/chat/completions", w, req.RequestID)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, se
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, readError(resp)
	}
	out, err := parseStream(resp.Body, onDelta)
	if err != nil {
		return nil, err
	}
	out.Usage.Wall = c.now().Sub(start)
	server.MarkMalformed(out, req.Tools)
	return out, nil
}

type chunk struct {
	ID      string `json:"id"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens *int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Timings *struct {
		QueueWaitMS *float64 `json:"queue_wait_ms"`
		TTFTMS      *float64 `json:"ttft_ms"`
		PrefillMS   *float64 `json:"prefill_ms"`
		DecodeMS    *float64 `json:"decode_ms"`
	} `json:"timings"`
	Error *struct{ Type, Message string } `json:"error"` // an error mid-stream, in OpenAI's shape
}

// stopReasons maps a finish_reason to tack's stop reasons (Anthropic's names, as the loop reads them).
var stopReasons = map[string]string{"stop": "end_turn", "tool_calls": "tool_use", "length": "max_tokens"}

const (
	thinkOpenTag  = "<think>"
	thinkCloseTag = "</think>"
)

type thinkState int

const (
	thinkStateStart thinkState = iota
	thinkStateInside
	thinkStateAfter
	thinkStateText
)

// thinkFilter splits a leading <think>...</think> block emitted inside delta.content into thinking vs text streams when
// a server's chat template does not populate reasoning_content. Once non-whitespace assistant text has begun, or when
// reasoning_content was already received, literal <think> tags in prose or code pass through as text.
type thinkFilter struct {
	state          thinkState
	buf            string
	sawReasoning   bool
	skipThinkNL    bool
	emittedInBlock bool
	emitThinking   func(string)
	emitText       func(string)
}

func (f *thinkFilter) noteReasoning() {
	f.sawReasoning = true
	if f.state == thinkStateStart {
		f.state = thinkStateText
		if f.buf != "" {
			s := f.buf
			f.buf = ""
			f.emitText(s)
		}
	}
}

func (f *thinkFilter) writeContent(s string) {
	if s == "" {
		return
	}
	if f.sawReasoning && f.state == thinkStateStart {
		f.state = thinkStateText
	}
	if f.state == thinkStateText {
		f.emitText(s)
		return
	}
	f.buf += s
	for f.buf != "" {
		switch f.state {
		case thinkStateStart:
			trimmed := strings.TrimLeft(f.buf, " \t\r\n")
			switch {
			case trimmed == "":
				return
			case strings.HasPrefix(trimmed, thinkOpenTag):
				f.buf = trimmed[len(thinkOpenTag):]
				f.state = thinkStateInside
				f.skipThinkNL = true
				f.emittedInBlock = false
			case strings.HasPrefix(thinkOpenTag, trimmed):
				return
			default:
				out := f.buf
				f.buf = ""
				f.state = thinkStateText
				f.emitText(out)
				return
			}

		case thinkStateInside:
			if f.skipThinkNL {
				f.buf = strings.TrimLeft(f.buf, "\r\n")
				if f.buf == "" {
					return
				}
				f.skipThinkNL = false
			}
			if !f.emittedInBlock {
				trimmed := strings.TrimLeft(f.buf, " \t\r\n")
				switch {
				case trimmed == "":
					return
				case strings.HasPrefix(trimmed, thinkCloseTag):
					f.buf = trimmed[len(thinkCloseTag):]
					f.state = thinkStateAfter
					continue
				case strings.HasPrefix(thinkCloseTag, trimmed):
					return
				default:
					f.emittedInBlock = true
				}
			}
			if idx := strings.Index(f.buf, thinkCloseTag); idx >= 0 {
				if idx > 0 {
					f.emitThinking(f.buf[:idx])
				}
				f.buf = f.buf[idx+len(thinkCloseTag):]
				f.state = thinkStateAfter
				continue
			}
			keep := trailingPrefixLen(f.buf, thinkCloseTag)
			if emitLen := len(f.buf) - keep; emitLen > 0 {
				f.emitThinking(f.buf[:emitLen])
				f.buf = f.buf[emitLen:]
			}
			return

		case thinkStateAfter:
			f.buf = strings.TrimLeft(f.buf, "\r\n")
			if f.buf == "" {
				return
			}
			out := f.buf
			f.buf = ""
			f.state = thinkStateText
			f.emitText(out)
			return
		}
	}
}

func (f *thinkFilter) finish() {
	if f.buf == "" {
		return
	}
	s := f.buf
	f.buf = ""
	switch f.state {
	case thinkStateStart, thinkStateAfter, thinkStateText:
		f.emitText(s)
	case thinkStateInside:
		if f.emittedInBlock || strings.TrimSpace(s) != "" {
			f.emitThinking(s)
		}
	}
}

func trailingPrefixLen(s, tag string) int {
	for n := min(len(s), len(tag)-1); n > 0; n-- {
		if strings.HasPrefix(tag, s[len(s)-n:]) {
			return n
		}
	}
	return 0
}

// parseStream reads an SSE stream of chat.completion.chunk objects into one response. An event's data is its data:
// lines joined by newlines, as the SSE spec has it, and an event ends at a blank line or at the end of the stream. A
// data event that is an error object ({"error":{...}}) is the stream's error, a *server.Error. Text deltas carry the
// index their block will have in the response: 1 after a thinking block, 0 without one.
func parseStream(body io.Reader, onDelta func(server.Delta)) (*server.Response, error) {
	var thinking, content strings.Builder
	type call struct{ id, name, args string }
	calls := map[int]*call{}
	last := -1      // the tool call a chunk without an index continues
	textIndex := -1 // the text block's index, fixed at its first delta
	emit := func(d server.Delta) {
		if onDelta != nil {
			onDelta(d)
		}
	}
	filter := &thinkFilter{
		emitThinking: func(s string) {
			thinking.WriteString(s)
			emit(server.Delta{Index: 0, Kind: "thinking", Text: s})
		},
		emitText: func(s string) {
			if textIndex < 0 {
				textIndex = 0
				if thinking.Len() > 0 {
					textIndex = 1
				}
			}
			content.WriteString(s)
			emit(server.Delta{Index: textIndex, Kind: "text", Text: s})
		},
	}
	out := &server.Response{}
	finished := false
	handle := func(data string) error {
		var ch chunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return fmt.Errorf("openai: a stream chunk is not JSON: %w", err)
		}
		if e := ch.Error; e != nil {
			return &server.Error{Status: http.StatusOK, Type: e.Type, Message: e.Message}
		}
		if ch.ID != "" && out.ServerID == "" {
			out.ServerID = ch.ID
		}
		if u := ch.Usage; u != nil {
			out.Usage.InputTokens, out.Usage.OutputTokens = u.PromptTokens, u.CompletionTokens
			if d := u.PromptTokensDetails; d != nil && d.CachedTokens != nil {
				// cached_tokens are included in prompt_tokens: InputTokens is then the prefilled share (server.Usage).
				r := *d.CachedTokens
				out.Usage.Reused, out.Usage.InputTokens = &r, max(0, u.PromptTokens-r)
			}
		}
		if tm := ch.Timings; tm != nil {
			roundMS := func(v *float64) *int {
				n := int(math.Round(*v))
				return &n
			}
			if tm.QueueWaitMS != nil {
				out.Usage.QueueWaitMS = roundMS(tm.QueueWaitMS)
			}
			if tm.TTFTMS != nil {
				out.Usage.TTFTMS = roundMS(tm.TTFTMS)
			}
			if tm.PrefillMS != nil {
				out.Usage.PrefillMS = roundMS(tm.PrefillMS)
			}
			if tm.DecodeMS != nil {
				out.Usage.DecodeMS = roundMS(tm.DecodeMS)
			}
		}
		for _, choice := range ch.Choices {
			d := choice.Delta
			if r := cmp.Or(d.ReasoningContent, d.Reasoning); r != "" {
				filter.noteReasoning()
				thinking.WriteString(r)
				emit(server.Delta{Index: 0, Kind: "thinking", Text: r})
			}
			if d.Content != "" {
				filter.writeContent(d.Content)
			}
			for _, tc := range d.ToolCalls {
				i := last
				switch {
				case tc.Index != nil:
					i = *tc.Index
				case tc.ID != "" && (last < 0 || calls[last].id != tc.ID): // no index: a new id is a new call
					i = len(calls)
				case last < 0:
					i = 0
				}
				cl := calls[i]
				if cl == nil {
					cl = &call{}
					calls[i] = cl
				}
				last = i
				if tc.ID != "" {
					cl.id = tc.ID
				}
				if tc.Function.Name != "" {
					cl.name = tc.Function.Name
				}
				cl.args += tc.Function.Arguments
			}
			if r := choice.FinishReason; r != nil && *r != "" {
				finished = true
				if s, ok := stopReasons[*r]; ok {
					out.StopReason = s
				} else {
					out.StopReason = *r
				}
			}
		}
		return nil
	}
	var data []string // the event so far
	done := false
	dispatch := func() error {
		if len(data) == 0 {
			return nil
		}
		d := strings.Join(data, "\n")
		data = nil
		if strings.TrimSpace(d) == "[DONE]" {
			done = true
			return nil
		}
		return handle(d)
	}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for !done && sc.Scan() {
		line := sc.Text() // ScanLines drops a CRLF's \r
		switch {
		case line == "":
			if err := dispatch(); err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "data:"):
			d := strings.TrimPrefix(line, "data:")
			data = append(data, strings.TrimPrefix(d, " ")) // one leading space is the field's separator
		}
		// Comments (":") and other fields (event:, id:, retry:) carry nothing the response needs.
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if err := dispatch(); err != nil { // a last event with no blank line after it
		return nil, err
	}
	if !finished {
		return nil, errors.New("openai: the stream ended without a finish_reason")
	}
	filter.finish()
	if thinking.Len() > 0 {
		out.Content = append(out.Content, proto.ModelBlock{Type: "thinking", Thinking: thinking.String()})
	}
	if content.Len() > 0 {
		out.Content = append(out.Content, proto.ModelBlock{Type: "text", Text: content.String()})
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for n, i := range idx {
		cl := calls[i]
		in := json.RawMessage(cl.args)
		if strings.TrimSpace(cl.args) == "" {
			in = json.RawMessage("{}")
		}
		id := cl.id
		if id == "" {
			id = fmt.Sprintf("call_%d", n) // a server that sent none: the loop needs an id to answer
		}
		out.Content = append(out.Content, proto.ModelBlock{Type: "tool_use", ID: id, Name: cl.name, Input: in})
	}
	return out, nil
}

// Models implements server.Server: GET /v1/models. context_window and fast_model are goinfer's additions, absent
// elsewhere.
func (c *Client) Models(ctx context.Context) ([]server.ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	c.auth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, readError(resp)
	}
	ms, err := server.DecodeModels(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("openai: /v1/models: %w", err)
	}
	return ms, nil
}

func (c *Client) post(ctx context.Context, path string, body any, reqID string) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if reqID != "" {
		req.Header.Set("X-Request-Id", reqID)
	}
	c.auth(req)
	return c.http.Do(req)
}

func (c *Client) auth(req *http.Request) {
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
}

// readError turns a non-200 response into a *server.Error, from OpenAI's {"error":{"message","type"}} or the raw body.
func readError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	e := &server.Error{Status: resp.StatusCode}
	if ra, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		e.RetryAfter = time.Duration(ra) * time.Second
	}
	var obj struct {
		Error *struct{ Type, Message string } `json:"error"`
	}
	if json.Unmarshal(body, &obj) == nil && obj.Error != nil {
		e.Type, e.Message = obj.Error.Type, obj.Error.Message
	}
	if e.Type == "" {
		e.Type, e.Message = http.StatusText(resp.StatusCode), strings.TrimSpace(string(body))
	}
	return e
}
