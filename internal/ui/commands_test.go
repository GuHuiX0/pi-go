package ui

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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

	if m.composerHeight != 1 {
		t.Fatalf("expected initial composerHeight=1, got %d", m.composerHeight)
	}
	if lines := strings.Split(m.composer.View(), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 rendered line when empty, got %d:\n%s", len(lines), m.composer.View())
	}
	// Verify composer box spans the exact terminal width (symmetric left/right edges).
	rendered := strings.Split(m.View().Content, "\n")
	for _, line := range rendered {
		if strings.HasPrefix(line, "╭") || strings.Contains(line, "╭") {
			if w := lipgloss.Width(line); w != 100 {
				t.Fatalf("expected composer top border width 100, got %d", w)
			}
		}
	}

	// Shift+Enter inserts a newline and grows composer cleanly to 2 rows with › only on line 0.
	m.composer.SetValue("line 1")
	m.composer.CursorEnd()
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	m.Update(tea.KeyPressMsg{Code: '2', Text: "line 2"})
	if m.composerHeight != 2 {
		t.Fatalf("expected composerHeight=2 after Shift+Enter, got %d", m.composerHeight)
	}
	view := m.composer.View()
	if !strings.Contains(view, "line 1") || !strings.Contains(view, "line 2") {
		t.Fatalf("expected both lines visible after Shift+Enter:\n%s", view)
	}
	if strings.Count(view, "›") != 1 {
		t.Fatalf("expected prompt › only on first line, got:\n%s", view)
	}
}

func TestTUINativePasteMsgAndCollapsedPill(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	// 1. Short multi-line paste (<= 5 lines) inserts inline without submitting.
	m := newTUIModel(rt, "")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(tea.PasteMsg{Content: "a\r\nb\r\nc"})
	if m.running {
		t.Fatalf("PasteMsg must not submit")
	}
	if m.composer.Value() != "a\nb\nc" {
		t.Fatalf("expected inline short paste, got %q", m.composer.Value())
	}

	// 2. Long paste (> 5 lines) collapses to a single-line pill and expands to full text on Enter.
	m2 := newTUIModel(rt, "")
	m2.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	longLines := make([]string, 150)
	for i := range longLines {
		longLines[i] = "log entry line"
	}
	longText := strings.Join(longLines, "\r\n")
	m2.Update(tea.PasteMsg{Content: longText})
	if m2.running {
		t.Fatalf("long PasteMsg must not submit")
	}
	if m2.composerHeight != 1 {
		t.Fatalf("expected collapsed paste pill to stay 1 row tall, got %d", m2.composerHeight)
	}
	if !strings.Contains(m2.composer.Value(), "[Pasted #1 · 150 lines]") {
		t.Fatalf("expected collapsed paste pill, got %q", m2.composer.Value())
	}

	// User can add text after the pill and press Enter to submit expanded prompt.
	m2.composer.InsertString(" summarize this")
	m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m2.running {
		t.Fatalf("expected Enter to submit")
	}
	expectedFull := strings.Join(longLines, "\n") + " summarize this"
	if len(m2.items) != 1 || m2.items[0].text != expectedFull {
		t.Fatalf("expected expanded full prompt of %d bytes, got len=%d", len(expectedFull), len(m2.items[0].text))
	}
}

func TestUTF8SafeUITruncation(t *testing.T) {
	cjk := "你好世界这是一个非常长的中文字符串用于测试截断"
	got := truncateOneLine(cjk, 10)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 10 || !strings.HasSuffix(got, "...") {
		t.Fatalf("truncateOneLine invalid: %q (runes=%d)", got, utf8.RuneCountInString(got))
	}
	// Edge case: maxLen <= 3 must not panic.
	if small := truncateOneLine(cjk, 2); !utf8.ValidString(small) || utf8.RuneCountInString(small) != 2 {
		t.Fatalf("truncateOneLine(maxLen=2) invalid: %q", small)
	}

	left := truncateLeftRunes("/Users/开发者/非常长的目录名称/项目源码/pi-go", 14)
	if !utf8.ValidString(left) || utf8.RuneCountInString(left) != 14 || !strings.HasPrefix(left, "...") {
		t.Fatalf("truncateLeftRunes invalid: %q (runes=%d)", left, utf8.RuneCountInString(left))
	}
	if smallLeft := truncateLeftRunes(cjk, 2); !utf8.ValidString(smallLeft) || utf8.RuneCountInString(smallLeft) != 2 {
		t.Fatalf("truncateLeftRunes(maxRunes=2) invalid: %q", smallLeft)
	}
}

func TestTUIUpdateStreamingThrottleAndRenderCache(t *testing.T) {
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
	m.running = true

	// Seed a finished user item and render once to populate its cache.
	m.items = append(m.items, chatItem{kind: itemUser, text: "hello"})
	m.refreshViewport()
	if !m.items[0].cache.valid {
		t.Fatalf("expected finished user item to be cached")
	}
	if len(m.items[0].cache.lines) == 0 || !strings.HasPrefix(m.items[0].cache.lines[0], " ") {
		t.Fatalf("expected horizontal item padding to be cached per item, got %q", m.items[0].cache.lines)
	}
	// Replace cached lines with sentinel to prove streaming does not re-render finished items.
	m.items[0].cache.lines = []string{"SENTINEL_CACHED_USER"}

	// Rapid streaming deltas right after refresh should coalesce via viewportPending/viewportDirty.
	_, cmd1 := m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventThoughtDelta, Delta: "deep reasoning"}})
	if !m.viewportDirty || !m.viewportPending || cmd1 == nil {
		t.Fatalf("expected rapid delta to throttle redraw: dirty=%v pending=%v cmd=%v", m.viewportDirty, m.viewportPending, cmd1 != nil)
	}
	// Second rapid delta should coalesce without scheduling another flush timer.
	_, cmd2 := m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventTextDelta, Delta: "Hello "}})
	if cmd2 != nil {
		t.Fatalf("expected coalesced delta not to schedule duplicate flush timer")
	}
	m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventTextDelta, Delta: "world!"}})

	// Flush tick updates viewport with accumulated text while reusing finished item 0's cache.
	m.Update(flushViewportMsg{})
	if m.viewportDirty || m.viewportPending {
		t.Fatalf("expected flushViewportMsg to clear dirty/pending flags")
	}
	vpView := m.viewport.View()
	if !strings.Contains(vpView, "SENTINEL_CACHED_USER") {
		t.Fatalf("expected finished item 0 to reuse cached render")
	}
	if !strings.Contains(vpView, "Hello world!") {
		t.Fatalf("expected flushed streaming text in viewport, got:\n%s", vpView)
	}
	if m.items[1].cache.valid {
		t.Fatalf("streaming assistant item must not be cached before EventAssistantEnd")
	}

	// EventUsage should not trigger viewport dirty state.
	m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventUsage, Usage: &llm.Usage{TotalTokens: 42}}})
	if m.viewportDirty {
		t.Fatalf("EventUsage should not mark viewport dirty")
	}

	// EventAssistantEnd finalizes and caches the assistant item.
	m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventAssistantEnd}})
	if !m.items[1].isFinished() || !m.items[1].cache.valid {
		t.Fatalf("expected assistant item finalized and cached after EventAssistantEnd")
	}

	// Mutating a finished item via touch() invalidates its cached render.
	m.items[0].text = "updated prompt"
	m.items[0].touch()
	m.refreshViewport()
	if !strings.Contains(m.viewport.View(), "updated prompt") || strings.Contains(m.viewport.View(), "SENTINEL_CACHED_USER") {
		t.Fatalf("expected touch() to invalidate finished item cache:\n%s", m.viewport.View())
	}

	// Ctrl+T toggles showThinking and invalidates the cache key so thought body appears.
	m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	if !m.showThinking {
		t.Fatalf("expected Ctrl+T to enable showThinking")
	}
	if !strings.Contains(m.viewport.View(), "deep reasoning") {
		t.Fatalf("expected Ctrl+T to re-render with visible thinking:\n%s", m.viewport.View())
	}

	// runFinishedMsg with context.Canceled stops running and appends notice.
	m.Update(runFinishedMsg{err: context.Canceled})
	if m.running {
		t.Fatalf("expected running=false after runFinishedMsg")
	}
	if !strings.Contains(m.viewport.View(), "Cancelled.") {
		t.Fatalf("expected Cancelled notice in viewport:\n%s", m.viewport.View())
	}
}

func TestTUIUpdateToolLifecycleAndExpandToggle(t *testing.T) {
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
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m.running = true

	call := &genai.FunctionCall{ID: "c1", Name: "bash", Args: map[string]any{"command": "seq 1 20"}}
	m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventToolStart, CallKey: "c1", FunctionCall: call}})
	if len(m.items) != 1 || m.items[0].isFinished() || m.items[0].cache.valid {
		t.Fatalf("in-progress tool item must not be finished/cached")
	}

	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, "row-"+string(rune('A'+i-1)))
	}
	fullOut := strings.Join(lines, "\n")

	m.Update(agentEventMsg{ev: agent.Event{
		Kind:         agent.EventToolEnd,
		CallKey:      "c1",
		FunctionCall: call,
		ToolResult:   &tool.Result{Output: fullOut},
	}})
	if !m.items[0].isFinished() || !m.items[0].cache.valid {
		t.Fatalf("completed tool item should be cached")
	}
	collapsed := m.viewport.View()
	if !strings.Contains(collapsed, "earlier lines hidden") || strings.Contains(collapsed, "row-A") {
		t.Fatalf("expected collapsed tool snippet before Ctrl+O:\n%s", collapsed)
	}

	// Ctrl+O toggles expandTools and invalidates cached tool card.
	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	expanded := m.viewport.View()
	if strings.Contains(expanded, "earlier lines hidden") || !strings.Contains(expanded, "row-A") || !strings.Contains(expanded, "row-T") {
		t.Fatalf("expected Ctrl+O to show full tool output:\n%s", expanded)
	}
}

func TestTUIRunFinishedShowsUnemittedErrorWithoutDuplicating(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	// Case 1: runFinishedMsg carries a non-cancel error with no prior EventError -> must show notice.
	m := newTUIModel(rt, "")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.running = true
	m.Update(runFinishedMsg{err: errors.New("disk full")})
	if !strings.Contains(m.viewport.View(), "disk full") {
		t.Fatalf("expected fallback error notice in viewport, got:\n%s", m.viewport.View())
	}

	// Case 2: EventError already shown before runFinishedMsg -> must not duplicate.
	m2 := newTUIModel(rt, "")
	m2.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m2.running = true
	errBoom := errors.New("boom once")
	m2.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventError, Err: errBoom}})
	m2.Update(runFinishedMsg{err: errBoom})
	count := 0
	for _, it := range m2.items {
		if it.kind == itemNotice && it.isError && strings.Contains(it.text, "boom once") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 error notice, got %d", count)
	}
}

func TestTUIPasteExpansionSinglePassDeterministic(t *testing.T) {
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

	// Paste #1 literally contains Paste #2's placeholder token and Paste #1's own placeholder token.
	paste1 := "line1\nline2\nline3\n[Pasted #2 · 6 lines]\n[Pasted #1 · 6 lines]\nline6"
	paste2 := "a\nb\nc\nd\ne\nf"

	m.Update(tea.PasteMsg{Content: paste1})
	m.composer.InsertString(" | ")
	m.Update(tea.PasteMsg{Content: paste2})

	for i := 0; i < 20; i++ {
		got := m.expandPastes(m.composer.Value())
		want := paste1 + " | " + paste2
		if got != want {
			t.Fatalf("iteration %d: expandPastes self/cross-expanded:\ngot:  %q\nwant: %q", i, got, want)
		}
	}
}

func TestTUIStopActiveRunUnblocksFullStreamChannel(t *testing.T) {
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
	cancelled := make(chan struct{})
	m.startAsyncRun("Busy...", true, func(ctx context.Context, emit func(agent.Event)) error {
		// Overflow the 128-item channel with nobody reading; stopActiveRun must unblock and cancel cleanly.
		for i := 0; i < 300; i++ {
			emit(agent.Event{Kind: agent.EventTextDelta, Delta: "x"})
		}
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	})

	// Give goroutine time to fill the buffer and block on emit.
	time.Sleep(20 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		m.stopActiveRun()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("stopActiveRun hung waiting on blocked stream goroutine")
	}
	select {
	case <-cancelled:
	default:
		t.Fatalf("expected active run context to be cancelled on exit")
	}
}

func TestWrapLineUsesCellWidthAndWrapsTabs(t *testing.T) {
	// Tab-indented line has len=28 <= 30, but terminal cell width > 30 so it must wrap.
	tabbed := "\t\t\t\t\t\t" + "0123456789012345678901"
	wrapped := wrapLine(tabbed, 30)
	if !strings.Contains(wrapped, "\n") {
		t.Fatalf("expected tab-indented line to wrap at width 30, got %q", wrapped)
	}
	for _, line := range strings.Split(wrapped, "\n") {
		if w := lipgloss.Width(line); w > 30 {
			t.Fatalf("wrapped line exceeds width 30 (got %d): %q", w, line)
		}
	}

	// Short CJK line: byte length (36) > width (30), but cell width (24) <= 30 -> returned unchanged without wrapping.
	cjk := "中文测试文本一共十二个字" // 12 runes, 36 bytes, 24 display cells
	if got := wrapLine(cjk, 30); got != cjk {
		t.Fatalf("expected CJK line within cell width 30 to stay unwrapped, got %q", got)
	}
}

func TestTUISteeringQueueWhileRunning(t *testing.T) {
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
	m.running = true
	m.runningPrompt = true

	// User types and submits follow-up steering while a prompt run is active.
	m.composer.SetValue("skip slow benchmarks")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.composer.Value() != "" {
		t.Fatalf("expected composer cleared after queueing steering, got %q", m.composer.Value())
	}
	if rt.PendingSteering() != 1 || len(m.queuedSteering) != 1 {
		t.Fatalf("expected 1 queued steering message, got rt=%d ui=%d", rt.PendingSteering(), len(m.queuedSteering))
	}
	if !strings.Contains(m.View().Content, "queued(1)") {
		t.Fatalf("expected queued badge in status line:\n%s", m.View().Content)
	}

	// EventSteeringInjected moves the queued item into the transcript.
	m.Update(agentEventMsg{ev: agent.Event{
		Kind:    agent.EventSteeringInjected,
		Content: llm.UserContent("skip slow benchmarks"),
	}})
	if len(m.queuedSteering) != 0 {
		t.Fatalf("expected queuedSteering drained after injection, got %d", len(m.queuedSteering))
	}
	if !strings.Contains(m.viewport.View(), "skip slow benchmarks") {
		t.Fatalf("expected injected steering shown in transcript:\n%s", m.viewport.View())
	}

	// Cancelling while another steering message is queued restores it to the composer.
	m.composer.SetValue("try another approach")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(runFinishedMsg{err: context.Canceled})
	if m.composer.Value() != "try another approach" {
		t.Fatalf("expected unsent steering restored to composer on cancel, got %q", m.composer.Value())
	}
	if rt.PendingSteering() != 0 {
		t.Fatalf("expected runtime steering queue cleared on cancel")
	}
}

func TestTUITabAutocompleteSlashAndAtFiles(t *testing.T) {
	dir := t.TempDir()
	// Create workspace files + ignored .git directory.
	for _, rel := range []string{
		"main.go",
		"internal/ui/tui.go",
		"internal/ui/styles.go",
		"docs/shot 1.png",
		".git/config",
	} {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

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

	// 1. Unambiguous slash command completion appends trailing space for arg-taking commands.
	m.composer.SetValue("/mo")
	m.composer.CursorEnd()
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.Value() != "/model " {
		t.Fatalf("expected '/model ', got %q", m.composer.Value())
	}

	// 2. Slash argument completion for /thinking.
	m.composer.SetValue("/thinking hi")
	m.composer.CursorEnd()
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.Value() != "/thinking high" {
		t.Fatalf("expected '/thinking high', got %q", m.composer.Value())
	}

	// 3. Ambiguous slash completion (/s -> /sessions, /stats) cycles forward and backward.
	m.composer.SetValue("/s")
	m.composer.CursorEnd()
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	first := m.composer.Value()
	if first != "/sessions" {
		t.Fatalf("expected first /s match '/sessions', got %q", first)
	}
	if !m.comp.active || !strings.Contains(m.View().Content, "Tab (1/2)") {
		t.Fatalf("expected completion hint bar in View")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.Value() != "/stats" {
		t.Fatalf("expected second /s match '/stats', got %q", m.composer.Value())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.composer.Value() != "/sessions" {
		t.Fatalf("expected Shift+Tab to cycle back to '/sessions', got %q", m.composer.Value())
	}

	// 4. @file completion matches workspace files, skips .git, and quotes paths with spaces.
	m.composer.SetValue("inspect @internal/ui/")
	m.composer.CursorEnd()
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.Value() != "inspect @internal/ui/styles.go" && m.composer.Value() != "inspect @internal/ui/tui.go" {
		t.Fatalf("unexpected @file completion: %q", m.composer.Value())
	}
	firstFile := m.composer.Value()
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.Value() == firstFile {
		t.Fatalf("expected second Tab to cycle to other internal/ui file, stayed %q", firstFile)
	}

	m.composer.SetValue("look at @shot")
	m.composer.CursorEnd()
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.Value() != `look at @"docs/shot 1.png" ` {
		t.Fatalf("expected quoted spaced path completion, got %q", m.composer.Value())
	}

	// .git files must not be suggested.
	m.composer.SetValue("@.git")
	m.composer.CursorEnd()
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.Value() != "@.git" {
		t.Fatalf("expected ignored .git path not to complete, got %q", m.composer.Value())
	}
}

func TestBuildUserContentWithImagesInlineData(t *testing.T) {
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
	content, labels, warnings := buildUserContentWithImages(dir, prompt)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if content.Role != genai.RoleUser {
		t.Fatalf("expected RoleUser, got %q", content.Role)
	}
	// Should have 1 text part + 2 deduplicated image InlineData parts (not main.go, not email).
	if len(content.Parts) != 3 {
		t.Fatalf("expected 3 parts (text + 2 images), got %d", len(content.Parts))
	}
	if content.Parts[0].Text != prompt {
		t.Fatalf("text part mismatch: %q", content.Parts[0].Text)
	}
	if content.Parts[1].InlineData == nil || content.Parts[1].InlineData.MIMEType != "image/png" || !bytes.Equal(content.Parts[1].InlineData.Data, pngBytes) {
		t.Fatalf("unexpected png InlineData part: %+v", content.Parts[1].InlineData)
	}
	if content.Parts[2].InlineData == nil || content.Parts[2].InlineData.MIMEType != "image/webp" {
		t.Fatalf("unexpected webp InlineData part: %+v", content.Parts[2].InlineData)
	}
	if len(labels) != 2 || !strings.Contains(labels[0], "ui.png") || !strings.Contains(labels[1], "my diagram.webp") {
		t.Fatalf("unexpected image labels: %v", labels)
	}

	// Verify TUI renders attached image badge both live and after loading from Store.
	store := session.NewMemory(dir)
	if _, err := store.AppendContent(content, "", "", nil); err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     store,
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})
	m := newTUIModel(rt, "")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if !strings.Contains(m.viewport.View(), "attached:") || !strings.Contains(m.viewport.View(), "image/png") {
		t.Fatalf("expected attached image badge in reloaded transcript:\n%s", m.viewport.View())
	}
}

func TestResumeRestoresEditDiffAndForkUndoCommands(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	store, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = store.AppendContent(llm.UserContent("edit foo.go"), "", "", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "ed1", Name: "edit", Args: map[string]any{"path": "foo.go"}}},
		},
	}, "gemini-2.5-pro", "stop", nil)
	_, _ = store.AppendContentWithDiffs(
		genai.NewContentFromParts([]*genai.Part{
			llm.NewFunctionResponsePart(&genai.FunctionCall{ID: "ed1", Name: "edit"}, "Successfully edited foo.go", nil),
		}, genai.RoleUser),
		"", "", nil,
		map[string]string{"ed1": "-1 oldLine\n+1 newLine"},
	)
	_, _ = store.AppendContent(llm.UserContent("second prompt"), "", "", nil)
	_, _ = store.AppendContent(genai.NewContentFromText("second reply", genai.RoleModel), "gemini-2.5-pro", "stop", nil)

	reopened, err := session.Open(store.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(agent.Config{
		Stream:     noopStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      reopened,
		CWD:        dir,
		SessionDir: sessDir,
		Model:      "gemini-2.5-pro",
	})

	// Resumed TUI must render persisted edit diff directly in the transcript.
	m := newTUIModel(rt, "")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	vp := m.viewport.View()
	if !strings.Contains(vp, "-1 oldLine") || !strings.Contains(vp, "+1 newLine") {
		t.Fatalf("expected resumed transcript to display persisted diff:\n%s", vp)
	}

	// /fork switches to a new session ID preserving all entries.
	origID := rt.Store().ID()
	out := HandleSlashCommand(rt, "fork", "")
	if out.Err != nil || out.Action != ActionReloadHistory || rt.Store().ID() == origID {
		t.Fatalf("unexpected /fork outcome: %+v (id=%s)", out, rt.Store().ID())
	}

	// /undo removes the last turn ("second prompt" + "second reply").
	out = HandleSlashCommand(rt, "undo", "")
	if out.Err != nil || out.Action != ActionReloadHistory {
		t.Fatalf("unexpected /undo outcome: %+v", out)
	}
	m.loadItemsFromStore()
	m.refreshViewport()
	afterUndo := m.viewport.View()
	if strings.Contains(afterUndo, "second prompt") || !strings.Contains(afterUndo, "+1 newLine") {
		t.Fatalf("expected /undo to remove only the second turn while keeping first diff:\n%s", afterUndo)
	}
}

func TestTUISteeringNeverLostOnCleanFinishOrAPIError(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	// 1. Clean finish while steering is still queued -> promoted to follow-up and submitted immediately.
	m := newTUIModel(rt, "")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.running = true
	m.runningPrompt = true

	m.composer.SetValue("late steering message")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.queuedSteering) != 1 {
		t.Fatalf("expected 1 queued steering message, got %d", len(m.queuedSteering))
	}

	_, cmd := m.Update(runFinishedMsg{err: nil})
	defer m.stopActiveRun()
	if cmd == nil || !m.running {
		t.Fatalf("expected leftover steering to launch immediately as next prompt (running=%v cmd=%v)", m.running, cmd != nil)
	}
	if len(m.queuedSteering) != 0 || len(m.queuedFollowUps) != 0 {
		t.Fatalf("expected queues drained after promoting steering: steer=%d follow=%d", len(m.queuedSteering), len(m.queuedFollowUps))
	}
	foundPromoted := false
	for _, it := range m.items {
		if it.kind == itemUser && it.text == "late steering message" {
			foundPromoted = true
		}
	}
	if !foundPromoted {
		t.Fatalf("expected promoted steering message appended as user turn")
	}

	// 2. API error with queued steering + existing composer draft -> both preserved in composer.
	m2 := newTUIModel(rt, "")
	m2.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m2.running = true
	m2.runningPrompt = true
	m2.composer.SetValue("queued before error")
	m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2.composer.SetValue("half typed draft")

	m2.Update(runFinishedMsg{err: errors.New("api 503 unavailable")})
	if m2.running {
		t.Fatalf("expected running=false after API error")
	}
	wantComposer := "queued before error\nhalf typed draft"
	if m2.composer.Value() != wantComposer {
		t.Fatalf("expected queued steering + draft restored to composer:\ngot:  %q\nwant: %q", m2.composer.Value(), wantComposer)
	}
	if rt.PendingSteering() != 0 {
		t.Fatalf("expected runtime steering queue cleared after error")
	}
}

func TestTUISpinnerTickAnimatesQuietToolCardInViewport(t *testing.T) {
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
	m.running = true

	call := &genai.FunctionCall{ID: "quiet1", Name: "bash", Args: map[string]any{"command": "sleep 10"}}
	m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventToolStart, CallKey: "quiet1", FunctionCall: call}})

	// Simulate elapsed time beyond viewportRedrawInterval so spinner tick triggers immediate redraw.
	before := m.viewport.View()
	frameBefore := m.spinner.View()
	m.lastRefreshAt = time.Now().Add(-200 * time.Millisecond)

	tick := m.spinner.Tick()
	if _, ok := tick.(spinner.TickMsg); !ok {
		t.Fatalf("expected spinner.TickMsg, got %T", tick)
	}
	m.Update(tick)

	frameAfter := m.spinner.View()
	after := m.viewport.View()
	if frameBefore == frameAfter {
		t.Fatalf("expected spinner frame to advance on TickMsg")
	}
	if before == after || !strings.Contains(after, frameAfter) {
		t.Fatalf("expected quiet running tool card in viewport to animate to frame %q:\nbefore:\n%s\nafter:\n%s", frameAfter, before, after)
	}
}

func TestTUIMaxTurnsShowsNonErrorContinueNotice(t *testing.T) {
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
	m.running = true
	m.runningPrompt = true
	m.composer.SetValue("keep going after pause")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	m.Update(runFinishedMsg{err: &agent.MaxTurnsError{Turns: 64}})
	if len(m.items) == 0 {
		t.Fatalf("expected continue notice item")
	}
	last := m.items[len(m.items)-1]
	if last.kind != itemNotice || last.isError {
		t.Fatalf("expected non-error notice for MaxTurnsError, got kind=%v isError=%v text=%q", last.kind, last.isError, last.text)
	}
	if !strings.Contains(last.text, "64") || !strings.Contains(last.text, "continue") {
		t.Fatalf("unexpected max-turns notice text: %q", last.text)
	}
	if m.composer.Value() != "keep going after pause" {
		t.Fatalf("expected queued steering restored to composer on max-turns pause, got %q", m.composer.Value())
	}
}

func TestTUIStreamChannelDrainsBurstAndHandlesTrailingRunFinished(t *testing.T) {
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
	ch := make(chan tea.Msg, 16)
	m.running = true
	m.streamCh = ch

	// Queue a burst of deltas + assistant end + runFinishedMsg in the channel.
	ch <- agentEventMsg{ev: agent.Event{Kind: agent.EventTextDelta, Delta: "world"}}
	ch <- agentEventMsg{ev: agent.Event{Kind: agent.EventTextDelta, Delta: "!"}}
	ch <- agentEventMsg{ev: agent.Event{Kind: agent.EventAssistantEnd}}
	ch <- runFinishedMsg{err: nil}

	// Delivering the first delta drains the entire burst and cleanly processes runFinishedMsg in one Update.
	m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventTextDelta, Delta: "Hello "}})
	if m.running {
		t.Fatalf("expected drained runFinishedMsg to end active run")
	}
	if len(m.items) != 1 || m.items[0].text != "Hello world!" || m.items[0].streaming {
		t.Fatalf("unexpected drained assistant item: %+v", m.items)
	}
}

func TestTUIErrorToolOutputCollapsesUntilExpandToggle(t *testing.T) {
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
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m.running = true

	call := &genai.FunctionCall{ID: "err1", Name: "bash", Args: map[string]any{"command": "go test ./..."}}
	m.Update(agentEventMsg{ev: agent.Event{Kind: agent.EventToolStart, CallKey: "err1", FunctionCall: call}})

	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, "FAIL-LINE-"+string(rune('A'+(i-1)%26)))
	}
	m.Update(agentEventMsg{ev: agent.Event{
		Kind:         agent.EventToolEnd,
		CallKey:      "err1",
		FunctionCall: call,
		ToolResult:   &tool.Result{Output: strings.Join(lines, "\n")},
		Err:          errors.New("command exited with code 1"),
	}})

	collapsed := m.viewport.View()
	if !strings.Contains(collapsed, "20 earlier lines hidden") {
		t.Fatalf("expected failed tool output to collapse by default:\n%s", collapsed)
	}

	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	expanded := m.viewport.View()
	if strings.Contains(expanded, "earlier lines hidden") || !strings.Contains(expanded, "FAIL-LINE-A") {
		t.Fatalf("expected Ctrl+O to expand failed tool output:\n%s", expanded)
	}
}

func TestGitIgnoreAwareFileAutocomplete(t *testing.T) {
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

	files := listWorkspaceFiles(dir, maxAutocompleteFiles, maxAutocompleteDepth)
	names := make(map[string]bool, len(files))
	for _, f := range files {
		names[f.path] = true
	}
	if !names["keep.go"] {
		t.Fatalf("expected keep.go in git workspace index, got %+v", names)
	}
	if names["leak.secret"] || names["ignored_dir/noise.txt"] {
		t.Fatalf("expected .gitignore files excluded from autocomplete index, got %+v", names)
	}
}
