package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"pi-go/internal/agent"
	"pi-go/internal/app"
)

const (
	pasteCollapseLines     = 5
	pasteCollapseChars     = 400
	viewportRedrawInterval = 33 * time.Millisecond // ~30fps cap during streaming
	maxStreamDrainBatch    = 64
)

// RunTUI launches the full-screen Bubble Tea v2 interactive terminal interface.
func RunTUI(rt *agent.Runtime, initialPrompt string) error {
	m := newTUIModel(rt, initialPrompt)
	defer m.stopActiveRun()
	p := tea.NewProgram(m)
	_, err := p.Run()
	return err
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

type pasteEntry struct {
	token   string
	content string
}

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

	transcript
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

	fileCache app.FileIndexCache
	comp      completionSession

	lastCtrlC     time.Time
	initialPrompt string
	stats         agent.SessionStats

	viewportDirty   bool
	viewportPending bool
	lastRefreshAt   time.Time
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
	m.fileCache.Warmup(m.rt.CWD())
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
		if m.hasActiveSpinnerItem() {
			if flush := m.scheduleViewportRefresh(); flush != nil {
				return m, tea.Batch(cmd, flush)
			}
		}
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
		needImmediateRefresh := false
		needThrottledRefresh := false
		needStatsRefresh := false
		var finished *runFinishedMsg

		handleEv := func(ev agent.Event) {
			m.applyAgentEvent(ev)
			if ev.Kind == agent.EventAssistantEnd ||
				ev.Kind == agent.EventCompactionEnd || ev.Kind == agent.EventBashEnd {
				needStatsRefresh = true
			}
			switch ev.Kind {
			case agent.EventTextDelta, agent.EventThoughtDelta, agent.EventToolUpdate, agent.EventBashUpdate:
				needThrottledRefresh = true
			case agent.EventUsage, agent.EventTurnStart, agent.EventTurnEnd:
				// No transcript item changed; avoid redundant viewport rebuild.
			default:
				needImmediateRefresh = true
			}
		}

		handleEv(msg.ev)

		// Non-blockingly drain queued stream events in one Update/View cycle so fast token
		// bursts don't cause redundant full-screen Bubble Tea View() diffs.
		if m.streamCh != nil {
		drainLoop:
			for drained := 1; drained < maxStreamDrainBatch; drained++ {
				select {
				case next, ok := <-m.streamCh:
					if !ok {
						m.streamCh = nil
						break drainLoop
					}
					switch typed := next.(type) {
					case agentEventMsg:
						handleEv(typed.ev)
					case runFinishedMsg:
						rf := typed
						finished = &rf
						break drainLoop
					}
				default:
					break drainLoop
				}
			}
		}

		if needStatsRefresh {
			m.stats = m.rt.Stats()
		}
		if finished != nil {
			return m.handleRunFinished(*finished)
		}

		var flushCmd tea.Cmd
		if needImmediateRefresh {
			m.refreshViewport()
		} else if needThrottledRefresh {
			flushCmd = m.scheduleViewportRefresh()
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
		return m.handleRunFinished(msg)

	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		m.followTail = m.viewport.AtBottom()
		return m, cmd

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	return m, cmd
}

func (m *tuiModel) handleRunFinished(msg runFinishedMsg) (tea.Model, tea.Cmd) {
	m.running = false
	m.runningPrompt = false
	m.runLabel = ""
	m.cancelRun = nil
	m.runDone = nil
	m.streamCh = nil
	errShown := m.runErrorShown
	m.runErrorShown = false
	m.finishStreamingAssistant()

	// Clear runtime steering queue so nothing lingers across runs; UI preserves any unconsumed items below.
	m.rt.ClearSteering()

	if msg.err != nil {
		switch {
		case errors.Is(msg.err, context.Canceled):
			m.appendNotice("Cancelled.", false)
		case errors.Is(msg.err, agent.ErrMaxTurnsReached):
			m.appendNotice(
				fmt.Sprintf("%s. Send \"continue\" to keep going, or adjust with --max-turns.", msg.err.Error()),
				false,
			)
		case !errShown:
			m.appendNotice(msg.err.Error(), true)
		}
		// Preserve any unsent steering/follow-up input in the composer on cancel, max-turns pause, or error.
		m.restoreUnsentQueue()
	} else if len(m.queuedSteering) > 0 {
		// Steering submitted after the agent's last check before runFinishedMsg arrived:
		// promote it into queuedFollowUps so it runs immediately next instead of being lost.
		m.queuedFollowUps = append(m.queuedSteering, m.queuedFollowUps...)
		m.queuedSteering = nil
	}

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
	var files []app.IndexedFile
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
	parsed := app.ParseInput(raw)

	switch parsed.Kind {
	case app.InputSlash:
		outcome := app.HandleSlashCommand(m.rt, parsed.Command, parsed.Args)
		m.stats = m.rt.Stats()
		switch outcome.Action {
		case app.ActionQuit:
			return tea.Quit
		case app.ActionCompact:
			return m.startCompaction(outcome.ArgText)
		case app.ActionReloadHistory:
			m.loadItemsFromStore()
			if outcome.Notice != "" {
				m.appendNotice(outcome.Notice, false)
			}
			m.followTail = true
			m.refreshViewport()
			return nil
		default:
			if outcome.Err != nil {
				m.appendNotice(outcome.Err.Error(), true)
			} else if outcome.Notice != "" {
				m.appendNotice(outcome.Notice, false)
			}
			m.refreshViewport()
			return nil
		}

	case app.InputBashContext:
		return m.startBash(parsed.Command, false)

	case app.InputBashExcluded:
		return m.startBash(parsed.Command, true)

	default:
		return m.startPrompt(parsed.Raw)
	}
}

func (m *tuiModel) enqueueRunningInput(raw string) {
	parsed := app.ParseInput(raw)
	if parsed.Kind != app.InputPrompt {
		m.appendNotice("Wait for the active run to finish (or press Esc) before running /commands or !bash.", false)
		m.refreshViewport()
		return
	}
	if m.runningPrompt {
		content, _, warnings := app.BuildUserContentWithImages(m.rt.CWD(), parsed.Raw)
		for _, w := range warnings {
			m.appendNotice(w, true)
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

func (m *tuiModel) restoreUnsentQueue() {
	var leftover []string
	leftover = append(leftover, m.queuedSteering...)
	leftover = append(leftover, m.queuedFollowUps...)
	m.queuedSteering = nil
	m.queuedFollowUps = nil
	m.rt.ClearSteering()
	if len(leftover) == 0 {
		return
	}
	restored := strings.Join(leftover, "\n")
	if cur := m.composer.Value(); strings.TrimSpace(cur) != "" {
		restored = restored + "\n" + cur
	}
	m.composer.SetValue(restored)
	m.composer.CursorEnd()
	m.syncComposerHeight()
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
	content, imgLabels, warnings := app.BuildUserContentWithImages(m.rt.CWD(), prompt)
	for _, w := range warnings {
		m.appendNotice(w, true)
	}
	m.appendUser(prompt, imgLabels)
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
	m.viewport.SetContentLines(m.renderTranscriptLines())
	if m.followTail {
		m.viewport.GotoBottom()
	}
}
