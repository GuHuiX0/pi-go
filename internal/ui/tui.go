package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

const (
	pasteCollapseLines     = 5
	pasteCollapseChars     = 400
	viewportRedrawInterval = 33 * time.Millisecond // ~30fps cap during streaming
)

// RunTUI launches the full-screen Bubble Tea v2 interactive terminal interface.
func RunTUI(rt *agent.Runtime, initialPrompt string) error {
	m := newTUIModel(rt, initialPrompt)
	defer m.stopActiveRun()
	p := tea.NewProgram(m)
	_, err := p.Run()
	return err
}

// --- Transcript view items ---

type chatItemKind int

const (
	itemUser chatItemKind = iota
	itemAssistant
	itemTool
	itemBash
	itemCompaction
	itemNotice
)

type chatItem struct {
	kind chatItemKind

	// itemUser / itemAssistant / itemNotice
	text      string
	images    []string
	thought   string
	streaming bool
	isError   bool

	// itemTool
	toolKey    string
	toolCall   *genai.FunctionCall
	toolOutput string
	toolDiff   string
	toolDone   bool

	// itemBash
	bashCmd      string
	bashExcluded bool
	bashOutput   string
	bashExitCode int
	bashDone     bool
	bashCancel   bool
	bashTrunc    bool
	bashSpill    string

	// itemCompaction
	compactSummary string
	compactBefore  int
	compactRead    []string
	compactMod     []string

	version uint64
	cache   itemRenderCache
}

type itemRenderCache struct {
	valid        bool
	output       string
	version      uint64
	width        int
	showThinking bool
	expandTools  bool
}

func (it *chatItem) touch() {
	it.version++
	it.cache.valid = false
}

func (it *chatItem) isFinished() bool {
	switch it.kind {
	case itemAssistant:
		return !it.streaming
	case itemTool:
		return it.toolDone
	case itemBash:
		return it.bashDone
	default:
		return true
	}
}

// --- Bubble Tea messages ---

type agentEventMsg struct{ ev agent.Event }
type runFinishedMsg struct{ err error }
type tickStatusMsg time.Time
type flushViewportMsg struct{}
type submitInitialMsg string

func waitStreamMsg(ch <-chan tea.Msg) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return nil
		}
		return msg
	}
}

func tickStatus() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg {
		return tickStatusMsg(t)
	})
}

// --- TUI Model ---

type tuiModel struct {
	rt     *agent.Runtime
	styles themeStyles

	viewport viewport.Model
	composer textarea.Model
	spinner  spinner.Model

	width          int
	height         int
	composerHeight int
	ready          bool

	items        []chatItem
	showThinking bool
	expandTools  bool
	followTail   bool

	running         bool
	runningPrompt   bool
	runLabel        string
	runStartedAt    time.Time
	runErrorShown   bool
	cancelRun       context.CancelFunc
	runDone         chan struct{}
	streamCh        chan tea.Msg
	quitCh          chan struct{}
	quitOnce        sync.Once
	queuedSteering  []string
	queuedFollowUps []string

	history    []string
	historyIdx int
	draft      string

	// Collapsed long paste attachments stored in deterministic insertion order.
	pastes   []pasteEntry
	pasteSeq int

	fileCache fileIndexCache
	comp      completionSession

	lastCtrlC     time.Time
	initialPrompt string
	stats         agent.SessionStats

	viewportDirty   bool
	viewportPending bool
	lastRefreshAt   time.Time
}

type pasteEntry struct {
	token   string
	content string
}

func newTUIModel(rt *agent.Runtime, initialPrompt string) *tuiModel {
	ta := textarea.New()
	ta.Placeholder = "Ask anything... (/help for commands, !cmd for bash, Shift+Enter for newline)"
	ta.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "› "
		}
		return "  "
	})
	ta.ShowLineNumbers = false
	ta.SetHeight(1)
	ta.CharLimit = 0
	ta.MaxHeight = 0
	ta.MaxWidth = 0

	taStyles := textarea.DefaultDarkStyles()
	taStyles.Focused.CursorLine = lipgloss.NewStyle()
	taStyles.Focused.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	taStyles.Blurred.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	ta.SetStyles(taStyles)

	// Enter submits; Shift+Enter / Alt+Enter / Ctrl+J insert a newline.
	ta.KeyMap.InsertNewline.SetKeys("shift+enter", "alt+enter", "ctrl+j")
	ta.Focus()

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))

	m := &tuiModel{
		rt:             rt,
		styles:         defaultStyles(),
		composer:       ta,
		composerHeight: 1,
		spinner:        sp,
		followTail:     true,
		historyIdx:     -1,
		quitCh:         make(chan struct{}),
		initialPrompt:  strings.TrimSpace(initialPrompt),
		stats:          rt.Stats(),
	}
	m.loadItemsFromStore()
	return m
}

func (m *tuiModel) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink}
	if m.initialPrompt != "" {
		prompt := m.initialPrompt
		m.initialPrompt = ""
		cmds = append(cmds, func() tea.Msg {
			return submitInitialMsg(prompt)
		})
	}
	return tea.Batch(cmds...)
}

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeLayout()
		m.refreshViewport()
		return m, nil

	case submitInitialMsg:
		return m, m.handleUserSubmit(string(msg))

	case spinner.TickMsg:
		if !m.running {
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case tickStatusMsg:
		if !m.running {
			return m, nil
		}
		return m, tickStatus()

	case tea.PasteMsg:
		m.insertPastedText(msg.Content)
		return m, nil

	case tea.ClipboardMsg:
		m.insertPastedText(msg.Content)
		return m, nil

	case flushViewportMsg:
		m.viewportPending = false
		if m.viewportDirty {
			m.refreshViewport()
		}
		return m, nil

	case agentEventMsg:
		m.applyAgentEvent(msg.ev)
		if msg.ev.Kind == agent.EventAssistantEnd ||
			msg.ev.Kind == agent.EventCompactionEnd || msg.ev.Kind == agent.EventBashEnd {
			m.stats = m.rt.Stats()
		}
		var flushCmd tea.Cmd
		switch msg.ev.Kind {
		case agent.EventTextDelta, agent.EventThoughtDelta, agent.EventToolUpdate, agent.EventBashUpdate:
			flushCmd = m.scheduleViewportRefresh()
		case agent.EventUsage, agent.EventTurnStart, agent.EventTurnEnd:
			// No transcript item changed; avoid redundant viewport rebuild.
		default:
			m.refreshViewport()
		}
		var cmds []tea.Cmd
		if flushCmd != nil {
			cmds = append(cmds, flushCmd)
		}
		if m.streamCh != nil {
			cmds = append(cmds, waitStreamMsg(m.streamCh))
		}
		return m, tea.Batch(cmds...)

	case runFinishedMsg:
		m.running = false
		m.runningPrompt = false
		m.runLabel = ""
		m.cancelRun = nil
		m.runDone = nil
		m.streamCh = nil
		errShown := m.runErrorShown
		m.runErrorShown = false
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemAssistant && m.items[i].streaming {
				m.items[i].streaming = false
				m.items[i].touch()
				break
			}
		}
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				m.items = append(m.items, chatItem{kind: itemNotice, text: "Cancelled."})
				m.restoreUnsentQueueOnCancel()
			} else if !errShown {
				m.items = append(m.items, chatItem{kind: itemNotice, text: msg.err.Error(), isError: true})
			}
		}
		m.queuedSteering = nil
		m.rt.ClearSteering()
		m.stats = m.rt.Stats()
		m.composer.Focus()
		m.refreshViewport()
		if msg.err == nil && len(m.queuedFollowUps) > 0 {
			next := m.queuedFollowUps[0]
			m.queuedFollowUps = m.queuedFollowUps[1:]
			m.followTail = true
			return m, m.handleUserSubmit(next)
		}
		return m, nil

	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		m.followTail = m.viewport.AtBottom()
		return m, cmd

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	var cmd tea.Cmd
	prev := m.composer.Value()
	m.composer, cmd = m.composer.Update(msg)
	if m.composer.Value() != prev {
		m.syncComposerHeight()
	}
	return m, cmd
}

// insertPastedText inserts short pastes inline and collapses large pastes into a compact
// placeholder pill (expanded back to the full content on submit).
func (m *tuiModel) insertPastedText(raw string) {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text == "" {
		return
	}

	lineCount := strings.Count(text, "\n") + 1
	if lineCount > pasteCollapseLines || len(text) > pasteCollapseChars {
		m.pasteSeq++
		var token string
		if lineCount > 1 {
			token = fmt.Sprintf("[Pasted #%d · %d lines]", m.pasteSeq, lineCount)
		} else {
			token = fmt.Sprintf("[Pasted #%d · %d chars]", m.pasteSeq, len([]rune(text)))
		}
		m.pastes = append(m.pastes, pasteEntry{token: token, content: text})
		m.composer.InsertString(token)
	} else {
		m.composer.InsertString(text)
	}
	m.comp.reset()
	m.syncComposerHeight()
}

func (m *tuiModel) expandPastes(raw string) string {
	if len(m.pastes) == 0 {
		return raw
	}
	pairs := make([]string, 0, len(m.pastes)*2)
	for _, p := range m.pastes {
		pairs = append(pairs, p.token, p.content)
	}
	return strings.NewReplacer(pairs...).Replace(raw)
}

func (m *tuiModel) clearComposer() {
	m.composer.Reset()
	m.historyIdx = -1
	m.draft = ""
	m.pastes = nil
	m.pasteSeq = 0
	m.comp.reset()
	m.syncComposerHeight()
}

func (m *tuiModel) handleTabComplete(reverse bool) {
	val := m.composer.Value()
	lines := strings.Split(val, "\n")
	row := m.composer.Line()
	if row < 0 || row >= len(lines) {
		return
	}
	line := lines[row]
	info := m.composer.LineInfo()
	col := info.StartColumn + info.CharOffset
	lineRunes := []rune(line)
	if col < 0 {
		col = 0
	}
	if col > len(lineRunes) {
		col = len(lineRunes)
	}

	applyReplacement := func(startByte, endByte int, replacement string) string {
		if startByte < 0 || endByte < startByte || endByte > len(line) {
			return val
		}
		lines[row] = line[:startByte] + replacement + line[endByte:]
		newVal := strings.Join(lines, "\n")
		newCol := utf8.RuneCountInString(line[:startByte]) + utf8.RuneCountInString(replacement)

		m.composer.SetValue(newVal)
		for m.composer.Line() > row {
			m.composer.CursorUp()
		}
		m.composer.SetCursorColumn(newCol)
		m.syncComposerHeight()
		return newVal
	}

	// Continue cycling an active completion session only if the composer text hasn't changed since last Tab.
	if m.comp.active && m.comp.row == row && m.comp.lastValue == val &&
		len(m.comp.candidates) > 0 && m.comp.startByte >= 0 && m.comp.endByte <= len(line) {
		n := len(m.comp.candidates)
		if m.comp.index < 0 {
			if reverse {
				m.comp.index = n - 1
			} else {
				m.comp.index = 0
			}
		} else if reverse {
			m.comp.index = (m.comp.index - 1 + n) % n
		} else {
			m.comp.index = (m.comp.index + 1) % n
		}
		cand := m.comp.candidates[m.comp.index]
		oldEnd := m.comp.endByte
		m.comp.endByte = m.comp.startByte + len(cand)
		m.comp.lastValue = applyReplacement(m.comp.startByte, oldEnd, cand)
		return
	}

	byteEnd := len(string(lineRunes[:col]))
	lineBefore := line[:byteEnd]
	var files []string
	if strings.ContainsRune(lineBefore, '@') {
		files = m.fileCache.List(m.rt.CWD())
	}
	startByte, cands, labels, addSpace := computeCompletions(row, lineBefore, files)
	if len(cands) == 0 {
		m.comp.reset()
		return
	}

	if len(cands) == 1 {
		rep := cands[0]
		if addSpace && (byteEnd >= len(line) || line[byteEnd] != ' ') {
			rep += " "
		}
		m.comp.reset()
		applyReplacement(startByte, byteEnd, rep)
		return
	}

	currentTok := lineBefore[startByte:]
	lcp := longestCommonPrefix(cands)
	if !reverse && len(lcp) > len(currentTok) {
		newVal := applyReplacement(startByte, byteEnd, lcp)
		m.comp = completionSession{
			active:     true,
			row:        row,
			startByte:  startByte,
			endByte:    startByte + len(lcp),
			lastValue:  newVal,
			candidates: cands,
			labels:     labels,
			index:      -1,
		}
		return
	}

	idx := 0
	if reverse {
		idx = len(cands) - 1
	}
	cand := cands[idx]
	newVal := applyReplacement(startByte, byteEnd, cand)
	m.comp = completionSession{
		active:     true,
		row:        row,
		startByte:  startByte,
		endByte:    startByte + len(cand),
		lastValue:  newVal,
		candidates: cands,
		labels:     labels,
		index:      idx,
	}
}

func (m *tuiModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	keyStr := msg.String()
	if keyStr == "tab" || keyStr == "shift+tab" {
		m.handleTabComplete(keyStr == "shift+tab")
		return m, nil
	}
	if keyStr == "esc" && !m.running && m.comp.active {
		m.comp.reset()
		return m, nil
	}
	m.comp.reset()

	switch keyStr {
	case "ctrl+c":
		if m.running && m.cancelRun != nil {
			m.cancelRun()
			return m, nil
		}
		if strings.TrimSpace(m.composer.Value()) != "" {
			m.clearComposer()
			return m, nil
		}
		if time.Since(m.lastCtrlC) < 2*time.Second {
			return m, tea.Quit
		}
		m.lastCtrlC = time.Now()
		return m, nil

	case "ctrl+d":
		if !m.running && strings.TrimSpace(m.composer.Value()) == "" {
			return m, tea.Quit
		}
		return m, nil

	case "esc":
		if m.running && m.cancelRun != nil {
			m.cancelRun()
			return m, nil
		}
		return m, nil

	case "alt+v":
		return m, tea.ReadClipboard

	case "ctrl+t":
		m.showThinking = !m.showThinking
		m.refreshViewport()
		return m, nil

	case "ctrl+o":
		m.expandTools = !m.expandTools
		m.refreshViewport()
		return m, nil

	case "pgup", "ctrl+u":
		m.viewport.HalfPageUp()
		m.followTail = m.viewport.AtBottom()
		return m, nil

	case "pgdown":
		m.viewport.HalfPageDown()
		m.followTail = m.viewport.AtBottom()
		return m, nil

	case "enter":
		displayRaw := strings.TrimSpace(m.composer.Value())
		if displayRaw == "" {
			return m, nil
		}
		fullPrompt := strings.TrimSpace(m.expandPastes(displayRaw))
		m.clearComposer()
		if fullPrompt == "" {
			return m, nil
		}
		m.recordHistory(fullPrompt)
		if m.running {
			m.enqueueRunningInput(fullPrompt)
			return m, nil
		}
		m.followTail = true
		return m, m.handleUserSubmit(fullPrompt)

	case "up":
		if m.composer.Line() == 0 && len(m.history) > 0 {
			if m.historyIdx == -1 {
				m.draft = m.composer.Value()
				m.historyIdx = len(m.history) - 1
			} else if m.historyIdx > 0 {
				m.historyIdx--
			}
			m.pastes = nil
			m.pasteSeq = 0
			m.composer.SetValue(m.history[m.historyIdx])
			m.composer.CursorEnd()
			m.syncComposerHeight()
			return m, nil
		}

	case "down":
		if m.historyIdx != -1 && m.composer.Line() == m.composer.LineCount()-1 {
			if m.historyIdx < len(m.history)-1 {
				m.historyIdx++
				m.composer.SetValue(m.history[m.historyIdx])
			} else {
				m.historyIdx = -1
				m.composer.SetValue(m.draft)
			}
			m.composer.CursorEnd()
			m.syncComposerHeight()
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	m.syncComposerHeight()
	return m, cmd
}

func (m *tuiModel) recordHistory(entry string) {
	if len(m.history) > 0 && m.history[len(m.history)-1] == entry {
		return
	}
	m.history = append(m.history, entry)
	if len(m.history) > 100 {
		m.history = m.history[len(m.history)-100:]
	}
}

func (m *tuiModel) handleUserSubmit(raw string) tea.Cmd {
	parsed := ParseInput(raw)

	switch parsed.Kind {
	case InputSlash:
		outcome := HandleSlashCommand(m.rt, parsed.Command, parsed.Args)
		m.stats = m.rt.Stats()
		switch outcome.Action {
		case ActionQuit:
			return tea.Quit
		case ActionCompact:
			return m.startCompaction(outcome.ArgText)
		case ActionReloadHistory:
			m.loadItemsFromStore()
			if outcome.Notice != "" {
				m.items = append(m.items, chatItem{kind: itemNotice, text: outcome.Notice})
			}
			m.followTail = true
			m.refreshViewport()
			return nil
		default:
			if outcome.Err != nil {
				m.items = append(m.items, chatItem{kind: itemNotice, text: outcome.Err.Error(), isError: true})
			} else if outcome.Notice != "" {
				m.items = append(m.items, chatItem{kind: itemNotice, text: outcome.Notice})
			}
			m.refreshViewport()
			return nil
		}

	case InputBashContext:
		return m.startBash(parsed.Command, false)

	case InputBashExcluded:
		return m.startBash(parsed.Command, true)

	default:
		return m.startPrompt(parsed.Raw)
	}
}

func (m *tuiModel) enqueueRunningInput(raw string) {
	parsed := ParseInput(raw)
	if parsed.Kind != InputPrompt {
		m.items = append(m.items, chatItem{
			kind: itemNotice,
			text: "Wait for the active run to finish (or press Esc) before running /commands or !bash.",
		})
		m.refreshViewport()
		return
	}
	if m.runningPrompt {
		content, _, warnings := buildUserContentWithImages(m.rt.CWD(), parsed.Raw)
		for _, w := range warnings {
			m.items = append(m.items, chatItem{kind: itemNotice, text: w, isError: true})
		}
		if len(warnings) > 0 {
			m.refreshViewport()
		}
		m.rt.EnqueueSteering(content)
		m.queuedSteering = append(m.queuedSteering, parsed.Raw)
		return
	}
	m.queuedFollowUps = append(m.queuedFollowUps, parsed.Raw)
}

func (m *tuiModel) restoreUnsentQueueOnCancel() {
	var leftover []string
	leftover = append(leftover, m.queuedSteering...)
	leftover = append(leftover, m.queuedFollowUps...)
	m.queuedSteering = nil
	m.queuedFollowUps = nil
	m.rt.ClearSteering()
	if len(leftover) > 0 && strings.TrimSpace(m.composer.Value()) == "" {
		m.composer.SetValue(strings.Join(leftover, "\n"))
		m.composer.CursorEnd()
		m.syncComposerHeight()
	}
}

func (m *tuiModel) startAsyncRun(label string, isPrompt bool, fn func(ctx context.Context, emit func(agent.Event)) error) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan tea.Msg, 128)
	done := make(chan struct{})
	quitCh := m.quitCh

	m.running = true
	m.runningPrompt = isPrompt
	m.runLabel = label
	m.runStartedAt = time.Now()
	m.runErrorShown = false
	m.cancelRun = cancel
	m.runDone = done
	m.streamCh = ch

	sendMsg := func(msg tea.Msg) {
		if quitCh == nil {
			ch <- msg
			return
		}
		select {
		case ch <- msg:
		case <-quitCh:
		}
	}

	go func() {
		defer close(done)
		defer close(ch)
		err := fn(ctx, func(ev agent.Event) {
			sendMsg(agentEventMsg{ev: ev})
		})
		sendMsg(runFinishedMsg{err: err})
	}()

	return tea.Batch(m.spinner.Tick, tickStatus(), waitStreamMsg(ch))
}

func (m *tuiModel) stopActiveRun() {
	m.quitOnce.Do(func() {
		if m.quitCh != nil {
			close(m.quitCh)
		}
	})
	if m.cancelRun != nil {
		m.cancelRun()
	}
	if m.runDone != nil {
		select {
		case <-m.runDone:
		case <-time.After(2 * time.Second):
		}
	}
}

func (m *tuiModel) startPrompt(prompt string) tea.Cmd {
	content, imgLabels, warnings := buildUserContentWithImages(m.rt.CWD(), prompt)
	for _, w := range warnings {
		m.items = append(m.items, chatItem{kind: itemNotice, text: w, isError: true})
	}
	m.items = append(m.items, chatItem{kind: itemUser, text: prompt, images: imgLabels})
	m.refreshViewport()
	return m.startAsyncRun("Thinking...", true, func(ctx context.Context, emit func(agent.Event)) error {
		return m.rt.PromptContent(ctx, content, emit)
	})
}

func (m *tuiModel) startBash(command string, excluded bool) tea.Cmd {
	return m.startAsyncRun("Running shell command...", false, func(ctx context.Context, emit func(agent.Event)) error {
		_, err := m.rt.ExecBash(ctx, command, excluded, emit)
		return err
	})
}

func (m *tuiModel) startCompaction(instructions string) tea.Cmd {
	return m.startAsyncRun("Compacting context...", false, func(ctx context.Context, emit func(agent.Event)) error {
		_, err := m.rt.Compact(ctx, instructions, emit)
		return err
	})
}

func (m *tuiModel) ensureStreamingAssistant() *chatItem {
	if n := len(m.items); n > 0 && m.items[n-1].kind == itemAssistant && m.items[n-1].streaming {
		return &m.items[n-1]
	}
	m.items = append(m.items, chatItem{kind: itemAssistant, streaming: true})
	return &m.items[len(m.items)-1]
}

func (m *tuiModel) updateRunningToolLabel(latestName string) {
	active := 0
	lastActiveName := latestName
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].kind == itemTool && !m.items[i].toolDone {
			active++
			if lastActiveName == "" && m.items[i].toolCall != nil {
				lastActiveName = m.items[i].toolCall.Name
			}
		}
	}
	switch {
	case active == 0:
		m.runLabel = "Thinking..."
	case active == 1 && lastActiveName != "":
		m.runLabel = fmt.Sprintf("Running %s...", lastActiveName)
	default:
		m.runLabel = fmt.Sprintf("Running %d tools...", active)
	}
}

func (m *tuiModel) applyAgentEvent(ev agent.Event) {
	switch ev.Kind {
	case agent.EventThoughtDelta:
		m.runLabel = "Thinking..."
		item := m.ensureStreamingAssistant()
		item.thought += ev.Delta
		item.touch()

	case agent.EventTextDelta:
		m.runLabel = "Responding..."
		item := m.ensureStreamingAssistant()
		item.text += ev.Delta
		item.touch()

	case agent.EventAssistantEnd:
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemAssistant && m.items[i].streaming {
				m.items[i].streaming = false
				m.items[i].touch()
				break
			}
		}

	case agent.EventToolStart:
		if ev.FunctionCall != nil {
			m.items = append(m.items, chatItem{
				kind:     itemTool,
				toolKey:  ev.CallKey,
				toolCall: ev.FunctionCall,
			})
			m.updateRunningToolLabel(ev.FunctionCall.Name)
		}

	case agent.EventToolUpdate:
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemTool && m.items[i].toolKey == ev.CallKey {
				m.items[i].toolOutput = ev.Output
				m.items[i].touch()
				break
			}
		}

	case agent.EventToolEnd:
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemTool && m.items[i].toolKey == ev.CallKey {
				m.items[i].toolDone = true
				if ev.ToolResult != nil {
					m.items[i].toolOutput = ev.ToolResult.Output
					m.items[i].toolDiff = ev.ToolResult.Diff
				}
				if ev.Err != nil {
					m.items[i].isError = true
					if m.items[i].toolOutput == "" {
						m.items[i].toolOutput = ev.Err.Error()
					}
				}
				m.items[i].touch()
				break
			}
		}
		m.updateRunningToolLabel("")

	case agent.EventBashStart:
		m.items = append(m.items, chatItem{
			kind:         itemBash,
			bashCmd:      ev.Command,
			bashExcluded: ev.ExcludeFromContext,
		})

	case agent.EventBashUpdate:
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemBash && !m.items[i].bashDone {
				m.items[i].bashOutput = ev.Output
				m.items[i].touch()
				break
			}
		}

	case agent.EventBashEnd:
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemBash && !m.items[i].bashDone {
				m.items[i].bashDone = true
				if ev.Bash != nil {
					m.items[i].bashOutput = ev.Bash.Output
					m.items[i].bashExitCode = ev.Bash.ExitCode
					m.items[i].bashCancel = ev.Bash.Cancelled
					m.items[i].bashTrunc = ev.Bash.Truncated
					m.items[i].bashSpill = ev.Bash.FullOutputPath
				}
				if ev.Err != nil {
					m.items[i].isError = true
					m.items[i].bashOutput = ev.Err.Error()
					m.runErrorShown = true
				}
				m.items[i].touch()
				break
			}
		}

	case agent.EventCompactionStart:
		m.runLabel = fmt.Sprintf("Compacting context (%s)...", ev.Reason)

	case agent.EventCompactionEnd:
		if ev.Err != nil {
			m.runErrorShown = true
			m.items = append(m.items, chatItem{
				kind:    itemNotice,
				text:    "Compaction failed: " + ev.Err.Error(),
				isError: true,
			})
		} else if ev.Compaction != nil {
			m.items = append(m.items, chatItem{
				kind:           itemCompaction,
				compactSummary: ev.Compaction.Summary,
				compactBefore:  ev.Compaction.TokensBefore,
				compactRead:    ev.Compaction.ReadFiles,
				compactMod:     ev.Compaction.ModifiedFiles,
			})
		}

	case agent.EventSteeringInjected:
		if len(m.queuedSteering) > 0 {
			m.queuedSteering = m.queuedSteering[1:]
		}
		txt := llm.ContentText(ev.Content)
		imgs := inlineImageLabelsFromContent(ev.Content)
		if txt != "" || len(imgs) > 0 {
			m.items = append(m.items, chatItem{kind: itemUser, text: txt, images: imgs})
		}

	case agent.EventError:
		if ev.Err != nil {
			m.runErrorShown = true
			m.items = append(m.items, chatItem{
				kind:    itemNotice,
				text:    ev.Err.Error(),
				isError: true,
			})
		}
	}
}

// loadItemsFromStore reconstructs visual transcript cards from a new or resumed session.
func (m *tuiModel) loadItemsFromStore() {
	m.items = nil
	entries := m.rt.Store().Entries()
	toolIndexByID := make(map[string]int)
	pendingToolIndices := make([]int, 0)

	for _, e := range entries {
		switch e.Type {
		case session.EntryContent:
			if e.Content == nil {
				continue
			}
			switch e.Content.Role {
			case genai.RoleUser:
				if responses := llm.ContentFunctionResponses(e.Content); len(responses) > 0 {
					for respIdx, fr := range responses {
						idx := -1
						if fr.ID != "" {
							if found, ok := toolIndexByID[fr.ID]; ok {
								idx = found
							}
						}
						if idx == -1 {
							for pIdx, itemIdx := range pendingToolIndices {
								if m.items[itemIdx].toolCall != nil && m.items[itemIdx].toolCall.Name == fr.Name {
									idx = itemIdx
									pendingToolIndices = append(pendingToolIndices[:pIdx], pendingToolIndices[pIdx+1:]...)
									break
								}
							}
						}
						if idx >= 0 {
							text, isErr := llm.FunctionResponseText(fr)
							m.items[idx].toolOutput = text
							m.items[idx].isError = isErr
							if len(e.ToolDiffs) > 0 {
								if diff, ok := e.ToolDiffs[fr.ID]; ok && fr.ID != "" {
									m.items[idx].toolDiff = diff
								} else if diff, ok := e.ToolDiffs[fmt.Sprintf("#%d", respIdx)]; ok {
									m.items[idx].toolDiff = diff
								}
							}
							m.items[idx].touch()
						}
					}
				}
				text := llm.ContentText(e.Content)
				imgs := inlineImageLabelsFromContent(e.Content)
				if text != "" || len(imgs) > 0 {
					m.items = append(m.items, chatItem{kind: itemUser, text: text, images: imgs})
				}

			case genai.RoleModel:
				thought := llm.ContentThoughts(e.Content)
				text := llm.ContentText(e.Content)
				if thought != "" || text != "" {
					m.items = append(m.items, chatItem{
						kind:    itemAssistant,
						thought: thought,
						text:    text,
					})
				}
				for _, call := range llm.ContentFunctionCalls(e.Content) {
					idx := len(m.items)
					if call.ID != "" {
						toolIndexByID[call.ID] = idx
					}
					pendingToolIndices = append(pendingToolIndices, idx)
					m.items = append(m.items, chatItem{
						kind:     itemTool,
						toolKey:  call.ID,
						toolCall: call,
						toolDone: true,
					})
				}
			}

		case session.EntryBash:
			if e.Bash != nil {
				m.items = append(m.items, chatItem{
					kind:         itemBash,
					bashCmd:      e.Bash.Command,
					bashExcluded: e.Bash.ExcludeFromContext,
					bashOutput:   e.Bash.Output,
					bashExitCode: e.Bash.ExitCode,
					bashDone:     true,
					bashCancel:   e.Bash.Cancelled,
					bashTrunc:    e.Bash.Truncated,
					bashSpill:    e.Bash.FullOutputPath,
				})
			}

		case session.EntryCompaction:
			if e.Compaction != nil {
				m.items = append(m.items, chatItem{
					kind:           itemCompaction,
					compactSummary: e.Compaction.Summary,
					compactBefore:  e.Compaction.TokensBefore,
					compactRead:    e.Compaction.ReadFiles,
					compactMod:     e.Compaction.ModifiedFiles,
				})
			}
		}
	}
}

func (m *tuiModel) computeComposerHeight() int {
	const (
		minLines = 1
		maxLines = 6
	)
	val := m.composer.Value()
	innerWidth := max(10, m.composer.Width()-2) // subtract 2-col prompt width
	visualLines := 0
	for _, line := range strings.Split(val, "\n") {
		w := lipgloss.Width(line)
		if w == 0 {
			visualLines++
		} else {
			visualLines += (w + innerWidth - 1) / innerWidth
		}
	}
	return min(maxLines, max(minLines, visualLines))
}

func (m *tuiModel) syncComposerHeight() {
	target := m.computeComposerHeight()
	if target != m.composerHeight {
		grew := target > m.composerHeight
		m.composerHeight = target
		m.composer.SetHeight(target)
		if grew {
			val := m.composer.Value()
			row := m.composer.Line()
			info := m.composer.LineInfo()
			col := info.StartColumn + info.CharOffset
			m.composer.SetValue(val)
			for m.composer.Line() > row {
				m.composer.CursorUp()
			}
			m.composer.SetCursorColumn(col)
		}
		if m.ready {
			m.resizeLayout()
		}
	}
}

func (m *tuiModel) resizeLayout() {
	const (
		headerHeight = 1
		footerHeight = 1
		statusHeight = 1
	)
	m.composer.SetWidth(max(16, m.width-4))
	m.composerHeight = m.computeComposerHeight()
	m.composer.SetHeight(m.composerHeight)

	composerBoxHeight := m.composerHeight + 2 // inner lines + top/bottom rounded borders
	vpHeight := max(4, m.height-headerHeight-footerHeight-statusHeight-composerBoxHeight)
	vpWidth := max(20, m.width)

	if !m.ready {
		m.viewport = viewport.New(viewport.WithWidth(vpWidth), viewport.WithHeight(vpHeight))
		m.viewport.MouseWheelEnabled = true
		m.ready = true
	} else {
		m.viewport.SetWidth(vpWidth)
		m.viewport.SetHeight(vpHeight)
	}
}

func (m *tuiModel) scheduleViewportRefresh() tea.Cmd {
	if !m.ready {
		return nil
	}
	elapsed := time.Since(m.lastRefreshAt)
	if elapsed >= viewportRedrawInterval {
		m.refreshViewport()
		return nil
	}
	m.viewportDirty = true
	if m.viewportPending {
		return nil
	}
	m.viewportPending = true
	delay := viewportRedrawInterval - elapsed
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return flushViewportMsg{}
	})
}

func (m *tuiModel) refreshViewport() {
	if !m.ready {
		return
	}
	m.viewportDirty = false
	m.lastRefreshAt = time.Now()
	content := m.renderTranscript()
	m.viewport.SetContent(content)
	if m.followTail {
		m.viewport.GotoBottom()
	}
}

func (m *tuiModel) renderTranscript() string {
	contentWidth := max(24, m.width-2)
	if len(m.items) == 0 {
		toolsLine := "Tools: (none)"
		if names := m.rt.ToolNames(); len(names) > 0 {
			toolsLine = "Tools: " + strings.Join(names, ", ")
		}
		welcome := strings.Join([]string{
			m.styles.heading.Render("pi-go · minimal Gemini coding agent"),
			m.styles.dim.Render(toolsLine),
			m.styles.dim.Render("Type a prompt, /help for commands, or !<cmd> to run bash."),
		}, "\n")
		return "\n" + m.styles.itemPad.Render(welcome)
	}

	blocks := make([]string, 0, len(m.items))
	for i := range m.items {
		it := &m.items[i]
		if it.isFinished() && it.cache.valid &&
			it.cache.version == it.version &&
			it.cache.width == contentWidth &&
			it.cache.showThinking == m.showThinking &&
			it.cache.expandTools == m.expandTools {
			if it.cache.output != "" {
				blocks = append(blocks, it.cache.output)
			}
			continue
		}
		rendered := m.renderItem(*it, contentWidth)
		if rendered != "" {
			rendered = m.styles.itemPad.Render(rendered)
		}
		if it.isFinished() {
			it.cache = itemRenderCache{
				valid:        true,
				output:       rendered,
				version:      it.version,
				width:        contentWidth,
				showThinking: m.showThinking,
				expandTools:  m.expandTools,
			}
		} else {
			it.cache.valid = false
		}
		if rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	return strings.Join(blocks, "\n\n")
}

func (m *tuiModel) renderItem(it chatItem, width int) string {
	switch it.kind {
	case itemUser:
		var sections []string
		sections = append(sections, m.styles.userLabel.Render("you"))
		if it.text != "" {
			sections = append(sections, wrapLine(it.text, max(20, width-4)))
		}
		if len(it.images) > 0 {
			sections = append(sections, m.styles.dim.Render("attached: "+strings.Join(it.images, ", ")))
		}
		return m.styles.userBlock.Render(strings.Join(sections, "\n"))

	case itemAssistant:
		var sections []string
		sections = append(sections, m.styles.assistLabel.Render("gemini"))
		if it.thought != "" {
			if m.showThinking {
				sections = append(sections, m.styles.thoughtHeader.Render("thinking"))
				sections = append(sections, m.styles.thoughtBody.Render(wrapLine(strings.TrimSpace(it.thought), max(20, width-4))))
			} else {
				sections = append(sections, m.styles.thoughtHeader.Render(
					fmt.Sprintf("[thinking · %d chars · Ctrl+T to show]", utf8.RuneCountInString(it.thought)),
				))
			}
		}
		if it.text != "" {
			sections = append(sections, m.styles.renderMarkdownLight(it.text, max(20, width-2)))
		}
		return strings.Join(sections, "\n")

	case itemTool:
		status := m.styles.toolRun.Render(m.spinner.View())
		if it.toolDone {
			if it.isError {
				status = m.styles.toolErr.Render("✗")
			} else {
				status = m.styles.toolOK.Render("✓")
			}
		}
		toolName := ""
		if it.toolCall != nil {
			toolName = it.toolCall.Name
		}
		header := fmt.Sprintf("%s %s %s",
			status,
			m.styles.toolName.Render(toolName),
			m.styles.toolArg.Render(m.rt.SummarizeToolCall(it.toolCall)),
		)
		var body string
		switch {
		case it.toolDiff != "":
			body = m.styles.renderDiff(it.toolDiff, 24, m.expandTools)
		case it.toolOutput != "":
			if it.isError {
				body = m.styles.diffDel.Render(wrapLine(strings.TrimSpace(it.toolOutput), max(20, width-6)))
			} else {
				maxLines := 10
				if m.rt.IsReadOnlyTool(toolName) && !m.expandTools {
					maxLines = 6
				}
				body = m.styles.renderSnippet(it.toolOutput, maxLines, m.expandTools)
			}
		}
		inner := header
		if body != "" {
			inner += "\n" + body
		}
		return m.styles.toolBorder.Width(max(24, width)).Render(inner)

	case itemBash:
		prefix := "!"
		scopeNote := "in context"
		if it.bashExcluded {
			prefix = "!!"
			scopeNote = "local only"
		}
		status := m.styles.toolRun.Render(m.spinner.View())
		if it.bashDone {
			switch {
			case it.isError || it.bashExitCode != 0:
				status = m.styles.toolErr.Render(fmt.Sprintf("exit %d", it.bashExitCode))
			case it.bashCancel:
				status = m.styles.toolRun.Render("cancelled")
			default:
				status = m.styles.toolOK.Render("✓")
			}
		}
		header := fmt.Sprintf("%s %s %s  %s",
			status,
			m.styles.bashLabel.Render(prefix),
			m.styles.toolArg.Render(it.bashCmd),
			m.styles.dim.Render("("+scopeNote+")"),
		)
		inner := header
		if it.bashOutput != "" {
			inner += "\n" + m.styles.renderSnippet(it.bashOutput, 14, m.expandTools)
		}
		if it.bashTrunc && it.bashSpill != "" {
			inner += "\n" + m.styles.dim.Render("Full output: "+it.bashSpill)
		}
		return m.styles.bashBorder.Width(max(24, width)).Render(inner)

	case itemCompaction:
		title := fmt.Sprintf("Context compacted (~%s tokens summarized)", formatTokens(it.compactBefore))
		var lines []string
		lines = append(lines, title)
		if len(it.compactMod) > 0 {
			lines = append(lines, "Modified: "+strings.Join(it.compactMod, ", "))
		}
		if len(it.compactRead) > 0 {
			lines = append(lines, "Read: "+strings.Join(it.compactRead, ", "))
		}
		if m.expandTools && it.compactSummary != "" {
			lines = append(lines, "", it.compactSummary)
		} else {
			lines = append(lines, "Press Ctrl+O to view full checkpoint summary.")
		}
		return m.styles.compactNotice.Render(strings.Join(lines, "\n"))

	case itemNotice:
		body := wrapLine(it.text, max(20, width-4))
		if it.isError {
			return m.styles.errorNotice.Render("error: " + body)
		}
		return m.styles.systemNotice.Render(body)
	}
	return ""
}

func (m *tuiModel) View() tea.View {
	var content string
	if !m.ready {
		content = "Initializing pi-go..."
	} else {
		stats := m.stats

		// 1. Header bar.
		cwdShort := truncateLeftRunes(filepath.ToSlash(stats.CWD), max(16, m.width-34))
		headerLeft := m.styles.headerBrand.Render("pi-go") + "  " + m.styles.headerMeta.Render(cwdShort)
		headerRight := m.styles.headerMeta.Render("session:" + stats.SessionID)
		headerGap := max(1, m.width-lipgloss.Width(headerLeft)-lipgloss.Width(headerRight)-2)
		header := m.styles.headerBar.Width(m.width).Render(headerLeft + strings.Repeat(" ", headerGap) + headerRight)

		// 2. Status / hint line.
		var statusText string
		switch {
		case m.comp.active:
			statusText = m.styles.dim.Padding(0, 1).Render(formatCompletionHints(m.comp, m.width))
		case m.running:
			elapsed := time.Since(m.runStartedAt).Round(time.Second)
			queuedCount := len(m.queuedSteering) + len(m.queuedFollowUps)
			queueHint := ""
			if queuedCount > 0 {
				var first string
				if len(m.queuedSteering) > 0 {
					first = m.queuedSteering[0]
				} else {
					first = m.queuedFollowUps[0]
				}
				queueHint = fmt.Sprintf("  ·  queued(%d): %q", queuedCount, truncateOneLine(first, 32))
			}
			statusText = m.styles.statusLine.Render(
				fmt.Sprintf("%s %s (%s)%s  ·  Enter to steer · Esc to cancel", m.spinner.View(), m.runLabel, elapsed, queueHint),
			)
		case time.Since(m.lastCtrlC) < 2*time.Second:
			statusText = m.styles.statusLine.Render("Press Ctrl+C again to quit.")
		default:
			if hints := SlashHints(m.composer.Value()); hints != "" {
				statusText = m.styles.dim.Padding(0, 1).Render(hints)
			} else if !m.followTail {
				statusText = m.styles.dim.Padding(0, 1).Render("↑ scrolled up (PgDn or scroll down to follow live output)")
			} else {
				statusText = " "
			}
		}

		// 3. Composer box.
		boxStyle := m.styles.composerIdle
		if m.running {
			boxStyle = m.styles.composerBusy
		}
		composerBox := boxStyle.Width(max(20, m.width)).Render(m.composer.View())

		// 4. Footer bar.
		ctxPct := 0.0
		if stats.ContextWindow > 0 {
			ctxPct = float64(stats.ContextTokens) * 100 / float64(stats.ContextWindow)
		}
		footerLeft := m.styles.footerAccent.Render(stats.Model) +
			m.styles.footerDim.Render(fmt.Sprintf(" · think:%s", stats.ThinkingLevel))
		footerMid := m.styles.footerDim.Render(
			fmt.Sprintf("ctx %s/%s (%.1f%%) · tok %s",
				formatTokens(stats.ContextTokens),
				formatTokens(stats.ContextWindow),
				ctxPct,
				formatTokens(stats.TotalUsage.TotalTokens),
			),
		)
		footerRight := m.styles.footerDim.Render("Ctrl+T think · Ctrl+O expand · /help")

		footerContent := footerLeft + "   " + footerMid
		gap := m.width - lipgloss.Width(footerContent) - lipgloss.Width(footerRight) - 2
		if gap >= 2 {
			footerContent += strings.Repeat(" ", gap) + footerRight
		}
		footer := m.styles.footerBar.Width(m.width).Render(footerContent)

		content = lipgloss.JoinVertical(
			lipgloss.Left,
			header,
			m.viewport.View(),
			statusText,
			composerBox,
			footer,
		)
	}

	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "pi-go"
	return v
}
