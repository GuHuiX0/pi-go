package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// CheckStatus is the outcome of one check.
type CheckStatus string

const (
	CheckPass CheckStatus = "PASS"
	CheckFail CheckStatus = "FAIL"
	// CheckUnsure means the response was well formed but did not exercise what the check
	// is for, usually because of what the model chose to say.
	CheckUnsure CheckStatus = "UNSURE"
)

// CheckResult reports one check.
type CheckResult struct {
	Name     string
	Status   CheckStatus
	Problems []string
}

// CheckOptions configures Check.
type CheckOptions struct {
	Model  string                // Defaults to the first one the server lists.
	Trace  func(line []byte)     // Optional; receives every raw response line.
	Report func(res CheckResult) // Called as each check finishes.
}

const checkSecret = "4217"

var checkTool = Tool{
	Name:        "lookup",
	Description: "Look up the number stored under a key.",
	Parameters: map[string]any{
		"type":       "object",
		"properties": map[string]any{"key": map[string]any{"type": "string", "description": "Key to look up"}},
		"required":   []string{"key"},
	},
}

// Check runs a real server through every kind of exchange pi needs, one at a time, and
// reports whether all of them passed. It makes three model calls.
func Check(ctx context.Context, baseURL string, opts CheckOptions) bool {
	c := NewClient(baseURL)
	c.trace, c.checkEnd = opts.Trace, true

	allPassed := true
	report := func(name string, status CheckStatus, problems ...string) {
		allPassed = allPassed && status == CheckPass
		opts.Report(CheckResult{Name: name, Status: status, Problems: problems})
	}
	fail := func(name string, err error) {
		var ce *ContractError
		if errors.As(err, &ce) {
			report(name, CheckFail, ce.Problems...)
			return
		}
		report(name, CheckFail, err.Error())
	}

	model := opts.Model
	models, err := c.Models(ctx)
	switch {
	case err != nil:
		fail("model list", err)
	case model == "":
		model = models[0].ID
		report("model list", CheckPass)
	default:
		listed := false
		for _, m := range models {
			listed = listed || m.ID == model
		}
		if listed {
			report("model list", CheckPass)
		} else {
			report("model list", CheckFail, fmt.Sprintf("models does not include %q", model))
		}
	}
	if model == "" {
		report("turns", CheckUnsure, "no model to test with; fix the model list or name a model")
		return false
	}

	user := func(text string) Message {
		return Message{Role: RoleUser, Parts: []Part{{Type: PartText, Text: text}}}
	}

	req := TurnRequest{Model: model, System: "Answer briefly.", Messages: []Message{user("Reply with the word hello.")}}
	if res, err := c.Turn(ctx, req, nil); err != nil {
		fail("text answer", err)
	} else if res.StopReason != StopDone {
		report("text answer", CheckUnsure, fmt.Sprintf("stop_reason was %q, expected %q for a one-word answer", res.StopReason, StopDone))
	} else {
		report("text answer", CheckPass)
	}

	req = TurnRequest{
		Model: model, System: "Use the lookup tool to answer.", Tools: []Tool{checkTool},
		Messages: []Message{user(`Call the lookup tool with the key "alpha", then tell me the number it returns.`)},
	}
	res, err := c.Turn(ctx, req, nil)
	calls := res.ToolCalls()
	switch {
	case err != nil:
		fail("tool call", err)
	case len(calls) == 0:
		report("tool call", CheckUnsure, "the model answered without calling the tool; check that tools reach your model, then run again")
	default:
		report("tool call", CheckPass)
	}

	if len(calls) == 0 {
		report("tool result", CheckUnsure, "needs a tool call first")
	} else {
		results := Message{Role: RoleTool}
		for _, call := range calls {
			results.Parts = append(results.Parts, Part{Type: PartToolResult, ID: call.ID, Output: checkSecret})
		}
		req.Messages = append(req.Messages, res.Message, results)
		if res, err := c.Turn(ctx, req, nil); err != nil {
			fail("tool result", err)
		} else if !strings.Contains(messageText(res.Message), checkSecret) {
			report("tool result", CheckUnsure, "the answer did not mention the tool's output; check that tool_result parts reach your model")
		} else {
			report("tool result", CheckPass)
		}
	}

	var reported *Error
	_, err = c.Turn(ctx, TurnRequest{Model: model}, nil)
	switch {
	case err == nil:
		report("error format", CheckFail, "a request with empty messages must return an error, got done")
	case errors.As(err, &reported):
		report("error format", CheckPass)
	default:
		fail("error format", err)
	}
	return allPassed
}

func messageText(m Message) string {
	var sb strings.Builder
	for _, p := range m.Parts {
		if p.Type == PartText {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}
