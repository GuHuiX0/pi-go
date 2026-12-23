package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

var readTool = Tool{Name: "read", Description: "Read a file", Parameters: map[string]any{
	"type": "object",
	"properties": map[string]any{
		"path":  map[string]any{"type": "string"},
		"limit": map[string]any{"type": "integer"},
		"edits": map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "properties": map[string]any{"old": map[string]any{"type": "string"}}, "required": []string{"old"},
		}},
	},
	"required": []string{"path"},
}}

func testRequest() TurnRequest {
	return TurnRequest{Model: "m", Tools: []Tool{readTool}, Messages: []Message{
		{Role: RoleUser, Parts: []Part{{Type: PartText, Text: "hi"}}},
	}}
}

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewClient(srv.URL)
}

func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }
}

func done(stop, parts string) string {
	return fmt.Sprintf(`{"type":"done","stop_reason":%q,"message":{"role":"assistant","parts":[%s]},"usage":{"input_tokens":5,"output_tokens":2}}`, stop, parts)
}

const okText = `{"type":"text","text":"ok"}`

func TestTurnStreamsDeltasAndReturnsDone(t *testing.T) {
	c := serve(t, reply(`{"type":"thought","delta":"hm"}
{"type":"text","delta":"o"}

{"type":"ping"}
{"type":"future_line","x":1}
{"type":"text","delta":"k"}
{"type":"done","extra":true,"stop_reason":"tool_calls","message":{"role":"assistant","state":{"sig":"<a>"},"parts":[{"type":"text","text":"ok","extra":1},{"type":"tool_call","id":"c1","name":"read","args":{"path":"a.go","limit":10}}]},"usage":{"input_tokens":5,"output_tokens":2,"cached_tokens":3}}
`))
	var deltas []Delta
	res, err := c.Turn(context.Background(), testRequest(), func(d Delta) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if want := []Delta{{PartThought, "hm"}, {PartText, "o"}, {PartText, "k"}}; !reflect.DeepEqual(deltas, want) {
		t.Errorf("deltas = %v, want %v", deltas, want)
	}
	calls := res.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "c1" || calls[0].Args["path"] != "a.go" {
		t.Errorf("calls = %+v", calls)
	}
	if res.StopReason != StopToolCalls || res.Usage != (Usage{InputTokens: 5, OutputTokens: 2, CachedTokens: 3}) || string(res.Message.State) != `{"sig":"<a>"}` {
		t.Errorf("result = %+v", res)
	}
}

func TestTurnRejectsBrokenResponses(t *testing.T) {
	call := func(fields string) string { return done("tool_calls", `{"type":"tool_call",`+fields+`}`) }
	tests := []struct{ name, body, want string }{
		{"no ending", `{"type":"text","delta":"x"}`, "without a done or error"},
		{"not json", `hello`, "line 1 is not valid JSON"},
		{"not an object", `[1]`, "must be an object, got array"},
		{"no type", `{"delta":"x"}`, "type is missing"},
		{"delta missing", `{"type":"text","text":"x"}`, "delta is missing"},
		{"no usage", `{"type":"done","stop_reason":"stop","message":{"role":"assistant","parts":[` + okText + `]}}`, "usage is missing"},
		{"negative usage", strings.Replace(done("stop", okText), `:5`, `:-5`, 1), "usage.input_tokens must be a whole number"},
		{"wrong case", strings.Replace(done("stop", okText), "stop_reason", "Stop_Reason", 1), "stop_reason is missing"},
		{"bad stop reason", done("end_turn", okText), "stop_reason must be"},
		{"wrong role", strings.Replace(done("stop", okText), `"assistant"`, `"model"`, 1), "message.role must be"},
		{"no parts", done("stop", ``), "message.parts is empty"},
		{"unknown part", done("stop", `{"type":"toolcall"}`), `unknown type "toolcall"`},
		{"text is null", done("stop", `{"type":"text","text":null}`), "message.parts[0].text is missing"},
		{"image from model", done("stop", `{"type":"image","mime_type":"image/png","data":"aGk="}`), "cannot contain image"},
		{"stop with call", strings.Replace(call(`"id":"a","name":"read","args":{"path":"x"}`), "tool_calls", "stop", 1), `stop_reason is "stop" but`},
		{"calls without call", done("tool_calls", okText), "has no tool_call part"},
		{"empty id", call(`"id":"","name":"read","args":{"path":"x"}`), "id must not be empty"},
		{"unknown tool", call(`"id":"a","name":"rm","args":{}`), `"rm" is not one of the tools`},
		{"args as string", call(`"id":"a","name":"read","args":"{}"`), "args must be an object, got a string"},
		{"missing arg", call(`"id":"a","name":"read","args":{}`), "args.path is missing"},
		{"mistyped arg", call(`"id":"a","name":"read","args":{"path":7}`), "args.path must be a string, got a number"},
		{"fractional arg", call(`"id":"a","name":"read","args":{"path":"x","limit":1.5}`), "args.limit must be an integer"},
		{"nested arg", call(`"id":"a","name":"read","args":{"path":"x","edits":[{}]}`), "args.edits[0].old is missing"},
		{"duplicate id", done("tool_calls", strings.Repeat(`{"type":"tool_call","id":"a","name":"read","args":{"path":"x"}},`, 2)+okText), "used by another tool call"},
		{"error without code", `{"type":"error","message":"x"}`, "code is missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := serve(t, reply(tt.body)).Turn(context.Background(), testRequest(), nil)
			var ce *ContractError
			if !errors.As(err, &ce) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want a ContractError containing %q", err, tt.want)
			}
			if !reflect.DeepEqual(res, TurnResult{}) {
				t.Errorf("a rejected turn returned data: %+v", res)
			}
		})
	}
}

func TestTurnListsEveryProblem(t *testing.T) {
	_, err := serve(t, reply(`{"type":"done","message":{"role":"assistant","parts":[{"type":"text"}]}}`)).Turn(context.Background(), testRequest(), nil)
	var ce *ContractError
	if !errors.As(err, &ce) || len(ce.Problems) != 3 {
		t.Fatalf("want stop_reason, usage and text reported together, got %v", err)
	}
}

func TestReportedErrors(t *testing.T) {
	body := `{"type":"error","code":"context_overflow","message":"too long"}`
	for name, status := range map[string]int{"in stream": 200, "http status": 400} {
		t.Run(name, func(t *testing.T) {
			_, err := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				io.WriteString(w, body)
			}).Turn(context.Background(), testRequest(), nil)
			var e *Error
			if !errors.As(err, &e) || e.Code != CodeContextOverflow || e.Message != "too long" {
				t.Fatalf("error = %#v", err)
			}
		})
	}
	_, err := serve(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) }).Turn(context.Background(), testRequest(), nil)
	var ce *ContractError
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("plain HTTP error = %v", err)
	}
}

func hang(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	io.WriteString(w, `{"type":"text","delta":"x"}`+"\n")
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

func TestTurnCancelAndIdleTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, err := serve(t, hang).Turn(ctx, testRequest(), func(Delta) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: error = %v", err)
	}

	c := serve(t, hang)
	c.idle = 50 * time.Millisecond
	if _, err = c.Turn(context.Background(), testRequest(), nil); err == nil || !strings.Contains(err.Error(), "sent nothing for 50ms") {
		t.Errorf("idle: error = %v", err)
	}
}

func TestMessageRoundTrip(t *testing.T) {
	in := `[{"role":"user","parts":[{"type":"text","text":""},{"type":"image","mime_type":"image/png","data":"aGk="}]},` +
		`{"role":"assistant","parts":[{"type":"thought","text":"t"},{"type":"tool_call","id":"a","name":"ls","args":{}}],"state":[1,"x"]},` +
		`{"role":"tool","parts":[{"type":"tool_result","id":"a","output":"","is_error":false}]}]`
	var msgs []Message
	if err := json.Unmarshal([]byte(in), &msgs); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != in {
		t.Errorf("round trip changed the messages:\n got %s\nwant %s", out, in)
	}
}

func TestModels(t *testing.T) {
	models, err := serve(t, reply(`{"models":[{"id":"a","context_window":1000,"thinking":["off","high"],"extra":1}]}`)).Models(context.Background())
	if want := []Model{{ID: "a", ContextWindow: 1000, Thinking: []string{"off", "high"}}}; err != nil || !reflect.DeepEqual(models, want) {
		t.Fatalf("models = %+v, %v", models, err)
	}
	for body, want := range map[string]string{
		`[]`:                      "response must be an object",
		`{"models":[]}`:           "models is empty",
		`{"models":[{"id":"a"}]}`: "models[0].context_window is missing",
		`{"models":[{"id":"a","context_window":0}]}`:                    "must be more than 0",
		`{"models":[{"id":"a","context_window":1,"thinking":["max"]}]}`: "models[0].thinking[0] must be one of",
		`{"models":[{"id":"a","context_window":"1000"}]}`:               "context_window must be a number, got a string",
	} {
		if _, err := serve(t, reply(body)).Models(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", body, err, want)
		}
	}
}

// The document is what server authors copy from, so its examples must pass validation.
func TestDocumentedExamples(t *testing.T) {
	raw, err := os.ReadFile("../../docs/backend-protocol.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := func(lang string) (out []string) {
		doc := strings.ReplaceAll(string(raw), "\r\n", "\n")
		for _, m := range regexp.MustCompile("(?s)```"+lang+"\n(.*?)```").FindAllStringSubmatch(doc, -1) {
			out = append(out, m[1])
		}
		return out
	}
	jsonBlocks, streams := blocks("json"), blocks("jsonl")
	if len(jsonBlocks) != 2 || len(streams) != 4 {
		t.Fatalf("found %d json and %d jsonl examples", len(jsonBlocks), len(streams))
	}
	var req TurnRequest
	dec := json.NewDecoder(strings.NewReader(jsonBlocks[0]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("request example: %v", err)
	}
	if _, err := decodeModels(json.RawMessage(jsonBlocks[1])); err != nil {
		t.Errorf("models example: %v", err)
	}
	for _, body := range streams {
		c := serve(t, reply(body))
		c.checkEnd = true
		_, err := c.Turn(context.Background(), req, nil)
		var reported *Error
		if err != nil && !errors.As(err, &reported) {
			t.Errorf("example %s: %v", body, err)
		}
	}
}

// scriptedServer is a minimal server that follows the contract. mutate can break one reply.
func scriptedServer(t *testing.T, mutate func(reply string) string) string {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", reply(`{"models":[{"id":"m","context_window":1000}]}`))
	mux.HandleFunc("POST /v1/turn", func(w http.ResponseWriter, r *http.Request) {
		var req TurnRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request: %v", err)
		}
		out := ""
		switch {
		case len(req.Messages) == 0:
			out = `{"type":"error","code":"bad_request","message":"no messages"}`
		case len(req.Tools) == 0:
			out = done("stop", `{"type":"text","text":"hello"}`)
		case len(req.Messages) == 1:
			out = strings.Replace(done("tool_calls", `{"type":"tool_call","id":"c1","name":"lookup","args":{"key":"alpha"}}`), `"role"`, `"state":"s1","role"`, 1)
		default:
			result := req.Messages[2].Parts[0]
			if string(req.Messages[1].State) != `"s1"` || result.ID != "c1" {
				t.Errorf("history was not sent back intact: %+v", req.Messages)
			}
			out = done("stop", `{"type":"text","text":"It is `+result.Output+`"}`)
		}
		io.WriteString(w, mutate(out)+"\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(string) string
		want   string // Statuses of the five checks, by first letter.
	}{
		{"good server", func(s string) string { return s }, "PPPPP"},
		{"two endings", func(s string) string { return s + "\n" + s }, "PFFUF"},
		{"args as string", func(s string) string { return strings.Replace(s, `{"key":"alpha"}`, `"{}"`, 1) }, "PPFUP"},
		{"never calls tools", func(s string) string {
			if strings.Contains(s, "tool_call") {
				return done("stop", okText)
			}
			return s
		}, "PPUUP"},
		{"ignores tool output", func(s string) string { return strings.Replace(s, checkSecret, "unknown", 1) }, "PPPUP"},
		{"accepts empty messages", func(s string) string {
			if strings.Contains(s, "bad_request") {
				return done("stop", okText)
			}
			return s
		}, "PPPPF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			ok := Check(context.Background(), scriptedServer(t, tt.mutate), CheckOptions{
				Report: func(res CheckResult) { got += string(res.Status[0]); t.Log(res) },
			})
			if got != tt.want || ok != (tt.want == "PPPPP") {
				t.Errorf("Check = %v %q, want %q", ok, got, tt.want)
			}
		})
	}
}
