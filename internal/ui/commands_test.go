package ui

import (
	"context"
	"iter"
	"strings"
	"testing"
	"time"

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

func TestTUIMultiLinePasteDoesNotSplitPrompts(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	// 1. Simulate Windows coninput unbracketed rapid paste with multiple newlines (including trailing newline).
	m := newTUIModel(rt, "")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	_ = m.View()

	pasted := "first line\nsecond line\nthird line\n"
	for _, r := range pasted {
		if r == '\n' {
			m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		} else {
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		_ = m.View()
	}
	if m.running {
		t.Fatalf("rapid multi-line paste prematurely submitted a prompt")
	}

	// Flush paste burst once quiet window passes.
	m.lastKeyAt = time.Now().Add(-200 * time.Millisecond)
	m.Update(pasteBurstCheckMsg{})
	if m.inPasteBurst {
		t.Fatalf("expected paste burst to flush after quiet window")
	}
	if m.composer.Value() != pasted {
		t.Fatalf("expected full pasted text %q, got %q", pasted, m.composer.Value())
	}

	// Intentional Enter submits as ONE prompt.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.pendingEnter {
		t.Fatalf("expected pendingEnter after intentional Enter")
	}
	m.Update(submitEnterMsg{seq: m.enterSeq})
	if !m.running {
		t.Fatalf("expected prompt to submit after debounce")
	}
	if len(m.items) != 1 || m.items[0].text != strings.TrimSpace(pasted) {
		t.Fatalf("expected single submitted user prompt, got %+v", m.items)
	}

	// 2. Esc immediately aborts an in-progress paste burst.
	mAbort := newTUIModel(rt, "")
	mAbort.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	for _, r := range "abcdefg\nhijkl" {
		if r == '\n' {
			mAbort.Update(tea.KeyMsg{Type: tea.KeyEnter})
		} else {
			mAbort.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
	}
	if !mAbort.inPasteBurst {
		t.Fatalf("expected inPasteBurst=true")
	}
	mAbort.Update(tea.KeyMsg{Type: tea.KeyEscape})
	if mAbort.inPasteBurst || mAbort.pasteBuf.Len() != 0 {
		t.Fatalf("expected Esc to immediately cancel paste burst and clear buffer")
	}

	// 3. Large 10,000-character unbracketed paste with View() per event must stay fast (O(1) per char).
	mBig := newTUIModel(rt, "")
	mBig.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	_ = mBig.View()
	chunk := strings.Repeat("0123456789abcdef\n", 600) // 10,200 chars, 600 lines
	start := time.Now()
	for _, r := range chunk {
		if r == '\n' {
			mBig.Update(tea.KeyMsg{Type: tea.KeyEnter})
		} else {
			mBig.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		_ = mBig.View()
	}
	mBig.lastKeyAt = time.Now().Add(-200 * time.Millisecond)
	mBig.Update(pasteBurstCheckMsg{})
	elapsed := time.Since(start)
	if elapsed > 1*time.Second {
		t.Fatalf("10k-char paste took too long: %s", elapsed)
	}
	if mBig.composer.Value() != chunk {
		t.Fatalf("expected 10k-char paste length %d, got %d", len(chunk), len(mBig.composer.Value()))
	}

	// 4. Bracketed paste > 100 lines (beyond textarea's default MaxHeight=99).
	m2 := newTUIModel(rt, "")
	m2.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	lines := make([]string, 150)
	for i := range lines {
		lines[i] = "line"
	}
	bigPaste := strings.Join(lines, "\r\n")
	m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(bigPaste), Paste: true})
	if m2.running {
		t.Fatalf("bracketed paste should never submit")
	}
	if gotLines := strings.Count(m2.composer.Value(), "\n") + 1; gotLines != 150 {
		t.Fatalf("expected all 150 lines preserved without truncation, got %d", gotLines)
	}
	if m2.composerHeight != 6 {
		t.Fatalf("expected composer height capped at 6, got %d", m2.composerHeight)
	}
}
