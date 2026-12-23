package session

import (
	"bytes"
	"context"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
		CompactionConfig{
			Enabled:          true,
			ReserveTokens:    1000,
			KeepRecentTokens: 10,
			FileOps: func(call *genai.FunctionCall) (readPaths, modifiedPaths []string) {
				p, _ := call.Args["path"].(string)
				switch call.Name {
				case "read":
					return []string{p}, nil
				case "edit":
					return nil, []string{p}
				}
				return nil, nil
			},
		},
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

func TestStoreCachedStatsMatchesRecomputed(t *testing.T) {
	dir := t.TempDir()
	store, err := New("/tmp/stats", dir)
	if err != nil {
		t.Fatal(err)
	}

	check := func(stage string) {
		t.Helper()
		st := store.Stats()
		entries := store.Entries()
		wantCtx := EstimateContextTokens(entries)
		wantUsage := BuildContextFromEntries(entries).TotalUsage
		if st.ContextTokens != wantCtx {
			t.Fatalf("%s: cached ContextTokens=%d, want %d", stage, st.ContextTokens, wantCtx)
		}
		if st.TotalUsage != wantUsage {
			t.Fatalf("%s: cached TotalUsage=%+v, want %+v", stage, st.TotalUsage, wantUsage)
		}
		if st.EntryCount != len(entries) {
			t.Fatalf("%s: cached EntryCount=%d, want %d", stage, st.EntryCount, len(entries))
		}
	}

	check("empty")
	_, _ = store.AppendContent(llm.UserContent("initial question about architecture"), "", "", nil)
	check("after user")
	_, _ = store.AppendBash(BashRecord{Command: "ls", Output: "main.go\ngo.mod\n"})
	check("after bash in context")
	_, _ = store.AppendBash(BashRecord{Command: "secret", Output: "ignored", ExcludeFromContext: true})
	check("after bash excluded")
	_, _ = store.AppendContent(
		genai.NewContentFromText("answer one", genai.RoleModel),
		"gemini-2.5-pro",
		"stop",
		&llm.Usage{InputTokens: 120, OutputTokens: 30, ThoughtTokens: 20_000, TotalTokens: 20_150},
	)
	if got := store.Stats().ContextTokens; got != 150 {
		t.Fatalf("expected ContextTokens=150 (excluding 20k thought tokens), got %d", got)
	}
	check("after model with usage")
	_, _ = store.AppendContent(llm.UserContent("follow up prompt"), "", "", nil)
	check("after follow-up user")
	_, _ = store.AppendBash(BashRecord{Command: "pwd", Output: "/tmp/stats"})
	check("after bash post-usage")
	_, _ = store.AppendCompaction(CompactionRecord{
		Summary:      "Summary of earlier work.",
		TokensBefore: 500,
	})
	check("after compaction")
	_, _ = store.AppendContent(llm.UserContent("post-compaction turn"), "", "", nil)
	check("after post-compaction user")

	// Re-opening from disk must also produce identical cached stats.
	reopened, err := Open(store.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Stats() != store.Stats() {
		t.Fatalf("reopened stats %+v != live stats %+v", reopened.Stats(), store.Stats())
	}
}

func TestSummarizeLargeSessionFileHeadTail(t *testing.T) {
	dir := t.TempDir()
	store, err := New("/tmp/large", dir)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.AppendConfig("gemini-2.5-flash", llm.ThinkingLow)
	_, _ = store.AppendContent(llm.UserContent("First user prompt in large session"), "", "", nil)

	// Pad middle beyond sessionSummaryFullScanMaxBytes (128KB).
	bigPayload := strings.Repeat("middle output line\n", 1000)
	for i := 0; i < 12; i++ {
		_, _ = store.AppendContent(genai.NewContentFromText(bigPayload, genai.RoleModel), "gemini-2.5-flash", "stop", nil)
	}
	_, _ = store.AppendConfig("gemini-2.5-pro", llm.ThinkingHigh)

	list, err := ListSessions("/tmp/large", dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 session, got %d", len(list))
	}
	if list[0].Preview != "First user prompt in large session" {
		t.Fatalf("expected head preview preserved, got %q", list[0].Preview)
	}
	if list[0].Model != "gemini-2.5-pro" {
		t.Fatalf("expected tail model gemini-2.5-pro, got %q", list[0].Model)
	}
	if list[0].FileSize <= sessionSummaryFullScanMaxBytes {
		t.Fatalf("expected test file > %d bytes, got %d", sessionSummaryFullScanMaxBytes, list[0].FileSize)
	}
}

func TestStoreIsolatesReturnedPointers(t *testing.T) {
	store := NewMemory("/tmp/iso")
	orig := &genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{Text: "hello", ThoughtSignature: []byte("SIG")},
			{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "read", Args: map[string]any{"path": "orig.go"}}},
		},
	}
	appendedID, err := store.AppendContent(orig, "gemini-2.5-pro", "stop", &llm.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15})
	if err != nil || appendedID == "" {
		t.Fatalf("AppendContent failed: id=%q err=%v", appendedID, err)
	}

	// Mutate caller's input, Entries(), and BuildContext() outputs.
	orig.Parts[0].Text = "MUTATED_ORIG"
	orig.Parts[1].FunctionCall.Args["path"] = "MUTATED_ORIG"

	entries := store.Entries()
	entries[0].Content.Parts[0].Text = "MUTATED_ENTRIES"
	entries[0].Content.Parts[1].FunctionCall.Args["path"] = "MUTATED_ENTRIES"

	view := store.BuildContext()
	view.Contents[0].Parts[0].Text = "MUTATED_VIEW"
	view.Contents[0].Parts[0].ThoughtSignature[0] = 'X'
	view.Contents[0].Parts[1].FunctionCall.Args["path"] = "MUTATED_VIEW"

	// Store's internal copy must remain untouched.
	fresh := store.BuildContext()
	if fresh.Contents[0].Parts[0].Text != "hello" ||
		string(fresh.Contents[0].Parts[0].ThoughtSignature) != "SIG" ||
		fresh.Contents[0].Parts[1].FunctionCall.Args["path"] != "orig.go" {
		t.Fatalf("Store internal state was mutated through aliased pointers: %+v", fresh.Contents[0].Parts)
	}
}

func TestEncodeCWDCollisionFreeBoundedAndPermissions(t *testing.T) {
	// Distinct paths that previously collided must produce distinct folder names.
	if a, b := EncodeCWD("/a/foo-bar"), EncodeCWD("/a/foo/bar"); a == b {
		t.Fatalf("EncodeCWD collided for /a/foo-bar and /a/foo/bar: %q", a)
	}
	if a, b := EncodeCWD("/a/app"), EncodeCWD("/b/app"); a == b {
		t.Fatalf("EncodeCWD collided for /a/app and /b/app: %q", a)
	}

	// Windows drive-letter case and slash style must normalize identically.
	w1 := EncodeCWD(`C:\Users\Dev\MyRepo`)
	w2 := EncodeCWD(`c:\Users\Dev\MyRepo`)
	w3 := EncodeCWD(`C:/Users/Dev/MyRepo`)
	if w1 != w2 || w1 != w3 {
		t.Fatalf("Windows drive/slash normalization mismatch: %q vs %q vs %q", w1, w2, w3)
	}

	// Very deep paths stay bounded well below Windows MAX_PATH.
	deep := "/root/" + strings.Repeat("nested-directory-segment/", 15) + strings.Repeat("longprojectname", 10)
	enc := EncodeCWD(deep)
	if len(enc) > 64 {
		t.Fatalf("EncodeCWD length %d exceeds bound (64): %q", len(enc), enc)
	}

	// Session directory and JSONL file permissions on Unix.
	dir := filepath.Join(t.TempDir(), "sessions")
	store, err := New("/tmp/priv", dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendContent(llm.UserContent("secret"), "", "", nil); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		dInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if perm := dInfo.Mode().Perm(); perm&0o077 != 0 {
			t.Fatalf("session dir perm too permissive: %o", perm)
		}
		fInfo, err := os.Stat(store.FilePath())
		if err != nil {
			t.Fatal(err)
		}
		if perm := fInfo.Mode().Perm(); perm&0o077 != 0 {
			t.Fatalf("session file perm too permissive: %o", perm)
		}
	}
}

func TestEstimateContentTokensIncludesInlineMedia(t *testing.T) {
	c := &genai.Content{
		Role: genai.RoleUser,
		Parts: []*genai.Part{
			genai.NewPartFromText("describe this"),
			genai.NewPartFromBytes([]byte{1, 2, 3, 4}, "image/png"),
		},
	}
	if got := EstimateContentTokens(c); got < 258 {
		t.Fatalf("expected InlineData part to contribute at least 258 tokens, got %d", got)
	}
}

func TestStoreToolDiffsForkAndUndo(t *testing.T) {
	dir := t.TempDir()
	store, err := New("/tmp/proj", dir)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = store.AppendContent(llm.UserContent("turn 1"), "", "", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "e1", Name: "edit", Args: map[string]any{"path": "a.go"}}},
		},
	}, "gemini-2.5-pro", "stop", &llm.Usage{InputTokens: 50, OutputTokens: 20, TotalTokens: 70})
	_, _ = store.AppendContentWithToolData(
		genai.NewContentFromParts([]*genai.Part{
			llm.NewFunctionResponsePart(&genai.FunctionCall{ID: "e1", Name: "edit"}, "Successfully edited a.go", nil),
		}, genai.RoleUser),
		"", "", nil,
		map[string]string{"e1": "-1 old\n+1 new"},
		map[string]string{"e1": "1 edit"},
	)
	_, _ = store.AppendContent(llm.UserContent("turn 2"), "", "", nil)
	_, _ = store.AppendContent(genai.NewContentFromText("answer 2", genai.RoleModel), "gemini-2.5-pro", "stop", &llm.Usage{InputTokens: 90, OutputTokens: 15, TotalTokens: 105})

	// 1. Reopen from disk preserves ToolDiffs and ToolMeta.
	reopened, err := Open(store.FilePath())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	entries := reopened.Entries()
	if entries[2].ToolDiffs["e1"] != "-1 old\n+1 new" {
		t.Fatalf("expected ToolDiffs preserved on disk, got %+v", entries[2].ToolDiffs)
	}
	if entries[2].ToolMeta["e1"] != "1 edit" {
		t.Fatalf("expected ToolMeta preserved on disk, got %+v", entries[2].ToolMeta)
	}

	// 2. Fork clones into an independent session file with a new ID.
	forked, err := store.Fork(dir)
	if err != nil {
		t.Fatalf("Fork: %v", err)
	}
	if forked.ID() == store.ID() || forked.FilePath() == store.FilePath() {
		t.Fatalf("fork must have new ID and file path: orig=%s forked=%s", store.ID(), forked.ID())
	}
	if len(forked.Entries()) != len(store.Entries()) {
		t.Fatalf("fork entry count %d != orig %d", len(forked.Entries()), len(store.Entries()))
	}

	// 3. UndoLastTurn on forked removes turn 2 (user + model = 2 entries) without modifying original.
	removed, err := forked.UndoLastTurn()
	if err != nil {
		t.Fatalf("UndoLastTurn: %v", err)
	}
	if removed != 2 {
		t.Fatalf("expected 2 entries removed, got %d", removed)
	}
	if len(store.Entries()) != 5 {
		t.Fatalf("original session should remain untouched (5 entries), got %d", len(store.Entries()))
	}
	if len(forked.Entries()) != 3 {
		t.Fatalf("forked session should have 3 entries after undo, got %d", len(forked.Entries()))
	}
	if forked.Stats().TotalUsage.TotalTokens != 70 {
		t.Fatalf("expected stats recomputed to 70 tokens after undo, got %d", forked.Stats().TotalUsage.TotalTokens)
	}

	// Verify undo persisted cleanly to disk.
	reopenedFork, err := Open(forked.FilePath())
	if err != nil {
		t.Fatalf("reopen forked: %v", err)
	}
	if len(reopenedFork.Entries()) != 3 || reopenedFork.Entries()[2].ToolDiffs["e1"] != "-1 old\n+1 new" {
		t.Fatalf("unexpected reopened forked entries after undo: %d", len(reopenedFork.Entries()))
	}
}

func TestStoreSideFileImageBlobsAndSingleCopyAPIContents(t *testing.T) {
	dir := t.TempDir()
	store, err := New("/tmp/images", dir)
	if err != nil {
		t.Fatal(err)
	}

	imgBytes := bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, 1024) // 8KB PNG-like payload
	turn1 := &genai.Content{
		Role: genai.RoleUser,
		Parts: []*genai.Part{
			genai.NewPartFromText("inspect this screenshot"),
			genai.NewPartFromBytes(imgBytes, "image/png"),
		},
	}
	if _, err := store.AppendContent(turn1, "", "", nil); err != nil {
		t.Fatal(err)
	}
	// Appending the identical image a second time must deduplicate to one blob file.
	if _, err := store.AppendContent(turn1, "", "", nil); err != nil {
		t.Fatal(err)
	}

	// JSONL file on disk must stay small (no embedded base64 payload).
	jsonlInfo, err := os.Stat(store.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if jsonlInfo.Size() > 2048 {
		t.Fatalf("expected JSONL file without embedded base64 (<2KB), got %d bytes", jsonlInfo.Size())
	}

	blobsDir := filepath.Join(dir, "blobs")
	blobEntries, err := os.ReadDir(blobsDir)
	if err != nil {
		t.Fatalf("ReadDir blobs: %v", err)
	}
	if len(blobEntries) != 1 {
		t.Fatalf("expected 1 deduplicated blob file, got %d", len(blobEntries))
	}
	blobData, err := os.ReadFile(filepath.Join(blobsDir, blobEntries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(blobData, imgBytes) {
		t.Fatalf("blob file contents mismatch")
	}

	// Open keeps BlobRefs lazily unhydrated in RAM until BuildAPIContents/BuildContext needs active turns,
	// while still accounting for media tokens accurately in Stats().
	reopened, err := Open(store.FilePath())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	entries := reopened.Entries()
	if len(entries) != 2 || len(entries[0].BlobRefs) != 1 || entries[0].Content.Parts[1].InlineData != nil {
		t.Fatalf("expected Open to defer blob hydration: len=%d blobRefs=%v inline=%v",
			len(entries), entries[0].BlobRefs, entries[0].Content.Parts[1].InlineData)
	}
	if reopened.Stats().ContextTokens != store.Stats().ContextTokens {
		t.Fatalf("unhydrated stats mismatch: reopened=%d live=%d", reopened.Stats().ContextTokens, store.Stats().ContextTokens)
	}

	// Fork into a different session directory copies still-unhydrated blobs cleanly.
	otherDir := filepath.Join(t.TempDir(), "forked")
	forked, err := reopened.Fork(otherDir)
	if err != nil {
		t.Fatalf("Fork: %v", err)
	}
	forkedReopened, err := Open(forked.FilePath())
	if err != nil {
		t.Fatalf("Open forked: %v", err)
	}
	forkedAPI := forkedReopened.BuildAPIContents()
	if len(forkedAPI) != 1 || len(forkedAPI[0].Parts) != 4 || !bytes.Equal(forkedAPI[0].Parts[1].InlineData.Data, imgBytes) {
		t.Fatalf("forked session failed to copy/hydrate side-file image blob")
	}

	// BuildAPIContents lazily hydrates active entries, isolates mutable Text, and shares read-only InlineData.Data.
	apiContents := reopened.BuildAPIContents()
	if len(apiContents) != 1 || len(apiContents[0].Parts) != 4 { // 2 merged user turns x (text+image)
		t.Fatalf("unexpected merged API contents: %+v", apiContents)
	}
	if !bytes.Equal(apiContents[0].Parts[1].InlineData.Data, imgBytes) {
		t.Fatalf("lazily hydrated InlineData mismatch")
	}
	apiContents[0].Parts[0].Text = "HOOK_MUTATED_TEXT"
	if reopened.Entries()[0].Content.Parts[0].Text != "inspect this screenshot" {
		t.Fatalf("BuildAPIContents aliased mutable Text")
	}

	// Pre-compaction image blobs must stay unhydrated when BuildAPIContents only needs post-compaction history.
	if _, err := store.AppendCompaction(CompactionRecord{Summary: "compacted old image", TokensBefore: 600}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendContent(llm.UserContent("after compaction"), "", "", nil); err != nil {
		t.Fatal(err)
	}
	compReopened, err := Open(store.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	postCompAPI := compReopened.BuildAPIContents()
	if len(postCompAPI) != 1 || !strings.Contains(llm.ContentText(postCompAPI[0]), "after compaction") {
		t.Fatalf("unexpected post-compaction API contents: %+v", postCompAPI)
	}
	if compEntries := compReopened.Entries(); len(compEntries[0].BlobRefs) != 1 || compEntries[0].Content.Parts[1].InlineData != nil {
		t.Fatalf("pre-compaction blob should remain lazily unhydrated in RAM")
	}

	// Missing blob file on disk degrades gracefully to a text placeholder on hydration instead of failing.
	if err := os.Remove(filepath.Join(blobsDir, blobEntries[0].Name())); err != nil {
		t.Fatal(err)
	}
	degraded, err := Open(store.FilePath())
	if err != nil {
		t.Fatalf("Open with missing blob failed: %v", err)
	}
	// Undo compaction + post-compaction user turn so the missing-blob entry becomes active again.
	_, _ = degraded.UndoLastTurn()
	_, _ = degraded.UndoLastTurn()
	_ = degraded.BuildAPIContents()
	p1 := degraded.Entries()[0].Content.Parts[1]
	if p1.InlineData != nil || !strings.Contains(p1.Text, "missing attached image/png") {
		t.Fatalf("expected missing attachment placeholder, got %+v", p1)
	}
}

func TestForEachEntryAndListSessionsSummaryCache(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")

	s, err := New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendContent(llm.UserContent("first prompt"), "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendContent(genai.NewContentFromText("first reply", genai.RoleModel), "gemini-2.5-pro", "stop", nil); err != nil {
		t.Fatal(err)
	}

	// Verify ForEachEntry visits all entries in order and respects early stop.
	var visited []EntryType
	s.ForEachEntry(func(e Entry) bool {
		visited = append(visited, e.Type)
		return true
	})
	if len(visited) != 2 || visited[0] != EntryContent || visited[1] != EntryContent {
		t.Fatalf("unexpected ForEachEntry visit sequence: %v", visited)
	}
	count := 0
	s.ForEachEntry(func(e Entry) bool {
		count++
		return false
	})
	if count != 1 {
		t.Fatalf("expected ForEachEntry early stop at 1, got %d", count)
	}

	// Verify ListSessions populates cache and refreshes automatically when the file grows.
	list1, err := ListSessions(dir, sessDir)
	if err != nil || len(list1) != 1 || list1[0].MessageCount != 2 || list1[0].Preview != "first prompt" {
		t.Fatalf("unexpected first ListSessions result: %+v (err=%v)", list1, err)
	}

	if _, err := s.AppendContent(llm.UserContent("second prompt"), "", "", nil); err != nil {
		t.Fatal(err)
	}
	list2, err := ListSessions(dir, sessDir)
	if err != nil || len(list2) != 1 || list2[0].MessageCount != 3 {
		t.Fatalf("expected cache invalidation on append (3 msgs), got %+v (err=%v)", list2, err)
	}
}

func TestRewindToAndForkAtWithParentMetadata(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")

	s, err := New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	u1ID, _ := s.AppendContent(llm.UserContent("turn one"), "", "", nil)
	m1ID, _ := s.AppendContent(&genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "edit", Args: map[string]any{"path": "a.go"}}},
		},
	}, "gemini-2.5-pro", "stop", nil)
	_, _ = s.AppendContent(genai.NewContentFromParts([]*genai.Part{
		llm.NewFunctionResponsePart(&genai.FunctionCall{ID: "c1", Name: "edit"}, "ok", nil),
	}, genai.RoleUser), "", "", nil)
	u2ID, _ := s.AppendContent(llm.UserContent("turn two"), "", "", nil)
	_, _ = s.AppendContent(genai.NewContentFromText("reply two", genai.RoleModel), "gemini-2.5-pro", "stop", nil)
	_, _ = s.AppendContent(llm.UserContent("turn three"), "", "", nil)
	_, _ = s.AppendContent(genai.NewContentFromText("reply three", genai.RoleModel), "gemini-2.5-pro", "stop", nil)

	// 1. ForkAt(m1ID, CutAfter) keeps m1 AND its paired FunctionResponse (3 entries total).
	branchAfterTool, restored, err := s.ForkAt(m1ID, CutAfter, sessDir)
	if err != nil {
		t.Fatalf("ForkAt CutAfter failed: %v", err)
	}
	if restored != "" {
		t.Fatalf("expected empty restoredText for CutAfter, got %q", restored)
	}
	if branchAfterTool.ParentID() != s.ID() || branchAfterTool.BranchFromID() != m1ID {
		t.Fatalf("unexpected branch parent metadata: parent=%q from=%q", branchAfterTool.ParentID(), branchAfterTool.BranchFromID())
	}
	if len(branchAfterTool.Entries()) != 3 {
		t.Fatalf("expected 3 entries (u1 + m1 + toolResp) in branch, got %d", len(branchAfterTool.Entries()))
	}
	reopenedBranch, err := Open(branchAfterTool.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if reopenedBranch.ParentID() != s.ID() || reopenedBranch.BranchFromID() != m1ID {
		t.Fatalf("branch header metadata lost on reopen: parent=%q from=%q", reopenedBranch.ParentID(), reopenedBranch.BranchFromID())
	}

	// 2. ForkAt(u2ID, CutBefore) copies prefix before turn two and returns turn two text for editing.
	branchBeforeU2, restoredU2, err := s.ForkAt(u2ID, CutBefore, sessDir)
	if err != nil {
		t.Fatalf("ForkAt CutBefore failed: %v", err)
	}
	if restoredU2 != "turn two" || len(branchBeforeU2.Entries()) != 3 {
		t.Fatalf("unexpected CutBefore fork: restored=%q len=%d", restoredU2, len(branchBeforeU2.Entries()))
	}

	// 3. InspectRewind and RewindTo on original session detect side effects accurately.
	isMut := func(c *genai.FunctionCall) bool { return c != nil && c.Name != "read" }
	prevU2, err := s.InspectRewind(u2ID, CutBefore, isMut)
	if err != nil || prevU2.RemovedEntries != 4 || prevU2.HadSideEffects || prevU2.RestoredText != "turn two" {
		t.Fatalf("unexpected InspectRewind(u2): %+v err=%v", prevU2, err)
	}
	prevU1, err := s.InspectRewind(u1ID, CutBefore, isMut)
	if err != nil || prevU1.RemovedEntries != 7 || !prevU1.HadSideEffects {
		t.Fatalf("expected HadSideEffects=true when rewinding past edit tool, got %+v err=%v", prevU1, err)
	}

	rw, err := s.RewindTo(u2ID, CutBefore, isMut)
	if err != nil || rw.RemovedEntries != 4 || rw.RestoredText != "turn two" {
		t.Fatalf("unexpected RewindTo(u2): %+v err=%v", rw, err)
	}
	reopenedOrig, err := Open(s.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if len(reopenedOrig.Entries()) != 3 {
		t.Fatalf("expected 3 entries after rewind on disk, got %d", len(reopenedOrig.Entries()))
	}
}

func TestSessionMetaRenamePinDeleteAndSearch(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")

	sA, err := New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sA.AppendContent(llm.UserContent("alpha kubernetes config"), "", "", nil)
	statBefore, err := os.Stat(sA.FilePath())
	if err != nil {
		t.Fatal(err)
	}

	time.Sleep(15 * time.Millisecond)
	sB, err := New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sB.AppendContent(llm.UserContent("beta postgres schema"), "", "", nil)
	bashEntryID, _ := sB.AppendBash(BashRecord{Command: "echo unique_needle_42", Output: "unique_needle_42"})

	// Rename & pin older session A without modifying its JSONL file ModTime.
	title := "K8s Setup"
	pin := true
	if _, err := UpdateSessionMeta(dir, sessDir, sA.ID(), &title, &pin); err != nil {
		t.Fatal(err)
	}
	statAfter, err := os.Stat(sA.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if !statAfter.ModTime().Equal(statBefore.ModTime()) {
		t.Fatalf("expected meta.json rename/pin not to alter JSONL ModTime")
	}

	// ListSessions sorts pinned session A ahead of newer session B.
	list, err := ListSessions(dir, sessDir)
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 sessions, got %+v err=%v", list, err)
	}
	if list[0].ID != sA.ID() || !list[0].Pinned || list[0].Title != "K8s Setup" {
		t.Fatalf("expected pinned renamed session A first, got %+v", list[0])
	}

	// Cross-session search finds bash output by EntryID and custom title match.
	hits, err := SearchSessions(context.Background(), dir, sessDir, "unique_needle_42", 10)
	if err != nil || len(hits) != 1 || hits[0].Summary.ID != sB.ID() || len(hits[0].Matches) == 0 || hits[0].Matches[0].EntryID != bashEntryID {
		t.Fatalf("unexpected bash search hits: %+v err=%v", hits, err)
	}
	titleHits, err := SearchSessions(context.Background(), dir, sessDir, "k8s setup", 10)
	if err != nil || len(titleHits) != 1 || titleHits[0].Summary.ID != sA.ID() {
		t.Fatalf("unexpected title search hits: %+v err=%v", titleHits, err)
	}

	// DeleteSession removes B from disk and list.
	deletedID, err := DeleteSession(dir, sessDir, sB.ID())
	if err != nil || deletedID != sB.ID() {
		t.Fatalf("DeleteSession failed: id=%q err=%v", deletedID, err)
	}
	afterDel, err := ListSessions(dir, sessDir)
	if err != nil || len(afterDel) != 1 || afterDel[0].ID != sA.ID() {
		t.Fatalf("expected only session A after delete, got %+v err=%v", afterDel, err)
	}
}

func TestMetaCacheInvalidatesOnUpdateAndExternalChange(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")

	title1 := "Initial Title"
	pinTrue := true
	if _, err := UpdateSessionMeta(dir, sessDir, "s1", &title1, &pinTrue); err != nil {
		t.Fatal(err)
	}
	got := GetSessionMeta(dir, sessDir, "s1")
	if got.Title != "Initial Title" || !got.Pinned {
		t.Fatalf("unexpected cached meta after update: %+v", got)
	}

	// Simulate an external process rewriting meta.json with different size/mtime.
	metaPath := filepath.Join(sessDir, metaFileName)
	extData := []byte("{\n  \"s1\": {\"title\": \"External Title Revised\", \"pinned\": false}\n}\n")
	if err := os.WriteFile(metaPath, extData, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(metaPath, future, future)

	got2 := GetSessionMeta(dir, sessDir, "s1")
	if got2.Title != "External Title Revised" || got2.Pinned {
		t.Fatalf("expected cache invalidation on external write, got %+v", got2)
	}

	// Removing meta.json clears cache cleanly.
	if err := os.Remove(metaPath); err != nil {
		t.Fatal(err)
	}
	got3 := GetSessionMeta(dir, sessDir, "s1")
	if got3.Title != "" || got3.Pinned {
		t.Fatalf("expected empty meta after removal, got %+v", got3)
	}
}

func TestSearchSessionsPrefilterEscapedCharsCJKAndTrueHitCount(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")

	// Create 4 sessions in order to test parallel scan ordering + true hit counts + JSON-escaped queries.
	var ids []string
	for i := 0; i < 4; i++ {
		if i > 0 {
			time.Sleep(15 * time.Millisecond)
		}
		s, err := New(dir, sessDir)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID())
		if i == 1 {
			// 6 matching entries in one session: snippets capped at 3, HitCount must be 6.
			for k := 0; k < 6; k++ {
				_, _ = s.AppendContent(llm.UserContent("row with needle_hit occurrence"), "", "", nil)
			}
			// JSON-escaped characters (<, >, &, ") and mixed CJK + ASCII text.
			_, _ = s.AppendContent(llm.UserContent(`guard: if a < b && c > "d"`), "", "", nil)
			_, _ = s.AppendContent(llm.UserContent("重构架构 Architecture 设计"), "", "", nil)
		} else {
			_, _ = s.AppendContent(llm.UserContent("common_parallel_token in session"), "", "", nil)
		}
	}

	// 1. True HitCount > 3 while snippets stay capped at 3.
	hits, err := SearchSessions(context.Background(), dir, sessDir, "NEEDLE_HIT", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Summary.ID != ids[1] {
		t.Fatalf("expected single hit in session 1, got %+v", hits)
	}
	if len(hits[0].Matches) != maxSnippetsPerSession {
		t.Fatalf("expected %d snippets, got %d", maxSnippetsPerSession, len(hits[0].Matches))
	}
	if hits[0].HitCount != 6 {
		t.Fatalf("expected true HitCount=6 (not capped at 3), got %d", hits[0].HitCount)
	}

	// 2. JSON-escaped query (<, >, &, ") must fall back cleanly without false negatives.
	escHits, err := SearchSessions(context.Background(), dir, sessDir, `a < b && c > "d"`, 10)
	if err != nil || len(escHits) != 1 || escHits[0].Summary.ID != ids[1] {
		t.Fatalf("expected escaped-char query to match session 1, got %+v err=%v", escHits, err)
	}

	// 3. Mixed CJK + ASCII case-insensitive search.
	cjkHits, err := SearchSessions(context.Background(), dir, sessDir, "架构 arch", 10)
	if err != nil || len(cjkHits) != 1 || cjkHits[0].Summary.ID != ids[1] {
		t.Fatalf("expected mixed CJK+ASCII query to match session 1, got %+v err=%v", cjkHits, err)
	}

	// 4. Parallel search across multiple sessions preserves deterministic newest-first order.
	parHits, err := SearchSessions(context.Background(), dir, sessDir, "common_parallel_token", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(parHits) != 3 || parHits[0].Summary.ID != ids[3] || parHits[1].Summary.ID != ids[2] || parHits[2].Summary.ID != ids[0] {
		t.Fatalf("expected newest-first order [%s %s %s], got %+v", ids[3], ids[2], ids[0], parHits)
	}
}

func TestSearchSessionsEarlyStopAndContainsFoldASCII(t *testing.T) {
	cases := []struct {
		haystack string
		needle   string
		want     bool
	}{
		{"anything", "", true},
		{"", "a", false},
		{"AbC", "abc", true},
		{"xxAxAbC", "abc", true},
		{"prefix_Token", "token", true},
		{"Token_suffix", "token", true},
		{"ab", "abc", false},
		{"xxabxx", "abc", false},
	}
	for _, tc := range cases {
		if got := containsFoldASCII([]byte(tc.haystack), tc.needle); got != tc.want {
			t.Fatalf("containsFoldASCII(%q, %q) = %v, want %v", tc.haystack, tc.needle, got, tc.want)
		}
	}

	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	var ids []string
	base := time.Now().Add(-20 * time.Minute)
	for i := 0; i < 10; i++ {
		s, err := New(dir, sessDir)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID())
		if i%2 == 0 {
			_, _ = s.AppendContent(llm.UserContent("early_stop_marker"), "", "", nil)
		} else {
			_, _ = s.AppendContent(llm.UserContent("unrelated"), "", "", nil)
		}
		ts := base.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(s.FilePath(), ts, ts)
	}

	hits, err := SearchSessions(context.Background(), dir, sessDir, "early_stop_marker", 3)
	if err != nil {
		t.Fatal(err)
	}
	// Matching sessions in chronological creation order are 0,2,4,6,8 -> newest 3 must be 8,6,4.
	if len(hits) != 3 || hits[0].Summary.ID != ids[8] || hits[1].Summary.ID != ids[6] || hits[2].Summary.ID != ids[4] {
		t.Fatalf("expected deterministic newest 3 hits [%s %s %s], got %+v", ids[8], ids[6], ids[4], hits)
	}
}

func TestBoundedSummaryAndMetaCacheEviction(t *testing.T) {
	summaryCacheMu.Lock()
	clear(summaryCache)
	summaryCacheOrder = nil
	for i := 0; i < maxSummaryCacheEntries+5; i++ {
		k := filepath.Join("/tmp/sum", strings.Repeat("a", 1+i%5), time.Unix(int64(i), 0).Format("150405")+string(rune('a'+i%26)))
		// Ensure distinct keys
		k = k + "-" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		putCachedSummaryLocked(k, cachedSessionSummary{size: int64(i)})
	}
	sumLen := len(summaryCache)
	clear(summaryCache)
	summaryCacheOrder = nil
	summaryCacheMu.Unlock()
	if sumLen != maxSummaryCacheEntries {
		t.Fatalf("expected bounded summaryCache len=%d, got %d", maxSummaryCacheEntries, sumLen)
	}

	metaCacheMu.Lock()
	clear(metaCache)
	metaCacheOrder = nil
	for i := 0; i < maxMetaCacheEntries+5; i++ {
		k := "/tmp/meta/" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		putMetaCacheLocked(k, cachedMetaFile{size: int64(i)})
	}
	metaLen := len(metaCache)
	clear(metaCache)
	metaCacheOrder = nil
	metaCacheMu.Unlock()
	if metaLen != maxMetaCacheEntries {
		t.Fatalf("expected bounded metaCache len=%d, got %d", maxMetaCacheEntries, metaLen)
	}
}

func TestSnippetKeepsWholeWords(t *testing.T) {
	long := "The first words are far away from here. The switch cancels the stale refresh before it lands, then the list loads once more for the new folder."
	for _, tc := range []struct{ text, query, want string }{
		{long, "refresh", "…from here. The switch cancels the stale refresh before it lands, then the list loads once…"},
		{long, "the first", "The first words are far away from here. The switch…"},
		{long, "new folder", "…then the list loads once more for the new folder."},
		{"a short line", "short", "a short line"},
		{strings.Repeat("前", 60) + "重构" + strings.Repeat("后", 60), "重构",
			"…" + strings.Repeat("前", snippetContextRunes) + "重构" + strings.Repeat("后", snippetContextRunes) + "…"},
		{strings.Repeat("前", 60) + " Go 重构 UI " + strings.Repeat("后", 60), "重构",
			"…" + strings.Repeat("前", snippetContextRunes-4) + " Go 重构 UI " + strings.Repeat("后", snippetContextRunes-4) + "…"},
	} {
		got := buildSnippet(tc.text, strings.Index(strings.ToLower(tc.text), tc.query), len(tc.query))
		if got != tc.want {
			t.Errorf("snippet for %q:\n got %q\nwant %q", tc.query, got, tc.want)
		}
	}
}
