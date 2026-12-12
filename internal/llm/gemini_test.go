package llm

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"testing"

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
	})
	if len(prepared) != 2 {
		t.Fatalf("expected 2 merged contents, got %d", len(prepared))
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
