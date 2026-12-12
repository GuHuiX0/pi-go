package agent

import (
	"context"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"google.golang.org/genai"

	"pi-go/internal/llm"
	"pi-go/internal/session"
	"pi-go/internal/tool"
)

func TestAgentMultiTurnToolLoopAndBashEscape(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("hello from file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		calls    int
		captured [][]*genai.Content
	)
	sig := []byte("SIG_1")

	steps := [][]*genai.GenerateContentResponse{
		{
			{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content: &genai.Content{
						Role: genai.RoleModel,
						Parts: []*genai.Part{
							{Thought: true, Text: "I should read note.txt first."},
							{
								FunctionCall:     &genai.FunctionCall{ID: "tc_1", Name: "read", Args: map[string]any{"path": "note.txt"}},
								ThoughtSignature: sig,
							},
						},
					},
				}},
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 50, CandidatesTokenCount: 20, TotalTokenCount: 70},
			},
		},
		{
			{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content:      genai.NewContentFromText("The file says: hello from file.", genai.RoleModel),
				}},
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 90, CandidatesTokenCount: 15, TotalTokenCount: 105},
			},
		},
	}

	mockStream := func(_ context.Context, _ string, contents []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		mu.Lock()
		idx := calls
		calls++
		cp := make([]*genai.Content, len(contents))
		copy(cp, contents)
		captured = append(captured, cp)
		mu.Unlock()

		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			if idx < len(steps) {
				for _, chunk := range steps[idx] {
					if !yield(chunk, nil) {
						return
					}
				}
			}
		}
	}

	rt := NewRuntime(Config{
		Stream:     mockStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      session.NewMemory(dir),
		CWD:        dir,
		Model:      "gemini-2.5-pro",
		Compaction: session.DefaultCompactionConfig(),
		NoSession:  true,
	})

	if _, err := rt.ExecBash(context.Background(), "echo from_bang", false, nil); err != nil {
		t.Fatalf("ExecBash: %v", err)
	}
	if _, err := rt.ExecBash(context.Background(), "echo hidden_bang", true, nil); err != nil {
		t.Fatalf("ExecBash excluded: %v", err)
	}

	if err := rt.Prompt(context.Background(), "Read note.txt", nil); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}

	if calls != 2 {
		t.Fatalf("expected 2 Gemini calls, got %d", calls)
	}

	// First request should include !bash output but NOT !!bash output.
	var firstText strings.Builder
	for _, c := range captured[0] {
		firstText.WriteString(llm.ContentText(c) + "\n")
	}
	if !strings.Contains(firstText.String(), "from_bang") {
		t.Fatalf("expected !bash output in context, got:\n%s", firstText.String())
	}
	if strings.Contains(firstText.String(), "hidden_bang") {
		t.Fatalf("did not expect !!bash output in context, got:\n%s", firstText.String())
	}

	// Second request should preserve ThoughtSignature on model FunctionCall and contain read tool response.
	second := captured[1]
	modelTurn := second[len(second)-2]
	if len(modelTurn.Parts) != 1 || string(modelTurn.Parts[0].ThoughtSignature) != string(sig) {
		t.Fatalf("expected ThoughtSignature preserved on model turn: %+v", modelTurn.Parts)
	}
	toolTurn := second[len(second)-1]
	resps := llm.ContentFunctionResponses(toolTurn)
	if len(resps) != 1 || resps[0].ID != "tc_1" || !strings.Contains(resps[0].Response["output"].(string), "hello from file") {
		t.Fatalf("unexpected tool response turn: %+v", toolTurn.Parts)
	}

	if stats := rt.Stats(); stats.TotalUsage.TotalTokens != 175 {
		t.Fatalf("expected cumulative 175 tokens, got %d", stats.TotalUsage.TotalTokens)
	}
}
