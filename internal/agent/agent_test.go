package agent

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
								{FunctionCall: &genai.FunctionCall{ID: "tc_1", Name: "write", Args: map[string]any{"path": "a.txt", "content": "updated A\n"}}},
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
	if resps[0].ID != "tc_1" || isErr1 || !strings.Contains(out1, "a.txt") {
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

type barrierReadTool struct {
	started chan string
	release chan struct{}
}

func (b *barrierReadTool) Name() string               { return "ro_barrier" }
func (b *barrierReadTool) ReadOnly() bool             { return true }
func (b *barrierReadTool) Description() string        { return "test parallel read-only tool" }
func (b *barrierReadTool) PromptSnippet() string      { return "" }
func (b *barrierReadTool) PromptGuidelines() []string { return nil }
func (b *barrierReadTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (b *barrierReadTool) Execute(ctx context.Context, raw json.RawMessage, _ func(string)) (tool.Result, error) {
	var args struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &args)
	b.started <- args.ID
	select {
	case <-b.release:
		return tool.Result{Output: "ok:" + args.ID}, nil
	case <-ctx.Done():
		return tool.Result{}, ctx.Err()
	}
}

type seqMutateTool struct {
	mu          sync.Mutex
	sawReleased bool
	release     chan struct{}
}

func (s *seqMutateTool) Name() string               { return "mutate_after" }
func (s *seqMutateTool) Description() string        { return "test sequential mutating tool" }
func (s *seqMutateTool) PromptSnippet() string      { return "" }
func (s *seqMutateTool) PromptGuidelines() []string { return nil }
func (s *seqMutateTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (s *seqMutateTool) Execute(_ context.Context, _ json.RawMessage, _ func(string)) (tool.Result, error) {
	select {
	case <-s.release:
		s.mu.Lock()
		s.sawReleased = true
		s.mu.Unlock()
	default:
	}
	return tool.Result{Output: "mutated"}, nil
}

func TestParallelReadOnlyToolCallsPreserveOrderAndBarrier(t *testing.T) {
	dir := t.TempDir()
	barrier := &barrierReadTool{
		started: make(chan string, 2),
		release: make(chan struct{}),
	}
	mutate := &seqMutateTool{release: barrier.release}

	reg := tool.NewRegistry()
	reg.Register(barrier)
	reg.Register(mutate)

	// Release the barrier ONLY once BOTH parallel read-only calls have started concurrently.
	bothConcurrent := make(chan bool, 1)
	go func() {
		seen := 0
		timeout := time.After(2 * time.Second)
		for seen < 2 {
			select {
			case <-barrier.started:
				seen++
			case <-timeout:
				bothConcurrent <- false
				close(barrier.release)
				return
			}
		}
		bothConcurrent <- true
		close(barrier.release)
	}()

	var captured [][]*genai.Content
	callNum := 0
	mockStream := func(_ context.Context, _ string, contents []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		callNum++
		idx := callNum
		cp := make([]*genai.Content, len(contents))
		copy(cp, contents)
		captured = append(captured, cp)

		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			if idx == 1 {
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{
								{FunctionCall: &genai.FunctionCall{ID: "r1", Name: "ro_barrier", Args: map[string]any{"id": "first"}}},
								{FunctionCall: &genai.FunctionCall{ID: "r2", Name: "ro_barrier", Args: map[string]any{"id": "second"}}},
								{FunctionCall: &genai.FunctionCall{ID: "m1", Name: "mutate_after", Args: map[string]any{}}},
							},
						},
					}},
				}, nil)
				return
			}
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content:      genai.NewContentFromText("all done", genai.RoleModel),
				}},
			}, nil)
		}
	}

	rt := NewRuntime(Config{
		Stream:    mockStream,
		Tools:     reg,
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	if err := rt.Prompt(context.Background(), "parallel check", nil); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if !<-bothConcurrent {
		t.Fatalf("read-only tool calls did not execute concurrently")
	}
	if !mutate.sawReleased {
		t.Fatalf("mutating tool ran before parallel read-only batch finished")
	}

	collect := func() []session.Span {
		var spans []session.Span
		for _, e := range rt.Store().Entries() {
			spans = append(spans, e.Spans...)
		}
		return spans
	}
	spans := collect()
	if len(spans) != 5 {
		t.Fatalf("want two model and three tool spans, got %+v", spans)
	}
	deps := [][]string{nil, {spans[0].ID}, {spans[0].ID}, {spans[1].ID, spans[2].ID}, {spans[3].ID}}
	seen := map[string]float64{}
	for i, span := range spans {
		if span.ID == "" || span.RunID == "" || span.RunID != spans[0].RunID || span.Status != "done" ||
			span.Epoch != spans[0].Epoch || span.Start < span.Queued || span.End < span.Start ||
			!slices.Equal(span.DependsOn, deps[i]) {
			t.Fatalf("unexpected span %d: %+v", i, span)
		}
		if i > 0 && i < 4 && span.ParentID != spans[0].ID {
			t.Fatalf("tool span %d lost parent: %+v", i, span)
		}
		for _, id := range span.DependsOn {
			if end, ok := seen[id]; !ok || end > span.Start {
				t.Fatalf("span %d started before dependency %s completed", i, id)
			}
		}
		seen[span.ID] = span.End
	}
	spans[1].DependsOn[0] = "edited"
	if collect()[1].DependsOn[0] != spans[0].ID {
		t.Fatal("Entries leaked a mutable dependency slice")
	}

	// Responses must remain in exact original call order: r1, r2, m1.
	resps := llm.ContentFunctionResponses(captured[1][len(captured[1])-1])
	if len(resps) != 3 || resps[0].ID != "r1" || resps[1].ID != "r2" || resps[2].ID != "m1" {
		t.Fatalf("unexpected response order: %+v", resps)
	}
	if out, _ := llm.FunctionResponseText(resps[0]); out != "ok:first" {
		t.Fatalf("r1 output = %q, want ok:first", out)
	}
	if out, _ := llm.FunctionResponseText(resps[1]); out != "ok:second" {
		t.Fatalf("r2 output = %q, want ok:second", out)
	}
}

func TestBuildSystemPromptReportsShellToolAvailability(t *testing.T) {
	// Missing rg, git available -> explicit git grep guidance.
	pNoRG := BuildSystemPrompt(PromptOptions{
		CWD:      "/repo",
		ShellEnv: tool.ShellEnv{Probed: true, HasRG: false, HasGit: true},
	})
	if !strings.Contains(pNoRG, "shell_tools: git") ||
		!strings.Contains(pNoRG, "missing_shell_tools: rg") ||
		!strings.Contains(pNoRG, "git grep") {
		t.Fatalf("expected git grep hint when rg is missing, got:\n%s", pNoRG)
	}

	// Both available -> no missing tools or fallback hint.
	pBoth := BuildSystemPrompt(PromptOptions{
		CWD:      "/repo",
		ShellEnv: tool.ShellEnv{Probed: true, HasRG: true, HasGit: true},
	})
	if !strings.Contains(pBoth, "shell_tools: rg, git") || strings.Contains(pBoth, "missing_shell_tools") || strings.Contains(pBoth, "search_hint") {
		t.Fatalf("unexpected prompt when both rg and git exist:\n%s", pBoth)
	}

	// Neither available -> grep -rn / find fallback hint.
	pNeither := BuildSystemPrompt(PromptOptions{
		CWD:      "/repo",
		ShellEnv: tool.ShellEnv{Probed: true, HasRG: false, HasGit: false},
	})
	if !strings.Contains(pNeither, "missing_shell_tools: rg, git") || !strings.Contains(pNeither, "grep -rn") {
		t.Fatalf("expected grep/find hint when both missing, got:\n%s", pNeither)
	}
}

func TestSteeringInjectedBetweenToolTurnAndNextModelTurn(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "info.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		calls    int
		captured [][]*genai.Content
		rt       *Runtime
	)

	mockStream := func(_ context.Context, _ string, contents []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		mu.Lock()
		calls++
		idx := calls
		cp := make([]*genai.Content, len(contents))
		copy(cp, contents)
		captured = append(captured, cp)
		mu.Unlock()

		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			switch idx {
			case 1:
				// Ask to read info.txt; AfterToolCall will enqueue steering before turn 2.
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{
								{FunctionCall: &genai.FunctionCall{ID: "tc_1", Name: "read", Args: map[string]any{"path": "info.txt"}}},
							},
						},
					}},
				}, nil)
			case 2:
				// While generating final text (no tool calls), enqueue a second steering message.
				rt.EnqueueSteeringText("Also check edge cases")
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content:      genai.NewContentFromText("Read info.txt and focused on tests.", genai.RoleModel),
					}},
				}, nil)
			default:
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content:      genai.NewContentFromText("Checked edge cases too.", genai.RoleModel),
					}},
				}, nil)
			}
		}
	}

	rt = NewRuntime(Config{
		Stream:    mockStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
		Hooks: Hooks{
			AfterToolCall: func(_ context.Context, _ *genai.FunctionCall, _ *tool.Result, _ error) {
				rt.EnqueueSteeringText("Focus on unit tests only")
			},
		},
	})

	var injected []string
	err := rt.Prompt(context.Background(), "Inspect info.txt", func(ev Event) {
		if ev.Kind == EventSteeringInjected {
			injected = append(injected, llm.ContentText(ev.Content))
		}
	})
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 Gemini turns (initial + mid-tool steer + post-text steer), got %d", calls)
	}
	if len(injected) != 2 || injected[0] != "Focus on unit tests only" || injected[1] != "Also check edge cases" {
		t.Fatalf("unexpected injected steering events: %v", injected)
	}

	// Turn 2's final user turn should contain BOTH the FunctionResponse and the injected steering text.
	turn2Last := captured[1][len(captured[1])-1]
	if len(llm.ContentFunctionResponses(turn2Last)) != 1 {
		t.Fatalf("expected tool response in turn 2 user turn")
	}
	if !strings.Contains(llm.ContentText(turn2Last), "Focus on unit tests only") {
		t.Fatalf("expected mid-tool steering merged into turn 2, got %q", llm.ContentText(turn2Last))
	}

	// Turn 3's final user turn should contain the post-text follow-up steering.
	turn3Last := captured[2][len(captured[2])-1]
	if !strings.Contains(llm.ContentText(turn3Last), "Also check edge cases") {
		t.Fatalf("expected post-text steering in turn 3, got %q", llm.ContentText(turn3Last))
	}
}

func TestEditDiffPersistedInEntryWithoutBloatingFunctionResponse(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	calls := 0
	mockStream := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		calls++
		idx := calls
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			if idx == 1 {
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{{
								FunctionCall: &genai.FunctionCall{
									ID:   "edit_1",
									Name: "edit",
									Args: map[string]any{
										"path":  "hello.txt",
										"edits": []any{map[string]any{"oldText": "beta", "newText": "BETA"}},
									},
								},
							}},
						},
					}},
				}, nil)
				return
			}
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content:      genai.NewContentFromText("Updated hello.txt.", genai.RoleModel),
				}},
			}, nil)
		}
	}

	store, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(Config{
		Stream:     mockStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      store,
		CWD:        dir,
		SessionDir: sessDir,
		Model:      "gemini-2.5-pro",
	})

	if err := rt.Prompt(context.Background(), "capitalize beta", nil); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}

	reopened, err := session.Open(store.FilePath())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	foundDiff := false
	for _, e := range reopened.Entries() {
		if diff := e.ToolDiffs["edit_1"]; diff != "" {
			if !strings.Contains(diff, "-2 beta") || !strings.Contains(diff, "+2 BETA") {
				t.Fatalf("unexpected persisted diff:\n%s", diff)
			}
			// FunctionResponse payload itself should remain concise (without raw diff).
			resps := llm.ContentFunctionResponses(e.Content)
			if len(resps) != 1 {
				t.Fatalf("expected 1 FunctionResponse, got %d", len(resps))
			}
			txt, _ := llm.FunctionResponseText(resps[0])
			if strings.Contains(txt, "-2 beta") {
				t.Fatalf("diff should not be duplicated into FunctionResponse payload: %q", txt)
			}
			foundDiff = true
		}
	}
	if !foundDiff {
		t.Fatalf("expected persisted ToolDiffs for edit_1 in reopened session")
	}
}

func TestMaxTurnsReturnsTypedErrorAndSupportsUnlimited(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Stream that always issues a tool call for the first 3 turns, then answers on turn 4.
	makeStream := func() llm.StreamFunc {
		turn := 0
		return func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
			turn++
			cur := turn
			return func(yield func(*genai.GenerateContentResponse, error) bool) {
				if cur <= 3 {
					yield(&genai.GenerateContentResponse{
						Candidates: []*genai.Candidate{{
							FinishReason: genai.FinishReasonStop,
							Content: &genai.Content{
								Role: genai.RoleModel,
								Parts: []*genai.Part{{
									FunctionCall: &genai.FunctionCall{Name: "read", Args: map[string]any{"path": "f.txt"}},
								}},
							},
						}},
					}, nil)
					return
				}
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content:      genai.NewContentFromText("finished on turn 4", genai.RoleModel),
					}},
				}, nil)
			}
		}
	}

	// 1. Capped at MaxTurns=2 pauses with ErrMaxTurnsReached without emitting a red EventError.
	rtCapped := NewRuntime(Config{
		Stream:    makeStream(),
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		MaxTurns:  2,
		NoSession: true,
	})
	var errEvents []error
	err := rtCapped.Prompt(context.Background(), "keep reading", func(ev Event) {
		if ev.Kind == EventError && ev.Err != nil {
			errEvents = append(errEvents, ev.Err)
		}
	})
	if !errors.Is(err, ErrMaxTurnsReached) {
		t.Fatalf("expected ErrMaxTurnsReached, got %v", err)
	}
	var mte *MaxTurnsError
	if !errors.As(err, &mte) || mte.Turns != 2 {
		t.Fatalf("expected MaxTurnsError{Turns:2}, got %T (%v)", err, err)
	}
	if len(errEvents) != 0 {
		t.Fatalf("max turns pause should not emit EventError, got %v", errEvents)
	}

	// 2. UnlimitedTurns runs all 4 turns cleanly without stopping early.
	rtUnlim := NewRuntime(Config{
		Stream:    makeStream(),
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		MaxTurns:  UnlimitedTurns,
		NoSession: true,
	})
	if err := rtUnlim.Prompt(context.Background(), "run all turns", nil); err != nil {
		t.Fatalf("UnlimitedTurns prompt failed: %v", err)
	}
}

func TestWarmupShellEnvRunsAsynchronouslyAndPopulatesPrompt(t *testing.T) {
	dir := t.TempDir()
	rt := NewRuntime(Config{
		Stream: func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
			return func(yield func(*genai.GenerateContentResponse, error) bool) {}
		},
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})
	rt.WarmupShellEnv()
	rt.WarmupShellEnv() // idempotent

	sys := rt.SystemPrompt()
	if !strings.Contains(sys, "<environment>") {
		t.Fatalf("expected <environment> section in system prompt")
	}
	if !strings.Contains(sys, "shell_tools:") && !strings.Contains(sys, "missing_shell_tools:") {
		t.Fatalf("expected warmed shell probe results in system prompt:\n%s", sys)
	}
}

type customPatchTool struct{}

func (customPatchTool) Name() string               { return "apply_patch" }
func (customPatchTool) Description() string        { return "custom patch tool" }
func (customPatchTool) PromptSnippet() string      { return "" }
func (customPatchTool) PromptGuidelines() []string { return nil }
func (customPatchTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (customPatchTool) Execute(_ context.Context, _ json.RawMessage, _ func(string)) (tool.Result, error) {
	return tool.Result{Output: "patched"}, nil
}
func (customPatchTool) FileOps(args map[string]any) tool.FileOp {
	target, _ := args["target"].(string)
	ref, _ := args["ref"].(string)
	return tool.FileOp{Read: []string{ref}, Modified: []string{target}}
}
func (customPatchTool) SummarizeArgs(args map[string]any) string {
	target, _ := args["target"].(string)
	return "patch -> " + target
}

func TestCustomToolFileOpsAndArgSummarizer(t *testing.T) {
	dir := t.TempDir()
	reg := tool.NewRegistry()
	reg.Register(customPatchTool{})

	store := session.NewMemory(dir)
	_, _ = store.AppendContent(llm.UserContent("patch app.go using ref.go"), "", "", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{
				ID:   "p1",
				Name: "apply_patch",
				Args: map[string]any{"target": "app.go", "ref": "ref.go"},
			},
		}},
	}, "gemini-2.5-pro", "stop", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleUser,
		Parts: []*genai.Part{{
			FunctionResponse: &genai.FunctionResponse{ID: "p1", Name: "apply_patch", Response: map[string]any{"output": "patched"}},
		}},
	}, "", "", nil)
	_, _ = store.AppendContent(llm.UserContent("Now proceed to the next verification step"), "", "", nil)
	_, _ = store.AppendContent(genai.NewContentFromText("Working on the next verification step.", genai.RoleModel), "gemini-2.5-pro", "stop", nil)

	mockSummary := func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content:      genai.NewContentFromText("## Goal\nPatched app.go.", genai.RoleModel),
				}},
			}, nil)
		}
	}

	rt := NewRuntime(Config{
		Stream:     mockSummary,
		Tools:      reg,
		Store:      store,
		CWD:        dir,
		Model:      "gemini-2.5-pro",
		Compaction: session.CompactionConfig{Enabled: true, ReserveTokens: 1000, KeepRecentTokens: 10},
		NoSession:  true,
	})

	// ArgSummarizer drives SummarizeToolCall without hardcoding tool names.
	gotSum := rt.SummarizeToolCall(&genai.FunctionCall{
		Name: "apply_patch",
		Args: map[string]any{"target": "app.go", "ref": "ref.go"},
	})
	if gotSum != "patch -> app.go" {
		t.Fatalf("SummarizeToolCall = %q, want %q", gotSum, "patch -> app.go")
	}

	// FileTool drives compaction ReadFiles/ModifiedFiles without hardcoding tool names.
	rec, err := rt.Compact(context.Background(), "", nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if len(rec.ReadFiles) != 1 || rec.ReadFiles[0] != "ref.go" {
		t.Fatalf("ReadFiles = %v, want [ref.go]", rec.ReadFiles)
	}
	if len(rec.ModifiedFiles) != 1 || rec.ModifiedFiles[0] != "app.go" {
		t.Fatalf("ModifiedFiles = %v, want [app.go]", rec.ModifiedFiles)
	}
}

type panicTool struct{}

func (panicTool) Name() string               { return "boom" }
func (panicTool) Description() string        { return "panics during execution" }
func (panicTool) PromptSnippet() string      { return "" }
func (panicTool) PromptGuidelines() []string { return nil }
func (panicTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (panicTool) Execute(_ context.Context, _ json.RawMessage, _ func(string)) (tool.Result, error) {
	panic("kaboom")
}

func TestConfigureRollbackAndToolPanicRecovery(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "sessions")
	st, err := session.New(dir, blocker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, []byte("regular file"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := tool.NewRegistry()
	reg.Register(panicTool{})

	rt := NewRuntime(Config{
		Stream: func(_ context.Context, _ string, contents []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
			return func(yield func(*genai.GenerateContentResponse, error) bool) {
				if len(contents) == 1 {
					yield(&genai.GenerateContentResponse{
						Candidates: []*genai.Candidate{{
							FinishReason: genai.FinishReasonStop,
							Content: &genai.Content{
								Role:  genai.RoleModel,
								Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "p1", Name: "boom"}}},
							},
						}},
					}, nil)
					return
				}
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						FinishReason: genai.FinishReasonStop,
						Content:      genai.NewContentFromText("recovered", genai.RoleModel),
					}},
				}, nil)
			}
		},
		Tools:         reg,
		Store:         st,
		CWD:           dir,
		Model:         "before-model",
		ThinkingLevel: llm.ThinkingLow,
	})

	if err := rt.Configure("after-model", llm.ThinkingHigh); err == nil {
		t.Fatal("expected persistence error when session dir is a regular file")
	}
	if rt.Model() != "before-model" || rt.ThinkingLevel() != llm.ThinkingLow {
		t.Fatalf("expected model/thinking rollback on failure, got model=%q thinking=%q", rt.Model(), rt.ThinkingLevel())
	}

	sib := rt.Sibling(session.NewMemory(dir), "")
	if sib.Store().ID() == rt.Store().ID() {
		t.Fatal("expected Sibling to use independent store")
	}
	if err := sib.Prompt(context.Background(), "trigger panic tool", nil); err != nil {
		t.Fatalf("expected panicked tool to convert to error response and continue, got %v", err)
	}
}

func TestSelectLeafRestoresPathConfigurationAndClearsSteering(t *testing.T) {
	dir := t.TempDir()
	store := session.NewMemory(dir)
	rt := NewRuntime(Config{Store: store, CWD: dir, Model: "base", ThinkingLevel: llm.ThinkingLow})
	id, err := store.AppendContent(llm.UserContent("old"), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Configure("branch", llm.ThinkingHigh); err != nil {
		t.Fatal(err)
	}
	tip := store.History().LeafID
	rt.EnqueueSteeringText("old steering")
	if _, err := rt.RewindTo(id, session.CutBefore); err != nil {
		t.Fatal(err)
	}
	if rt.PendingSteering() != 0 || rt.Model() != "base" || rt.ThinkingLevel() != llm.ThinkingLow {
		t.Fatal("old branch configuration leaked into the new path")
	}
	rt.EnqueueSteeringText("new steering")
	if err := rt.SelectLeaf(tip, ""); err != nil {
		t.Fatal(err)
	}
	if rt.PendingSteering() != 0 || rt.Model() != "branch" || rt.ThinkingLevel() != llm.ThinkingHigh {
		t.Fatal("could not restore branch configuration")
	}
}
