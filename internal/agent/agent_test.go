package agent

import (
	"context"
	"errors"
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

func TestCancelMidToolLoopPersistsAllResponses(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("content A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("content B\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		calls    int
		captured [][]*genai.Content
	)
	mockStream := func(_ context.Context, _ string, contents []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		mu.Lock()
		idx := calls
		calls++
		cp := make([]*genai.Content, len(contents))
		copy(cp, contents)
		captured = append(captured, cp)
		mu.Unlock()

		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			if idx == 0 {
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{
								{FunctionCall: &genai.FunctionCall{ID: "tc_1", Name: "read", Args: map[string]any{"path": "a.txt"}}},
								{FunctionCall: &genai.FunctionCall{ID: "tc_2", Name: "read", Args: map[string]any{"path": "b.txt"}}},
							},
						},
					}},
				}, nil)
				return
			}
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content:      genai.NewContentFromText("Recovered cleanly.", genai.RoleModel),
				}},
			}, nil)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	var executed []string

	rt := NewRuntime(Config{
		Stream:    mockStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
		Hooks: Hooks{
			AfterToolCall: func(_ context.Context, call *genai.FunctionCall, _ *tool.Result, _ error) {
				executed = append(executed, call.ID)
				cancel() // cancel immediately after the first tool completes
			},
		},
	})

	err := rt.Prompt(ctx, "Read both files", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(executed) != 1 || executed[0] != "tc_1" {
		t.Fatalf("expected only tc_1 to execute before cancel, got %v", executed)
	}

	// Follow-up prompt must succeed and send matching FunctionResponses for BOTH tc_1 and tc_2.
	if err := rt.Prompt(context.Background(), "Continue", nil); err != nil {
		t.Fatalf("follow-up Prompt failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 Gemini calls total, got %d", calls)
	}

	history := captured[1]
	if len(history) < 3 {
		t.Fatalf("expected at least 3 turns in follow-up request, got %d", len(history))
	}
	modelTurn := history[1]
	userFollowUp := history[2]
	if len(llm.ContentFunctionCalls(modelTurn)) != 2 {
		t.Fatalf("expected 2 calls in model turn, got %d", len(llm.ContentFunctionCalls(modelTurn)))
	}
	resps := llm.ContentFunctionResponses(userFollowUp)
	if len(resps) != 2 {
		t.Fatalf("expected 2 matching FunctionResponses persisted on cancel, got %d", len(resps))
	}
	out1, isErr1 := llm.FunctionResponseText(resps[0])
	if resps[0].ID != "tc_1" || isErr1 || !strings.Contains(out1, "content A") {
		t.Fatalf("unexpected tc_1 response: id=%q isErr=%v text=%q", resps[0].ID, isErr1, out1)
	}
	out2, isErr2 := llm.FunctionResponseText(resps[1])
	if resps[1].ID != "tc_2" || !isErr2 || !strings.Contains(out2, "cancelled") {
		t.Fatalf("unexpected tc_2 cancelled response: id=%q isErr=%v text=%q", resps[1].ID, isErr2, out2)
	}
	if !strings.Contains(llm.ContentText(userFollowUp), "Continue") {
		t.Fatalf("expected merged follow-up user text, got %q", llm.ContentText(userFollowUp))
	}
}

func TestCancelMidStreamStripsPartialFunctionCall(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())

	var calls int
	mockStream := func(_ context.Context, _ string, contents []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		calls++
		callNum := calls
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			if callNum == 1 {
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{
								{Text: "Partial explanation before cancel."},
								{FunctionCall: &genai.FunctionCall{ID: "tc_orphan", Name: "read", Args: map[string]any{"path": "a.txt"}}},
							},
						},
					}},
				}, nil)
				cancel()
				yield(nil, context.Canceled)
				return
			}
			// Verify no orphaned FunctionCall is sent on subsequent prompt.
			for _, c := range contents {
				if len(llm.ContentFunctionCalls(c)) > 0 {
					t.Errorf("found orphaned FunctionCall in subsequent request: %+v", c.Parts)
				}
			}
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content:      genai.NewContentFromText("All good.", genai.RoleModel),
				}},
			}, nil)
		}
	}

	rt := NewRuntime(Config{
		Stream:    mockStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	err := rt.Prompt(ctx, "Start work", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Partial visible text should be preserved, without the unexecuted FunctionCall.
	view := rt.Store().BuildContext()
	foundText := false
	for _, c := range view.Contents {
		if len(llm.ContentFunctionCalls(c)) > 0 {
			t.Fatalf("unexpected FunctionCall persisted on aborted stream: %+v", c.Parts)
		}
		if strings.Contains(llm.ContentText(c), "Partial explanation") {
			foundText = true
		}
	}
	if !foundText {
		t.Fatalf("expected partial assistant text to be preserved")
	}

	if err := rt.Prompt(context.Background(), "Try again", nil); err != nil {
		t.Fatalf("follow-up Prompt failed: %v", err)
	}
}

func TestPromptPersistenceErrorEmitsEventError(t *testing.T) {
	dir := t.TempDir()
	// Create a regular file where the session directory is supposed to be so persistLocked fails on MkdirAll.
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := session.New(dir, blocker)
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}

	rt := NewRuntime(Config{
		Stream: func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
			return func(yield func(*genai.GenerateContentResponse, error) bool) {}
		},
		Tools: tool.DefaultRegistry(dir, ""),
		Store: store,
		CWD:   dir,
		Model: "gemini-2.5-pro",
	})

	var errEvents []error
	err = rt.Prompt(context.Background(), "hello", func(ev Event) {
		if ev.Kind == EventError && ev.Err != nil {
			errEvents = append(errEvents, ev.Err)
		}
	})
	if err == nil {
		t.Fatalf("expected persistence error, got nil")
	}
	if len(errEvents) != 1 || !strings.Contains(errEvents[0].Error(), "persist user message") {
		t.Fatalf("expected EventError for persist user message, got %v", errEvents)
	}
}
