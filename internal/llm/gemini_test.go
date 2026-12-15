package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/genai"
)

func TestCollectAndThoughtSignaturePreservation(t *testing.T) {
	sig := []byte("encrypted-thought-signature")
	mockStream := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			chunks := []*genai.GenerateContentResponse{
				{
					Candidates: []*genai.Candidate{{
						Content: &genai.Content{
							Role:  genai.RoleModel,
							Parts: []*genai.Part{{Thought: true, Text: "Step 1. "}},
						},
					}},
				},
				{
					Candidates: []*genai.Candidate{{
						Content: &genai.Content{
							Role:  genai.RoleModel,
							Parts: []*genai.Part{{Text: "Hello "}},
						},
					}},
				},
				{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{
								{Text: "world!"},
								{
									FunctionCall:     &genai.FunctionCall{ID: "fc_1", Name: "read", Args: map[string]any{"path": "main.go"}},
									ThoughtSignature: sig,
								},
							},
						},
					}},
					UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
						PromptTokenCount:     100,
						CandidatesTokenCount: 25,
						ThoughtsTokenCount:   10,
						TotalTokenCount:      135,
					},
				},
			}
			for _, c := range chunks {
				if !yield(c, nil) {
					return
				}
			}
		}
	}

	var gotText, gotThought strings.Builder
	res, err := Collect(context.Background(), mockStream, "gemini-3-pro-preview", nil, nil, StreamCallbacks{
		OnText:    func(d string) { gotText.WriteString(d) },
		OnThought: func(d string) { gotThought.WriteString(d) },
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	if gotText.String() != "Hello world!" || ContentText(res.Content) != "Hello world!" {
		t.Fatalf("unexpected text: streamed=%q content=%q", gotText.String(), ContentText(res.Content))
	}
	if gotThought.String() != "Step 1. " || ContentThoughts(res.Content) != "Step 1. " {
		t.Fatalf("unexpected thought: streamed=%q content=%q", gotThought.String(), ContentThoughts(res.Content))
	}
	if res.Usage == nil || res.Usage.TotalTokens != 135 || res.Usage.ThoughtTokens != 10 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}

	// Verify JSON round-trip and PrepareContentsForAPI preserve ThoughtSignature while stripping unsigned thought text.
	raw, err := json.Marshal(res.Content)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var decoded genai.Content
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	prepared := PrepareContentsForAPI([]*genai.Content{
		UserContent("hi"),
		UserContent("check main.go"), // adjacent user turns should merge
		&decoded,
		genai.NewContentFromParts([]*genai.Part{
			NewFunctionResponsePart(&genai.FunctionCall{ID: "fc_1", Name: "read"}, "package main", nil),
		}, genai.RoleUser),
	})
	if len(prepared) != 3 {
		t.Fatalf("expected 3 turns (merged user, model, tool response), got %d", len(prepared))
	}
	modelParts := prepared[1].Parts
	foundSig := false
	for _, p := range modelParts {
		if p.Thought && len(p.ThoughtSignature) == 0 {
			t.Fatalf("expected unsigned thought part to be stripped")
		}
		if p.FunctionCall != nil && string(p.ThoughtSignature) == string(sig) && p.FunctionCall.ID == "fc_1" {
			foundSig = true
		}
	}
	if !foundSig {
		t.Fatalf("ThoughtSignature was not preserved on FunctionCall part: %+v", modelParts)
	}
}

func TestBuildThinkingConfig(t *testing.T) {
	tc25 := BuildThinkingConfig("gemini-2.5-pro", ThinkingMedium)
	if tc25 == nil || tc25.ThinkingBudget == nil || *tc25.ThinkingBudget != 8192 || !tc25.IncludeThoughts {
		t.Fatalf("unexpected 2.5-pro thinking config: %+v", tc25)
	}
	tc3 := BuildThinkingConfig("gemini-3-pro-preview", ThinkingHigh)
	if tc3 == nil || tc3.ThinkingLevel != genai.ThinkingLevelHigh || !tc3.IncludeThoughts {
		t.Fatalf("unexpected 3-pro thinking config: %+v", tc3)
	}
}

func TestPrepareContentsForAPIRepairsUnansweredCalls(t *testing.T) {
	c1 := &genai.FunctionCall{ID: "fc_1", Name: "read", Args: map[string]any{"path": "a.go"}}
	c2 := &genai.FunctionCall{ID: "fc_2", Name: "edit", Args: map[string]any{"path": "b.go"}}

	// 1. Crashed session: model emitted 2 calls, only fc_1 got a response, then user sent a new prompt.
	prepared := PrepareContentsForAPI([]*genai.Content{
		UserContent("do work"),
		{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: c1}, {FunctionCall: c2}}},
		genai.NewContentFromParts([]*genai.Part{NewFunctionResponsePart(c1, "ok", nil)}, genai.RoleUser),
		UserContent("resume"),
	})
	if len(prepared) != 3 {
		t.Fatalf("expected 3 turns, got %d", len(prepared))
	}
	resps := ContentFunctionResponses(prepared[2])
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses after repair, got %d", len(resps))
	}
	if resps[0].ID != "fc_1" || resps[1].ID != "fc_2" {
		t.Fatalf("unexpected response IDs: %q, %q", resps[0].ID, resps[1].ID)
	}
	txt2, isErr2 := FunctionResponseText(resps[1])
	if !isErr2 || txt2 != "interrupted" {
		t.Fatalf("expected synthesized interrupted error for fc_2, got isErr=%v text=%q", isErr2, txt2)
	}
	if ContentText(prepared[2]) != "resume" {
		t.Fatalf("expected trailing user text preserved, got %q", ContentText(prepared[2]))
	}

	// 2. Trailing model turn with unanswered call at end of history gets a synthetic user turn.
	trailing := PrepareContentsForAPI([]*genai.Content{
		UserContent("start"),
		{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: c1}}},
	})
	if len(trailing) != 3 || trailing[2].Role != genai.RoleUser {
		t.Fatalf("expected synthetic user response turn at end, got %d turns", len(trailing))
	}
	trailingResps := ContentFunctionResponses(trailing[2])
	if len(trailingResps) != 1 || trailingResps[0].ID != "fc_1" {
		t.Fatalf("unexpected trailing synthetic responses: %+v", trailingResps)
	}
}

func TestUsageContextTokensExcludesThinking(t *testing.T) {
	u := Usage{
		InputTokens:   50_000,
		OutputTokens:  1_200,
		ThoughtTokens: 24_000,
		TotalTokens:   75_200,
	}
	if got := u.ContextTokens(); got != 51_200 {
		t.Fatalf("ContextTokens() = %d, want 51200 (input + output without thought tokens)", got)
	}
	// Fallback when only TotalTokens/ThoughtTokens are populated.
	onlyTotal := Usage{ThoughtTokens: 200, TotalTokens: 1_000}
	if got := onlyTotal.ContextTokens(); got != 800 {
		t.Fatalf("fallback ContextTokens() = %d, want 800", got)
	}
}

func TestCollectSignedPartCoalescingAndDeepClone(t *testing.T) {
	sigA := []byte("SIG_A")
	sigB := []byte("SIG_B")
	origArgs := map[string]any{"path": "a.go", "nested": map[string]any{"k": "v"}}

	mockStream := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			chunks := []*genai.GenerateContentResponse{
				{Candidates: []*genai.Candidate{{Content: &genai.Content{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{Text: "part1-a"}},
				}}}},
				{Candidates: []*genai.Candidate{{Content: &genai.Content{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{Text: "part1-b", ThoughtSignature: sigA}},
				}}}},
				{Candidates: []*genai.Candidate{{Content: &genai.Content{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{Text: "part2", ThoughtSignature: sigB}},
				}}}},
				{Candidates: []*genai.Candidate{{Content: &genai.Content{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{Text: "part3"}},
				}}}},
				{Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content: &genai.Content{
						Role:  genai.RoleModel,
						Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "read", Args: origArgs}}},
					},
				}}},
			}
			for _, c := range chunks {
				if !yield(c, nil) {
					return
				}
			}
		}
	}

	res, err := Collect(context.Background(), mockStream, "gemini-3-pro-preview", nil, nil, StreamCallbacks{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(res.Content.Parts) != 4 {
		t.Fatalf("expected 4 distinct parts (part1+sigA, part2+sigB, part3, call), got %d: %+v", len(res.Content.Parts), res.Content.Parts)
	}
	if res.Content.Parts[0].Text != "part1-apart1-b" || string(res.Content.Parts[0].ThoughtSignature) != "SIG_A" {
		t.Fatalf("part 0 corrupted: %+v", res.Content.Parts[0])
	}
	if res.Content.Parts[1].Text != "part2" || string(res.Content.Parts[1].ThoughtSignature) != "SIG_B" {
		t.Fatalf("part 1 corrupted: %+v", res.Content.Parts[1])
	}
	if res.Content.Parts[2].Text != "part3" || len(res.Content.Parts[2].ThoughtSignature) != 0 {
		t.Fatalf("part 2 corrupted: %+v", res.Content.Parts[2])
	}

	// Mutating original stream Args map must not affect collected FunctionCall.
	origArgs["path"] = "MUTATED"
	origArgs["nested"].(map[string]any)["k"] = "MUTATED"
	gotFC := res.Content.Parts[3].FunctionCall
	if gotFC.Args["path"] != "a.go" || gotFC.Args["nested"].(map[string]any)["k"] != "v" {
		t.Fatalf("Collect aliased FunctionCall.Args: %+v", gotFC.Args)
	}

	// PrepareContentsForAPI must isolate parts so hook mutations don't affect input.
	input := []*genai.Content{res.Content}
	prepared := PrepareContentsForAPI(input)
	prepared[0].Parts[0].Text = "HOOK_MUTATED"
	prepared[0].Parts[0].ThoughtSignature[0] = 'X'
	prepared[0].Parts[3].FunctionCall.Args["path"] = "HOOK_MUTATED"
	if res.Content.Parts[0].Text != "part1-apart1-b" || string(res.Content.Parts[0].ThoughtSignature) != "SIG_A" || res.Content.Parts[3].FunctionCall.Args["path"] != "a.go" {
		t.Fatalf("PrepareContentsForAPI aliased input parts")
	}
}

func TestIsContextOverflowChecksAPIErrorFirst(t *testing.T) {
	// 413 Payload Too Large -> overflow even without matching phrase.
	if !IsContextOverflow(genai.APIError{Code: http.StatusRequestEntityTooLarge, Message: "payload too large"}) {
		t.Fatalf("expected HTTP 413 APIError to be treated as context overflow")
	}
	// 400 INVALID_ARGUMENT with token-limit message -> overflow (value and pointer wrapped).
	if !IsContextOverflow(fmt.Errorf("wrapped: %w", genai.APIError{
		Code:    http.StatusBadRequest,
		Status:  "INVALID_ARGUMENT",
		Message: "The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).",
	})) {
		t.Fatalf("expected 400 INVALID_ARGUMENT token overflow to match")
	}
	// 429 RESOURCE_EXHAUSTED must NOT be misclassified as context overflow even if wording mentions tokens.
	if IsContextOverflow(genai.APIError{
		Code:    http.StatusTooManyRequests,
		Status:  "RESOURCE_EXHAUSTED",
		Message: "token count exceeds per-minute quota",
	}) {
		t.Fatalf("expected 429 RESOURCE_EXHAUSTED not to be classified as context overflow")
	}
	// 400 INVALID_ARGUMENT for unrelated reason -> not overflow.
	if IsContextOverflow(genai.APIError{
		Code:    http.StatusBadRequest,
		Status:  "INVALID_ARGUMENT",
		Message: "API key not valid",
	}) {
		t.Fatalf("expected unrelated 400 error not to match context overflow")
	}
	// Non-APIError fallback still matches plain error text.
	if !IsContextOverflow(errors.New("request payload size exceeds limit")) {
		t.Fatalf("expected plain overflow error string fallback to match")
	}
}

func TestCollectPreDeltaTransientRetryAndBuilderFlushOnError(t *testing.T) {
	origSleep := collectSleep
	origBase := collectBaseDelay
	collectSleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	collectBaseDelay = time.Millisecond
	defer func() {
		collectSleep = origSleep
		collectBaseDelay = origBase
	}()

	// 1. Transient 503 and 429 before any delta is emitted -> retries and succeeds cleanly.
	attempts := 0
	mockRetryOK := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		attempts++
		cur := attempts
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			switch cur {
			case 1:
				yield(nil, genai.APIError{Code: http.StatusServiceUnavailable, Status: "UNAVAILABLE", Message: "overloaded"})
			case 2:
				yield(nil, genai.APIError{Code: http.StatusTooManyRequests, Status: "RESOURCE_EXHAUSTED", Message: "rate limit"})
			default:
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content:      genai.NewContentFromText("recovered", genai.RoleModel),
					}},
				}, nil)
			}
		}
	}
	res, err := Collect(context.Background(), mockRetryOK, "gemini-2.5-pro", nil, nil, StreamCallbacks{})
	if err != nil {
		t.Fatalf("expected transient pre-delta errors to retry and succeed, got %v", err)
	}
	if attempts != 3 || ContentText(res.Content) != "recovered" {
		t.Fatalf("unexpected retry result: attempts=%d text=%q", attempts, ContentText(res.Content))
	}

	// 2. Transient 503 AFTER a text delta has been emitted -> MUST NOT retry (avoids duplicate deltas),
	// and strings.Builder MUST flush partial text into res.Content before returning.
	attempts2 := 0
	mockMidStreamFail := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		attempts2++
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					Content: genai.NewContentFromText("partial-", genai.RoleModel),
				}},
			}, nil)
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					Content: genai.NewContentFromText("reply", genai.RoleModel),
				}},
			}, nil)
			yield(nil, genai.APIError{Code: http.StatusServiceUnavailable, Status: "UNAVAILABLE", Message: "drop"})
		}
	}
	res2, err2 := Collect(context.Background(), mockMidStreamFail, "gemini-2.5-pro", nil, nil, StreamCallbacks{})
	if err2 == nil {
		t.Fatalf("expected mid-stream 503 to return error")
	}
	if attempts2 != 1 {
		t.Fatalf("must not retry after partial delta was emitted, got %d attempts", attempts2)
	}
	if ContentText(res2.Content) != "partial-reply" {
		t.Fatalf("expected strings.Builder flushed on mid-stream error, got %q", ContentText(res2.Content))
	}

	// 3. Non-transient 400 error -> no retry.
	attempts3 := 0
	mockBadReq := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		attempts3++
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			yield(nil, genai.APIError{Code: http.StatusBadRequest, Status: "INVALID_ARGUMENT", Message: "bad request"})
		}
	}
	if _, err := Collect(context.Background(), mockBadReq, "gemini-2.5-pro", nil, nil, StreamCallbacks{}); err == nil {
		t.Fatalf("expected 400 error")
	}
	if attempts3 != 1 {
		t.Fatalf("expected no retry on 400, got %d attempts", attempts3)
	}
}

func TestCollectRejectsNilAndEmptyStreams(t *testing.T) {
	if _, err := Collect(context.Background(), nil, "gemini-2.5-pro", nil, nil, StreamCallbacks{}); err == nil {
		t.Fatal("expected nil StreamFunc to fail")
	}

	emptyStream := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {}
	}
	if _, err := Collect(context.Background(), emptyStream, "gemini-2.5-pro", nil, nil, StreamCallbacks{}); err == nil {
		t.Fatal("expected empty stream with no output to fail")
	}
}
