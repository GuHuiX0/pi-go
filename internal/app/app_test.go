package app

import (
	"bytes"
	"context"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/llm"
	"pi-go/internal/session"
	"pi-go/internal/tool"
)

func noopStream(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
	return func(yield func(*genai.GenerateContentResponse, error) bool) {}
}

func TestParseInput(t *testing.T) {
	cases := []struct {
		in      string
		kind    InputKind
		command string
		args    string
	}{
		{"hello world", InputPrompt, "", ""},
		{"/model gemini-2.5-flash", InputSlash, "model", "gemini-2.5-flash"},
		{"/COMPACT focus on tests", InputSlash, "compact", "focus on tests"},
		{"!git status", InputBashContext, "git status", ""},
		{"!!ls -la", InputBashExcluded, "ls -la", ""},
	}
	for _, tc := range cases {
		got := ParseInput(tc.in)
		if got.Kind != tc.kind || got.Command != tc.command || got.Args != tc.args {
			t.Fatalf("ParseInput(%q) = %+v, want kind=%v cmd=%q args=%q", tc.in, got, tc.kind, tc.command, tc.args)
		}
	}
}

func TestSlashCommands(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	out := HandleSlashCommand(rt, "model", "2")
	if out.Err != nil || rt.Model() != "gemini-2.5-flash" {
		t.Fatalf("expected gemini-2.5-flash, got model=%q err=%v", rt.Model(), out.Err)
	}

	out = HandleSlashCommand(rt, "thinking", "high")
	if out.Err != nil || rt.ThinkingLevel() != llm.ThinkingHigh {
		t.Fatalf("expected thinking high, got %q err=%v", rt.ThinkingLevel(), out.Err)
	}

	out = HandleSlashCommand(rt, "stats", "")
	if out.Err != nil || !strings.Contains(out.Notice, "gemini-2.5-flash") {
		t.Fatalf("unexpected /stats output: %+v", out)
	}

	prevID := rt.Store().ID()
	out = HandleSlashCommand(rt, "clear", "")
	if out.Err != nil || out.Action != ActionReloadHistory || rt.Store().ID() == prevID {
		t.Fatalf("expected new session on /clear, got %+v", out)
	}
}

func TestBuildUserContentWithImagesAndUploads(t *testing.T) {
	dir := t.TempDir()
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x01, 0x02}
	if err := os.WriteFile(filepath.Join(dir, "ui.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "my diagram.webp"), []byte("RIFFWEBP"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	prompt := `Compare @ui.png, @ui.png and @"my diagram.webp" with @main.go (contact dev@ui.png)`
	uploads := []ImageUpload{
		{Name: "clip.png", MIMEType: "image/png; charset=binary", Data: []byte("CLIPPNG")},
		{Name: "bad.svg", MIMEType: "image/svg+xml", Data: []byte("<svg/>")},
	}
	content, labels, warnings := BuildUserContentWithImages(dir, prompt, uploads...)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "image/svg+xml") {
		t.Fatalf("expected 1 unsupported-type warning, got %v", warnings)
	}
	if content.Role != genai.RoleUser {
		t.Fatalf("expected RoleUser, got %q", content.Role)
	}
	if len(content.Parts) != 4 {
		t.Fatalf("expected 4 parts (text + 2 @file images + 1 uploaded image), got %d", len(content.Parts))
	}
	if content.Parts[0].Text != prompt {
		t.Fatalf("text part mismatch: %q", content.Parts[0].Text)
	}
	if content.Parts[1].InlineData == nil || !bytes.Equal(content.Parts[1].InlineData.Data, pngBytes) {
		t.Fatalf("unexpected png InlineData part: %+v", content.Parts[1].InlineData)
	}
	if content.Parts[3].InlineData == nil || content.Parts[3].InlineData.MIMEType != "image/png" || !bytes.Equal(content.Parts[3].InlineData.Data, []byte("CLIPPNG")) {
		t.Fatalf("unexpected uploaded InlineData part: %+v", content.Parts[3].InlineData)
	}
	if len(labels) != 3 || !strings.Contains(labels[2], "clip.png") {
		t.Fatalf("unexpected image labels: %v", labels)
	}
}

func TestGitIgnoreAwareFileIndex(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available on PATH")
	}
	dir := t.TempDir()
	initCmd := exec.Command("git", "-C", dir, "init", "-q")
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, string(out))
	}

	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "*.secret\nignored_dir/\n")
	write("keep.go", "package keep\n")
	write("leak.secret", "hidden\n")
	write("ignored_dir/noise.txt", "hidden\n")

	var cache FileIndexCache
	matched := cache.Match(dir, "keep", 10)
	if len(matched) != 1 || matched[0] != "keep.go" {
		t.Fatalf("expected keep.go from FileIndexCache.Match, got %v", matched)
	}
	files := ListWorkspaceFiles(dir, MaxAutocompleteFiles, MaxAutocompleteDepth)
	names := make(map[string]bool, len(files))
	for _, f := range files {
		names[f.Path] = true
	}
	if !names["keep.go"] {
		t.Fatalf("expected keep.go in git workspace index, got %+v", names)
	}
	if names["leak.secret"] || names["ignored_dir/noise.txt"] {
		t.Fatalf("expected .gitignore files excluded from autocomplete index, got %+v", names)
	}
}

func TestMatchFilePathsEmptyQuerySelection(t *testing.T) {
	raw := []string{
		"internal/web/static/transcript.js",
		"README.md",
		"go.mod",
		"a.go",
		"b.go",
		"cmd/pi/main.go",
		"main.go",
		"go.sum",
	}
	indexed := make([]IndexedFile, len(raw))
	for i, p := range raw {
		indexed[i] = makeIndexedFile(p)
	}
	got := MatchFilePaths(indexed, "", 4)
	want := []string{"a.go", "b.go", "go.mod", "go.sum"}
	if len(got) != len(want) {
		t.Fatalf("MatchFilePaths empty query len=%d, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("MatchFilePaths[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}
