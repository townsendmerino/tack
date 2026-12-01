package server

import (
	"errors"
	"fmt"
	"slices"

	"github.com/townsendmerino/tack/internal/proto"
)

// Conversation builds requests that keep the message-structure rules by construction (DESIGN §6.3), and grows only at
// its tail so the server's cached prefix stays valid (DESIGN §7.2):
//
//   - assistant blocks are kept exactly as the server returned them, thinking and signatures included;
//   - Thinking is fixed when a turn begins and cannot change until the next turn;
//   - after a response with tool calls, the next user message must answer every call, results first;
//     CancelPending answers whatever is still open with error results (denial, cancel, halt, budget, unknown).
//
// It is not safe for concurrent use.
type Conversation struct {
	Model     string
	System    string
	Tools     []Tool
	MaxTokens int
	// Sampling is sent with every request; its nil fields leave the server's defaults.
	Sampling Sampling
	// ToolChoice is sent with every request: "" (the server's default, auto), "any" or "none".
	ToolChoice string

	msgs     []Message
	thinking bool
	inTurn   bool
	pending  []string // tool_use ids of the last response, awaiting results
}

// ToolResult is one answered tool call.
type ToolResult struct {
	ID      string
	Result  string
	IsError bool
}

// BeginTurn starts a turn with the user's text and fixes its thinking setting.
func (c *Conversation) BeginTurn(text string, thinking bool) error {
	if c.inTurn {
		return errors.New("conversation: a turn is already open")
	}
	if len(c.pending) > 0 {
		return fmt.Errorf("conversation: %d tool calls are unanswered", len(c.pending))
	}
	c.inTurn, c.thinking = true, thinking
	if n := len(c.msgs); n > 0 && c.msgs[n-1].Role == User {
		// The last turn ended without the model answering its tool results (a budget trip or a cancel): the new text
		// joins that message, after the results, so roles still alternate.
		c.msgs[n-1].Content = append(c.msgs[n-1].Content, TextBlock(text))
		return nil
	}
	c.msgs = append(c.msgs, Message{Role: User, Content: []Block{TextBlock(text)}})
	return nil
}

// AddResponse appends the model's response as received and records its tool calls as pending.
func (c *Conversation) AddResponse(content []proto.ModelBlock) error {
	if !c.inTurn {
		return errors.New("conversation: no open turn")
	}
	if len(c.pending) > 0 || c.last().Role != User {
		return errors.New("conversation: a response must follow a user message")
	}
	m := Message{Role: Assistant}
	for _, b := range content {
		m.Content = append(m.Content, Block{ModelBlock: b})
		if b.Type == "tool_use" {
			c.pending = append(c.pending, b.ID)
		}
	}
	if len(m.Content) == 0 {
		// An empty response still takes its place in the alternation; an empty text block keeps it valid.
		m.Content = []Block{TextBlock("")}
	}
	c.msgs = append(c.msgs, m)
	return nil
}

// Pending is the tool calls awaiting results, in call order.
func (c *Conversation) Pending() []string { return append([]string(nil), c.pending...) }

// AnswerTools appends the user message that answers the pending tool calls: the results, in call order, then any
// text (steering or context updates). Every pending call must have exactly one result.
func (c *Conversation) AnswerTools(results []ToolResult, text ...string) error {
	if len(c.pending) == 0 {
		return errors.New("conversation: no tool calls are pending")
	}
	byID := map[string]ToolResult{}
	for _, r := range results {
		if _, dup := byID[r.ID]; dup {
			return fmt.Errorf("conversation: two results for %q", r.ID)
		}
		byID[r.ID] = r
	}
	m := Message{Role: User}
	for _, id := range c.pending {
		r, ok := byID[id]
		if !ok {
			return fmt.Errorf("conversation: tool call %q has no result", id)
		}
		m.Content = append(m.Content, ToolResultBlock(id, r.Result, r.IsError))
		delete(byID, id)
	}
	for id := range byID {
		return fmt.Errorf("conversation: result for %q, which is not pending", id)
	}
	for _, t := range text {
		m.Content = append(m.Content, TextBlock(t))
	}
	c.msgs = append(c.msgs, m)
	c.pending = nil
	return nil
}

// CancelPending answers every pending call with an error result saying why it was not run, and returns the ids it
// answered.
func (c *Conversation) CancelPending(why string) ([]string, error) {
	ids := c.Pending()
	if len(ids) == 0 {
		return nil, nil
	}
	rs := make([]ToolResult, len(ids))
	for i, id := range ids {
		rs[i] = ToolResult{ID: id, Result: "error: not run: " + why, IsError: true}
	}
	return ids, c.AnswerTools(rs)
}

// Nudge adds text to the message the next request ends with, which must be the user's: a request the server refused
// is sent again with it. It adds to the tail only, so the cached prefix holds.
func (c *Conversation) Nudge(text string) error {
	if !c.inTurn || len(c.pending) > 0 || c.last().Role != User {
		return errors.New("conversation: a nudge must follow a user message, in a turn")
	}
	c.msgs[len(c.msgs)-1].Content = append(c.msgs[len(c.msgs)-1].Content, TextBlock(text))
	return nil
}

// EndsWithAnswer reports whether the last message is the user message that answered the last response's tool calls,
// with nothing pending: where AddToAnswer may add.
func (c *Conversation) EndsWithAnswer() bool {
	return len(c.msgs) > 0 && c.last().Role == User && len(c.pending) == 0 &&
		slices.ContainsFunc(c.last().Content, func(b Block) bool { return b.Type == "tool_result" })
}

// AddToAnswer appends text to the user message that answered the last response's tool calls, after its results: steering
// recorded apart from the answer (loop.Rebuild). It is an error unless the conversation's last message is such an answer.
func (c *Conversation) AddToAnswer(text string) error {
	if !c.EndsWithAnswer() {
		return errors.New("conversation: steering must follow a tool answer")
	}
	c.msgs[len(c.msgs)-1].Content = append(c.msgs[len(c.msgs)-1].Content, TextBlock(text))
	return nil
}

// DropFromAnswer removes the last n text blocks AddToAnswer appended, when the request they joined is not sent after all.
// It is an error unless the answer ends with n text blocks.
func (c *Conversation) DropFromAnswer(n int) error {
	if !c.EndsWithAnswer() {
		return errors.New("conversation: no tool answer to take steering back from")
	}
	m := &c.msgs[len(c.msgs)-1]
	if n > len(m.Content) {
		return errors.New("conversation: the answer holds less steering than is taken back")
	}
	for _, b := range m.Content[len(m.Content)-n:] {
		if b.Type != "text" {
			return errors.New("conversation: the answer does not end with that steering")
		}
	}
	m.Content = m.Content[:len(m.Content)-n]
	return nil
}

// EndTurn closes the turn. Calls still pending are an error: they must be answered first.
func (c *Conversation) EndTurn() error {
	if len(c.pending) > 0 {
		return fmt.Errorf("conversation: %d tool calls are unanswered", len(c.pending))
	}
	c.inTurn = false
	return nil
}

// Request is the next request: the stable prefix, then every message so far.
func (c *Conversation) Request() Request {
	return Request{Model: c.Model, System: c.System, Tools: c.Tools, MaxTokens: c.MaxTokens, Thinking: c.thinking,
		Temperature: c.Sampling.Temperature, TopP: c.Sampling.TopP, TopK: c.Sampling.TopK, ToolChoice: c.ToolChoice,
		Messages: append([]Message(nil), c.msgs...)}
}

// Messages is the conversation so far.
func (c *Conversation) Messages() []Message { return append([]Message(nil), c.msgs...) }

func (c *Conversation) last() Message {
	if len(c.msgs) == 0 {
		return Message{}
	}
	return c.msgs[len(c.msgs)-1]
}

// Sampling is a model's sampling settings; a nil field leaves the server's default.
type Sampling struct {
	Temperature *float64
	TopP        *float64
	TopK        *int
}

// ReplaceResult replaces the text of the tool_result that answers id, keeping its error flag, and says whether one did.
// It rewrites an earlier message, so the next request no longer shares that message's prefix with the server's cache:
// only a compaction may call it (loop.Config.MaskObservations).
func (c *Conversation) ReplaceResult(id, text string) bool {
	for i := range c.msgs {
		for j := range c.msgs[i].Content {
			if b := &c.msgs[i].Content[j]; b.Type == "tool_result" && b.ToolUseID == id {
				b.Result = text
				return true
			}
		}
	}
	return false
}

// Summarize replaces the messages before msgs[keep] with one user message, text: a summarizing compaction (DESIGN
// §7.6). msgs[keep] must be an assistant message, so the roles still alternate, and every tool call kept keeps its
// result. Like ReplaceResult it rewrites the history, so only a compaction may call it.
func (c *Conversation) Summarize(keep int, text string) error {
	switch {
	case keep <= 0 || keep >= len(c.msgs):
		return fmt.Errorf("server: summarize keeps from message %d of %d", keep, len(c.msgs))
	case c.msgs[keep].Role != Assistant:
		return fmt.Errorf("server: summarize keeps from message %d, a %s message, not the assistant's", keep, c.msgs[keep].Role)
	}
	c.msgs = append([]Message{{Role: User, Content: []Block{TextBlock(text)}}}, c.msgs[keep:]...)
	return nil
}
