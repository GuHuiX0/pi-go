// Package backend defines the contract between pi and the local model server.
//
// The server owns everything about the model: prompting, parsing, tool-call repair and
// retries. pi sends a TurnRequest and gets back one complete, validated TurnResult.
// docs/backend-protocol.md is the same contract written for whoever builds the server.
package backend

import (
	"context"
	"encoding/json"
	"fmt"
)

// Backend is all the agent needs to know about the model side.
type Backend interface {
	Models(ctx context.Context) ([]Model, error)
	// Turn runs one model turn. onDelta may be nil; deltas are for display only, and
	// nothing may be saved or executed until Turn returns without an error.
	Turn(ctx context.Context, req TurnRequest, onDelta func(Delta)) (TurnResult, error)
}

// Model is one entry of GET /v1/models.
type Model struct {
	ID            string   `json:"id"`
	Description   string   `json:"description,omitempty"`
	ContextWindow int      `json:"context_window"`
	Thinking      []string `json:"thinking,omitempty"` // Subset of ThinkingLevels; empty if unsupported.
}

// ThinkingLevels lists every level the contract allows, weakest first.
var ThinkingLevels = []string{"off", "minimal", "low", "medium", "high"}

// TurnRequest is the body of POST /v1/turn. Messages is always the full active history.
type TurnRequest struct {
	Model    string    `json:"model"`
	Thinking string    `json:"thinking,omitempty"`
	System   string    `json:"system,omitempty"`
	Tools    []Tool    `json:"tools,omitempty"`
	Messages []Message `json:"messages"`
}

// Tool declares a function the model may call. Parameters is a JSON Schema object.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Message is one entry of the conversation.
type Message struct {
	Role  string `json:"role"`
	Parts []Part `json:"parts"`
	// State is an opaque value the server may attach to an assistant message. pi stores it
	// and sends it back unread.
	State json.RawMessage `json:"state,omitempty"`
}

const (
	PartText       = "text"
	PartThought    = "thought"
	PartImage      = "image"
	PartToolCall   = "tool_call"
	PartToolResult = "tool_result"
)

// Part is one piece of a Message. Type decides which of the other fields apply.
type Part struct {
	Type string

	Text string // text, thought

	MimeType string // image
	Data     []byte // image; base64 on the wire

	ID   string         // tool_call, tool_result
	Name string         // tool_call
	Args map[string]any // tool_call

	Output  string // tool_result
	IsError bool   // tool_result
}

// MarshalJSON writes exactly the fields that belong to p.Type, including empty ones, so the
// server never has to guess whether a field was left out.
func (p Part) MarshalJSON() ([]byte, error) {
	switch p.Type {
	case PartText, PartThought:
		return json.Marshal(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{p.Type, p.Text})
	case PartImage:
		return json.Marshal(struct {
			Type     string `json:"type"`
			MimeType string `json:"mime_type"`
			Data     []byte `json:"data"`
		}{p.Type, p.MimeType, p.Data})
	case PartToolCall:
		args := p.Args
		if args == nil {
			args = map[string]any{}
		}
		return json.Marshal(struct {
			Type string         `json:"type"`
			ID   string         `json:"id"`
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		}{p.Type, p.ID, p.Name, args})
	case PartToolResult:
		return json.Marshal(struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Output  string `json:"output"`
			IsError bool   `json:"is_error"`
		}{p.Type, p.ID, p.Output, p.IsError})
	}
	return nil, fmt.Errorf("unknown message part type %q", p.Type)
}

// UnmarshalJSON is strict: a missing, renamed or mistyped field is an error.
func (p *Part) UnmarshalJSON(raw []byte) error {
	var probs problems
	*p = decodePart(raw, "part", &probs)
	return probs.err()
}

// Delta is a live fragment of the answer. Type is PartText or PartThought.
type Delta struct {
	Type string
	Text string
}

const (
	StopDone      = "stop"
	StopToolCalls = "tool_calls"
	StopLength    = "length"
)

// Usage counts tokens for one turn. InputTokens includes CachedTokens. OutputTokens
// excludes ThoughtTokens.
type Usage struct {
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	ThoughtTokens int `json:"thought_tokens,omitempty"`
	CachedTokens  int `json:"cached_tokens,omitempty"`
}

// TurnResult is the content of a done line.
type TurnResult struct {
	StopReason string
	Message    Message
	Usage      Usage
}

// ToolCalls returns the tool_call parts in order.
func (r TurnResult) ToolCalls() []Part {
	var calls []Part
	for _, p := range r.Message.Parts {
		if p.Type == PartToolCall {
			calls = append(calls, p)
		}
	}
	return calls
}

// CodeContextOverflow is the one error code pi reacts to: it compacts the history and
// retries. Every other code is shown to the user.
const CodeContextOverflow = "context_overflow"

// Error is a failure the server reported in the agreed form.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("%s (%s)", e.Message, e.Code) }
