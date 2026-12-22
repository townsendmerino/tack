package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
)

// MarkMalformed records in r.Malformed the tool calls the loop cannot run: a tool not offered, or input that is not a
// JSON object.
func MarkMalformed(r *Response, tools []Tool) {
	offered := map[string]bool{}
	for _, t := range tools {
		offered[t.Name] = true
	}
	for _, b := range r.Content {
		if b.Type != "tool_use" {
			continue
		}
		var obj map[string]json.RawMessage
		why := ""
		switch {
		case !offered[b.Name]:
			why = fmt.Sprintf("no tool named %q", b.Name)
		case json.Unmarshal(b.Input, &obj) != nil:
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
