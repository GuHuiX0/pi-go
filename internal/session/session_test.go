package session

import (
	"context"
	"iter"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/genai"

	"pi-go/internal/llm"
)

func fakeStream(reply string) llm.StreamFunc {
	return func(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					FinishReason: genai.FinishReasonStop,
					Content:      genai.NewContentFromText(reply, genai.RoleModel),
				}},
			}, nil)
		}
	}
}

func TestStoreRoundTripAndResume(t *testing.T) {
	dir := t.TempDir()
	cwd := "/tmp/project"

	store, err := New(cwd, dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := store.AppendConfig("gemini-2.5-pro", llm.ThinkingHigh); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendContent(llm.UserContent("hello"), "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendBash(BashRecord{Command: "pwd", Output: "/tmp/project"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendBash(BashRecord{Command: "secret", Output: "ignored", ExcludeFromContext: true}); err != nil {
		t.Fatal(err)
	}

	resumed, err := ContinueLatest(cwd, dir)
	if err != nil {
		t.Fatalf("ContinueLatest: %v", err)
	}
	if resumed.ID() != store.ID() {
		t.Fatalf("expected resumed ID %s, got %s", store.ID(), resumed.ID())
	}

	view := resumed.BuildContext()
	if view.Model != "gemini-2.5-pro" || view.ThinkingLevel != llm.ThinkingHigh {
		t.Fatalf("unexpected restored config: model=%s thinking=%s", view.Model, view.ThinkingLevel)
	}
	if len(view.Contents) != 2 {
		t.Fatalf("expected 2 LLM contents, got %d", len(view.Contents))
	}
	if !strings.Contains(llm.ContentText(view.Contents[1]), "Ran `pwd`") {
		t.Fatalf("expected bash context text, got %q", llm.ContentText(view.Contents[1]))
	}
}

func TestCompactionProjectionAndFileTracking(t *testing.T) {
	store := NewMemory("/tmp/project")

	_, _ = store.AppendContent(llm.UserContent("Read main.go and edit config.go"), "", "", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "1", Name: "read", Args: map[string]any{"path": "main.go"}}},
			{FunctionCall: &genai.FunctionCall{ID: "2", Name: "edit", Args: map[string]any{"path": "config.go"}}},
		},
	}, "gemini-2.5-pro", "stop", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleUser,
		Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{ID: "1", Name: "read", Response: map[string]any{"output": "package main"}}},
			{FunctionResponse: &genai.FunctionResponse{ID: "2", Name: "edit", Response: map[string]any{"output": "edited"}}},
		},
	}, "", "", nil)
	_, _ = store.AppendContent(genai.NewContentFromText("Done with first task.", genai.RoleModel), "gemini-2.5-pro", "stop", nil)
	_, _ = store.AppendContent(llm.UserContent("Now work on step 2"), "", "", nil)
	_, _ = store.AppendContent(genai.NewContentFromText("Working on step 2.", genai.RoleModel), "gemini-2.5-pro", "stop", nil)

	rec, err := Compact(
		context.Background(),
		fakeStream("## Goal\nRefactor project."),
		"gemini-2.5-flash",
		store.Entries(),
		CompactionConfig{Enabled: true, ReserveTokens: 1000, KeepRecentTokens: 10},
		"",
	)
	if err != nil {
		t.Fatalf("Compact failed: %v", err)
	}
	if len(rec.ReadFiles) != 1 || rec.ReadFiles[0] != "main.go" {
		t.Fatalf("expected readFiles [main.go], got %v", rec.ReadFiles)
	}
	if len(rec.ModifiedFiles) != 1 || rec.ModifiedFiles[0] != "config.go" {
		t.Fatalf("expected modifiedFiles [config.go], got %v", rec.ModifiedFiles)
	}

	if _, err := store.AppendCompaction(rec); err != nil {
		t.Fatal(err)
	}
	_, _ = store.AppendContent(llm.UserContent("Step 3"), "", "", nil)

	view := store.BuildContext()
	if !view.HasCompaction {
		t.Fatalf("expected HasCompaction=true")
	}
	first := llm.ContentText(view.Contents[0])
	if !strings.Contains(first, "<summary>") || !strings.Contains(first, "<modified-files>\nconfig.go") {
		t.Fatalf("unexpected compaction summary message: %q", first)
	}
	if got := llm.ContentText(view.Contents[len(view.Contents)-1]); got != "Step 3" {
		t.Fatalf("expected final message Step 3, got %q", got)
	}
}

func TestUTF8SafeTruncation(t *testing.T) {
	// Session preview truncation on multi-byte CJK text must remain valid UTF-8.
	dir := t.TempDir()
	store, err := New("/tmp/项目", dir)
	if err != nil {
		t.Fatal(err)
	}
	longCJK := strings.Repeat("中文测试字符", 30) // 180 runes, 540 bytes
	if _, err := store.AppendContent(llm.UserContent(longCJK), "", "", nil); err != nil {
		t.Fatal(err)
	}

	summaries, err := ListSessions("/tmp/项目", dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected 1 summary, got %d", len(summaries))
	}
	prev := summaries[0].Preview
	if !utf8.ValidString(prev) {
		t.Fatalf("session preview contains invalid UTF-8: %q", prev)
	}
	if !strings.HasSuffix(prev, "...") || utf8.RuneCountInString(prev) != 80 {
		t.Fatalf("expected 80-rune preview ending with ..., got %d runes: %q", utf8.RuneCountInString(prev), prev)
	}

	// Compaction summary truncation must also remain valid UTF-8.
	trunc := truncateSummaryText(longCJK, 20)
	if !utf8.ValidString(trunc) {
		t.Fatalf("truncateSummaryText produced invalid UTF-8: %q", trunc)
	}
	if !strings.HasPrefix(trunc, string([]rune(longCJK)[:20])) {
		t.Fatalf("unexpected truncated prefix: %q", trunc)
	}
}
