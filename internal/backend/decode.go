package backend

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// ContractError means the server answered, but not in the agreed structure. It lists every
// problem found so they can be fixed in one pass.
type ContractError struct {
	Problems []string
}

func (e *ContractError) Error() string {
	return "model server broke the response contract: " + strings.Join(e.Problems, "; ")
}

func contractErrorf(format string, args ...any) error {
	return &ContractError{Problems: []string{fmt.Sprintf(format, args...)}}
}

type problems []string

func (p *problems) addf(format string, args ...any) { *p = append(*p, fmt.Sprintf(format, args...)) }

func (p problems) err() error {
	if len(p) == 0 {
		return nil
	}
	return &ContractError{Problems: p}
}

// object reads named fields from a JSON object. encoding/json alone would accept missing
// fields and different letter case, which is exactly what the contract must catch.
type object struct {
	path   string
	fields map[string]json.RawMessage
	probs  *problems
}

func readObject(raw json.RawMessage, path string, probs *problems) (object, bool) {
	o := object{path: path, probs: probs}
	if kind := jsonKind(raw); kind != "object" {
		probs.addf("%s must be an object, got %s", path, kind)
		return o, false
	}
	if err := json.Unmarshal(raw, &o.fields); err != nil {
		probs.addf("%s is not valid JSON: %v", path, err)
		return o, false
	}
	return o, true
}

func (o object) name(key string) string {
	if o.path == "" {
		return key
	}
	return o.path + "." + key
}

// raw returns the field if present with the wanted JSON kind. null counts as missing.
func (o object) raw(key, kind string, required bool) (json.RawMessage, bool) {
	v, ok := o.fields[key]
	if !ok || jsonKind(v) == "null" {
		if required {
			o.probs.addf("%s is missing", o.name(key))
		}
		return nil, false
	}
	if got := jsonKind(v); got != kind {
		o.probs.addf("%s must be %s, got %s", o.name(key), article(kind), article(got))
		return nil, false
	}
	return v, true
}

func (o object) str(key string, required bool) string {
	var s string
	if v, ok := o.raw(key, "string", required); ok {
		if err := json.Unmarshal(v, &s); err != nil {
			o.probs.addf("%s is not a valid string: %v", o.name(key), err)
		}
	}
	return s
}

// id is a required string that must not be empty.
func (o object) id(key string) string {
	before := len(*o.probs)
	s := o.str(key, true)
	if s == "" && len(*o.probs) == before {
		o.probs.addf("%s must not be empty", o.name(key))
	}
	return s
}

func (o object) count(key string, required bool) int {
	v, ok := o.raw(key, "number", required)
	if !ok {
		return 0
	}
	var n int
	if err := json.Unmarshal(v, &n); err != nil || n < 0 {
		o.probs.addf("%s must be a whole number of 0 or more, got %s", o.name(key), v)
		return 0
	}
	return n
}

func (o object) list(key string, required bool) ([]json.RawMessage, bool) {
	v, ok := o.raw(key, "array", required)
	if !ok {
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(v, &items); err != nil {
		o.probs.addf("%s is not a valid array: %v", o.name(key), err)
		return nil, false
	}
	return items, true
}

func jsonKind(raw json.RawMessage) string {
	s := strings.TrimLeft(string(raw[:min(len(raw), 64)]), " \t\r\n")
	if s == "" {
		return "nothing"
	}
	switch s[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	}
	return "number"
}

func article(kind string) string {
	switch kind {
	case "object", "array", "integer":
		return "an " + kind
	case "null", "nothing":
		return kind
	}
	return "a " + kind
}

func decodePart(raw json.RawMessage, path string, probs *problems) Part {
	o, ok := readObject(raw, path, probs)
	if !ok {
		return Part{}
	}
	p := Part{Type: o.id("type")}
	switch p.Type {
	case "": // Already reported.
	case PartText, PartThought:
		p.Text = o.str("text", true)
	case PartImage:
		p.MimeType = o.id("mime_type")
		data, err := base64.StdEncoding.DecodeString(o.id("data"))
		if err != nil {
			probs.addf("%s is not valid base64", o.name("data"))
		}
		p.Data = data
	case PartToolCall:
		p.ID, p.Name = o.id("id"), o.id("name")
		if v, ok := o.raw("args", "object", true); ok {
			if err := json.Unmarshal(v, &p.Args); err != nil {
				probs.addf("%s is not valid JSON: %v", o.name("args"), err)
			}
		}
	case PartToolResult:
		p.ID, p.Output = o.id("id"), o.str("output", true)
		if v, ok := o.raw("is_error", "boolean", false); ok {
			p.IsError = strings.TrimSpace(string(v)) == "true"
		}
	default:
		probs.addf("%s has unknown type %q", path, p.Type)
	}
	return p
}

// decodeDone checks a done line against the contract and against the request it answers.
func decodeDone(o object, req TurnRequest) (TurnResult, error) {
	res := TurnResult{StopReason: o.id("stop_reason")}

	if raw, ok := o.raw("usage", "object", true); ok {
		if u, ok := readObject(raw, "usage", o.probs); ok {
			res.Usage = Usage{
				InputTokens:   u.count("input_tokens", true),
				OutputTokens:  u.count("output_tokens", true),
				ThoughtTokens: u.count("thought_tokens", false),
				CachedTokens:  u.count("cached_tokens", false),
			}
		}
	}

	calls := 0
	if raw, ok := o.raw("message", "object", true); ok {
		m, _ := readObject(raw, "message", o.probs)
		res.Message.Role = m.id("role")
		if role := res.Message.Role; role != "" && role != RoleAssistant {
			o.probs.addf("message.role must be %q, got %q", RoleAssistant, role)
		}
		if state := m.fields["state"]; len(state) > 0 && jsonKind(state) != "null" {
			res.Message.State = state
		}
		parts, ok := m.list("parts", true)
		if ok && len(parts) == 0 {
			o.probs.addf("message.parts is empty; send an error line when the model produced nothing")
		}
		seen := map[string]bool{}
		for i, rawPart := range parts {
			path := fmt.Sprintf("message.parts[%d]", i)
			p := decodePart(rawPart, path, o.probs)
			res.Message.Parts = append(res.Message.Parts, p)
			switch p.Type {
			case PartToolCall:
				calls++
				if p.ID != "" && seen[p.ID] {
					o.probs.addf("%s.id %q is used by another tool call", path, p.ID)
				}
				seen[p.ID] = true
				checkCall(p, path, req.Tools, o.probs)
			case PartImage, PartToolResult:
				o.probs.addf("%s: an assistant message cannot contain %s", path, p.Type)
			}
		}
	}

	switch res.StopReason {
	case "": // Already reported.
	case StopToolCalls:
		if calls == 0 {
			o.probs.addf("stop_reason is %q but message has no tool_call part", StopToolCalls)
		}
	case StopDone, StopLength:
		if calls > 0 {
			o.probs.addf("stop_reason is %q but message contains a tool_call; use %q", res.StopReason, StopToolCalls)
		}
	default:
		o.probs.addf("stop_reason must be %q, %q or %q, got %q", StopDone, StopToolCalls, StopLength, res.StopReason)
	}
	if err := o.probs.err(); err != nil {
		return TurnResult{}, err
	}
	return res, nil
}

func checkCall(call Part, path string, tools []Tool, probs *problems) {
	if call.Name == "" {
		return
	}
	i := slices.IndexFunc(tools, func(t Tool) bool { return t.Name == call.Name })
	if i < 0 {
		probs.addf("%s.name %q is not one of the tools in the request", path, call.Name)
		return
	}
	if call.Args == nil {
		return
	}
	// Go callers write schemas with []string and friends. Compare in plain JSON form.
	var schema map[string]any
	raw, err := json.Marshal(tools[i].Parameters)
	if err != nil || json.Unmarshal(raw, &schema) != nil {
		return
	}
	checkSchema(call.Args, schema, path+".args", probs)
}

// checkSchema covers the JSON Schema keywords pi's tools use: type, properties, required,
// items and enum. Other keywords are left to the tool itself.
func checkSchema(v any, schema map[string]any, path string, probs *problems) {
	if want, ok := schema["type"].(string); ok && !hasType(v, want) {
		probs.addf("%s must be %s, got %s", path, article(want), article(valueKind(v)))
		return
	}
	if enum, ok := schema["enum"].([]any); ok {
		if !slices.ContainsFunc(enum, func(e any) bool { return fmt.Sprint(e) == fmt.Sprint(v) }) {
			probs.addf("%s must be one of %v, got %v", path, enum, v)
		}
	}
	switch v := v.(type) {
	case map[string]any:
		required, _ := schema["required"].([]any)
		for _, key := range required {
			if name, _ := key.(string); v[name] == nil {
				probs.addf("%s.%s is missing", path, name)
			}
		}
		props, _ := schema["properties"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(v)) {
			// null for an optional argument means "not given", as it does to the tools.
			if prop, ok := props[name].(map[string]any); ok && v[name] != nil {
				checkSchema(v[name], prop, path+"."+name, probs)
			}
		}
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, item := range v {
				checkSchema(item, items, fmt.Sprintf("%s[%d]", path, i), probs)
			}
		}
	}
}

func hasType(v any, want string) bool {
	if want == "integer" {
		f, ok := v.(float64)
		return ok && f == math.Trunc(f)
	}
	return valueKind(v) == want
}

func valueKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case []any:
		return "array"
	}
	return "object"
}

func decodeModels(raw json.RawMessage) ([]Model, error) {
	var probs problems
	o, ok := readObject(raw, "response", &probs)
	if !ok {
		return nil, probs.err()
	}
	o.path = ""
	items, ok := o.list("models", true)
	if ok && len(items) == 0 {
		probs.addf("models is empty")
	}
	var out []Model
	for i, item := range items {
		m, ok := readObject(item, fmt.Sprintf("models[%d]", i), &probs)
		if !ok {
			continue
		}
		model := Model{ID: m.id("id"), Description: m.str("description", false), ContextWindow: m.count("context_window", true)}
		if _, given := m.fields["context_window"]; given && model.ContextWindow == 0 {
			probs.addf("%s must be more than 0", m.name("context_window"))
		}
		levels, _ := m.list("thinking", false)
		for j, rawLevel := range levels {
			var level string
			if json.Unmarshal(rawLevel, &level) != nil || !slices.Contains(ThinkingLevels, level) {
				probs.addf("%s[%d] must be one of %s, got %s", m.name("thinking"), j, strings.Join(ThinkingLevels, ", "), rawLevel)
				continue
			}
			model.Thinking = append(model.Thinking, level)
		}
		out = append(out, model)
	}
	if err := probs.err(); err != nil {
		return nil, err
	}
	return out, nil
}
