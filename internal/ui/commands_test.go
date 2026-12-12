package ui

import (
	"context"
	"iter"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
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

func TestTUIComposerAutoHeight(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	m := newTUIModel(rt, "")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// Empty composer should be 1 row with a single prompt arrow.
	if m.composerHeight != 1 {
		t.Fatalf("expected initial composerHeight=1, got %d", m.composerHeight)
	}
	if lines := strings.Split(m.composer.View(), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 rendered line when empty, got %d:\n%s", len(lines), m.composer.View())
	}

	// Typing text and pressing Alt+Enter should grow to 2 rows with both lines visible and only one › prompt.
	m.composer.SetValue("line 1")
	m.composer.CursorEnd()
	m.Update(tea.KeyMsg{Type: tea.KeyEnter, Alt: true})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("line 2")})
	if m.composerHeight != 2 {
		t.Fatalf("expected composerHeight=2 after Alt+Enter, got %d", m.composerHeight)
	}
	view := m.composer.View()
	if !strings.Contains(view, "line 1") || !strings.Contains(view, "line 2") {
		t.Fatalf("expected both lines visible after Alt+Enter:\n%s", view)
	}
	if strings.Count(view, "›") != 1 {
		t.Fatalf("expected prompt › only on first line, got:\n%s", view)
	}
}
