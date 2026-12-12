package ui

import (
	"context"
	"iter"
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

	// /model switch by index.
	out := HandleSlashCommand(rt, "model", "2")
	if out.Err != nil || rt.Model() != "gemini-2.5-flash" {
		t.Fatalf("expected gemini-2.5-flash, got model=%q err=%v", rt.Model(), out.Err)
	}

	// /thinking switch.
	out = HandleSlashCommand(rt, "thinking", "high")
	if out.Err != nil || rt.ThinkingLevel() != llm.ThinkingHigh {
		t.Fatalf("expected thinking high, got %q err=%v", rt.ThinkingLevel(), out.Err)
	}

	// /stats output.
	out = HandleSlashCommand(rt, "stats", "")
	if out.Err != nil || !strings.Contains(out.Notice, "gemini-2.5-flash") {
		t.Fatalf("unexpected /stats output: %+v", out)
	}

	// /clear starts a new session.
	prevID := rt.Store().ID()
	out = HandleSlashCommand(rt, "clear", "")
	if out.Err != nil || out.Action != ActionReloadHistory || rt.Store().ID() == prevID {
		t.Fatalf("expected new session on /clear, got %+v", out)
	}
}
