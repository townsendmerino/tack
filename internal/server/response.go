package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxInvalidJSONPreview bounds how much of a syntactically invalid tool_use input is quoted into Response.Malformed,
// keeping the resulting error tool_result compact inside a small context window.
const maxInvalidJSONPreview = 80

// MarkMalformed records in r.Malformed the tool calls the loop cannot run: a tool not offered, syntactically invalid
// JSON arguments, or JSON arguments that are not an object. Any syntactically invalid b.Input is normalized in place to
// "{}" so AssistantMessage and ToolCall events marshal cleanly and subsequent requests satisfy Validate while the loop
// reports r.Malformed[b.ID] to the model for self-correction.
func MarkMalformed(r *Response, tools []Tool) {
	offered := map[string]bool{}
	for _, t := range tools {
		offered[t.Name] = true
	}
	for i := range r.Content {
		b := &r.Content[i]
		if b.Type != "tool_use" {
			continue
		}
		valid := json.Valid(b.Input)
		var preview string
		if !valid {
			preview = invalidJSONPreview(b.Input)
			b.Input = json.RawMessage("{}")
		}
		var obj map[string]json.RawMessage
		why := ""
		switch {
		case !offered[b.Name]:
			why = fmt.Sprintf("no tool named %q", b.Name)
		case !valid:
			why = fmt.Sprintf("input is not valid JSON (%s)", preview)
		case json.Unmarshal(b.Input, &obj) != nil || obj == nil:
			why = "input is not a JSON object"
		}
		if why != "" {
			if r.Malformed == nil {
				r.Malformed = map[string]string{}
			}
			r.Malformed[b.ID] = why
		}
	}
}

func invalidJSONPreview(raw []byte) string {
	s := strings.ToValidUTF8(strings.TrimSpace(string(raw)), "\uFFFD")
	if len(s) > maxInvalidJSONPreview {
		cut := maxInvalidJSONPreview
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "..."
	}
	return strconv.Quote(s)
}

// DecodeModels reads a GET /v1/models response body. ContextWindow prefers context_window (goinfer), falling back to
// context_length and max_model_len used by OpenAI-compatible local servers; fast_model is goinfer's thinking-off alias.
func DecodeModels(body io.Reader) ([]ModelInfo, error) {
	var out struct {
		Data []struct {
			ID            string `json:"id"`
			ContextWindow int    `json:"context_window"`
			ContextLength int    `json:"context_length"`
			MaxModelLen   int    `json:"max_model_len"`
			FastModel     string `json:"fast_model"`
		} `json:"data"`
	}
	if err := json.NewDecoder(body).Decode(&out); err != nil {
		return nil, err
	}
	var ms []ModelInfo
	for _, d := range out.Data {
		ms = append(ms, ModelInfo{
			ID:            d.ID,
			ContextWindow: cmp.Or(d.ContextWindow, d.ContextLength, d.MaxModelLen),
			FastModel:     d.FastModel,
		})
	}
	return ms, nil
}
