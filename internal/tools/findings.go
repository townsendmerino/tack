package tools

import (
	"context"
	"encoding/json"

	"github.com/townsendmerino/tack/internal/server"
)

// FindingsTool is the findings tool's name. The handoff (loop.Config.Handoff) asks for it with a tool choice naming it
// and reads the call's input itself, so Run is reached only when the model calls it unasked.
const FindingsTool = "findings"

// Findings is a findings call's input: what the explore phase found, which the handoff carries into a fresh context.
type Findings struct {
	Symbols  []FindingSymbol `json:"symbols"`
	Problem  string          `json:"problem"`
	Plan     []string        `json:"plan"`
	RuledOut string          `json:"ruled_out,omitempty"`
}

// FindingSymbol is one symbol that matters, by its file and its name as the symbol tool takes it.
type FindingSymbol struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type findingsTool struct{}

func (findingsTool) ReadOnly() bool { return true }

func (findingsTool) Spec() server.Tool {
	return server.Tool{Name: FindingsTool,
		Description: "Report what you found. tack asks for this; do not call it yourself.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"symbols":{"type":"array","description":"the code to change","items":{"type":"object","properties":{"path":{"type":"string"},"name":{"type":"string"}},"required":["path","name"]}},` +
			`"problem":{"type":"string","description":"what is wrong or wanted"},` +
			`"plan":{"type":"array","items":{"type":"string"},"description":"the edit, in short steps"},` +
			`"ruled_out":{"type":"string"}},` +
			`"required":["symbols","problem","plan"]}`)}
}

func (findingsTool) Run(context.Context, *Workspace, json.RawMessage) (Result, error) {
	return Result{Text: "findings is asked for by tack; go on with the task", IsError: true}, nil
}
