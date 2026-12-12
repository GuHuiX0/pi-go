package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

// RunTUI launches the full-screen Bubble Tea interactive terminal interface.
func RunTUI(rt *agent.Runtime, initialPrompt string) error {
	m := newTUIModel(rt, initialPrompt)
	p := tea.NewProgram(
		m,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)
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
}

// --- Bubble Tea messages ---

type agentEventMsg struct{ ev agent.Event }
type runFinishedMsg struct{ err error }
type tickStatusMsg time.Time
type submitEnterMsg struct{ seq int }
type pasteBurstCheckMsg struct{}

const (
	enterSubmitDelay    = 50 * time.Millisecond
	pasteCharInterval   = 25 * time.Millisecond
	pasteBurstCheckStep = 40 * time.Millisecond
	pasteBurstQuiet     = 80 * time.Millisecond
)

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

	running      bool
	runLabel     string
	runStartedAt time.Time
	cancelRun    context.CancelFunc
	streamCh     chan tea.Msg

	history    []string
	historyIdx int
	draft      string

	lastCtrlC     time.Time
	initialPrompt string
	stats         agent.SessionStats
	lastView      string

	// Paste detection, O(1) paste buffering, and Enter debounce (handles Windows coninput pastes).
	pendingEnter   bool
	enterSeq       int
	inPasteBurst   bool
	pasteViewDirty bool
	pasteBuf       strings.Builder
	rapidRunes     int
	lastKeyAt      time.Time
	lastPastedCR   time.Time
}

func newTUIModel(rt *agent.Runtime, initialPrompt string) *tuiModel {
	ta := textarea.New()
	ta.Placeholder = "Ask anything... (/help for commands, !cmd for bash, Alt+Enter for newline)"
	ta.SetPromptFunc(2, func(lineIdx int) string {
		if lineIdx == 0 {
			return "› "
		}
		return "  "
	})
	ta.ShowLineNumbers = false
	ta.SetHeight(1)
	ta.CharLimit = 0
	ta.MaxHeight = 0
	ta.MaxWidth = 0
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.FocusedStyle.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	ta.BlurredStyle.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	// Disable textarea's default Enter so we handle Enter=submit and Alt+Enter/Ctrl+J=newline.
	ta.KeyMap.InsertNewline.SetKeys("alt+enter", "ctrl+j")
	// Allow both Ctrl+V (where terminal passes it through) and Alt+V for instant clipboard paste.
	ta.KeyMap.Paste.SetKeys("ctrl+v", "alt+v")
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

type submitInitialMsg string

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

	case submitEnterMsg:
		if !m.pendingEnter || msg.seq != m.enterSeq {
			return m, nil
		}
		m.pendingEnter = false
		return m, m.commitComposer()

	case pasteBurstCheckMsg:
		if !m.inPasteBurst {
			return m, nil
		}
		if time.Since(m.lastKeyAt) < pasteBurstQuiet {
			m.pasteViewDirty = true
			return m, tickPasteCheck()
		}
		m.flushPasteBurst()
		return m, nil

	case agentEventMsg:
		m.applyAgentEvent(msg.ev)
		if msg.ev.Kind == agent.EventUsage || msg.ev.Kind == agent.EventAssistantEnd ||
			msg.ev.Kind == agent.EventCompactionEnd || msg.ev.Kind == agent.EventBashEnd {
			m.stats = m.rt.Stats()
		}
		m.refreshViewport()
		if m.streamCh != nil {
			return m, waitStreamMsg(m.streamCh)
		}
		return m, nil

	case runFinishedMsg:
		m.running = false
		m.runLabel = ""
		m.cancelRun = nil
		m.streamCh = nil
		// Mark any still-streaming assistant bubble finished.
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemAssistant && m.items[i].streaming {
				m.items[i].streaming = false
				break
			}
		}
		if msg.err != nil && errors.Is(msg.err, context.Canceled) {
			m.items = append(m.items, chatItem{kind: itemNotice, text: "Cancelled."})
		}
		m.stats = m.rt.Stats()
		m.composer.Focus()
		m.refreshViewport()
		return m, nil

	case tea.MouseMsg:
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		m.followTail = m.viewport.AtBottom()
		return m, cmd

	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	var cmd tea.Cmd
	if !m.running {
		m.composer, cmd = m.composer.Update(msg)
		m.syncComposerHeight()
	}
	return m, cmd
}

func tickPasteCheck() tea.Cmd {
	return tea.Tick(pasteBurstCheckStep, func(time.Time) tea.Msg {
		return pasteBurstCheckMsg{}
	})
}

func (m *tuiModel) startPasteBurst() tea.Cmd {
	if m.inPasteBurst {
		return nil
	}
	m.inPasteBurst = true
	m.pasteViewDirty = true
	return tickPasteCheck()
}

func (m *tuiModel) flushPasteBurst() {
	m.inPasteBurst = false
	m.pasteViewDirty = false
	m.rapidRunes = 0
	if m.pasteBuf.Len() > 0 {
		text := m.pasteBuf.String()
		m.pasteBuf.Reset()
		m.composer.InsertString(text)
	}
	m.syncComposerHeight()
}

func (m *tuiModel) cancelPasteBurst() {
	m.inPasteBurst = false
	m.pasteViewDirty = false
	m.pendingEnter = false
	m.rapidRunes = 0
	m.pasteBuf.Reset()
}

func (m *tuiModel) commitComposer() tea.Cmd {
	if m.running {
		return nil
	}
	raw := strings.TrimSpace(m.composer.Value())
	if raw == "" {
		return nil
	}
	m.composer.Reset()
	m.historyIdx = -1
	m.draft = ""
	m.syncComposerHeight()
	m.recordHistory(raw)
	m.followTail = true
	return m.handleUserSubmit(raw)
}

func (m *tuiModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	now := time.Now()
	sinceLast := now.Sub(m.lastKeyAt)
	m.lastKeyAt = now

	// Always allow immediate Esc / Ctrl+C abort even during a massive paste burst.
	if m.inPasteBurst && (msg.Type == tea.KeyCtrlC || msg.Type == tea.KeyEscape) {
		m.cancelPasteBurst()
		return m, nil
	}

	// Fast O(1) path while draining a Windows coninput paste burst:
	// append straight into pasteBuf without invoking textarea.Update or re-rendering per character.
	if m.inPasteBurst && !msg.Paste {
		switch msg.Type {
		case tea.KeyEnter:
			m.pasteBuf.WriteByte('\n')
			m.lastPastedCR = now
			return m, nil
		case tea.KeyCtrlJ:
			if now.Sub(m.lastPastedCR) >= pasteCharInterval {
				m.pasteBuf.WriteByte('\n')
			}
			return m, nil
		case tea.KeySpace:
			m.pasteBuf.WriteByte(' ')
			return m, nil
		case tea.KeyTab:
			m.pasteBuf.WriteString("    ")
			return m, nil
		case tea.KeyRunes:
			for _, r := range msg.Runes {
				m.pasteBuf.WriteRune(r)
			}
			return m, nil
		default:
			// Non-paste control key arrived: flush buffered text first and handle normally.
			m.flushPasteBurst()
		}
	}

	// 1. True bracketed paste (Unix/macOS/VT terminals): insert verbatim, never trigger submit/shortcuts.
	if msg.Paste {
		if m.running {
			return m, nil
		}
		m.pendingEnter = false
		if msg.Type == tea.KeyEnter {
			m.composer.InsertString("\n")
		} else if len(msg.Runes) > 0 {
			text := strings.ReplaceAll(string(msg.Runes), "\r\n", "\n")
			text = strings.ReplaceAll(text, "\r", "\n")
			m.composer.InsertString(text)
		}
		m.syncComposerHeight()
		return m, nil
	}

	// 2. If another printable character, Tab, or Enter arrives while Enter submit is pending
	// (Windows coninput non-bracketed paste), switch to O(1) paste buffering with "\n" instead of submitting.
	if m.pendingEnter {
		isPasteContinuation := msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace || msg.Type == tea.KeyTab ||
			(msg.Type == tea.KeyEnter && !msg.Alt) || msg.Type == tea.KeyCtrlJ
		m.pendingEnter = false
		if isPasteContinuation && !m.running {
			cmd := m.startPasteBurst()
			m.pasteBuf.WriteByte('\n')
			m.lastPastedCR = now
			switch msg.Type {
			case tea.KeyEnter:
				m.pasteBuf.WriteByte('\n')
			case tea.KeySpace:
				m.pasteBuf.WriteByte(' ')
			case tea.KeyTab:
				m.pasteBuf.WriteString("    ")
			case tea.KeyRunes:
				for _, r := range msg.Runes {
					m.pasteBuf.WriteRune(r)
				}
			}
			return m, cmd
		}
	}

	// 3. Detect start of a rapid rune burst (Windows Console pastes deliver chars <25ms apart).
	if !m.running && (msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace || msg.Type == tea.KeyTab) {
		if sinceLast < pasteCharInterval {
			m.rapidRunes++
			if m.rapidRunes >= 4 {
				cmd := m.startPasteBurst()
				switch msg.Type {
				case tea.KeySpace:
					m.pasteBuf.WriteByte(' ')
				case tea.KeyTab:
					m.pasteBuf.WriteString("    ")
				case tea.KeyRunes:
					for _, r := range msg.Runes {
						m.pasteBuf.WriteRune(r)
					}
				}
				return m, cmd
			}
		} else {
			m.rapidRunes = 1
		}
	}

	switch msg.String() {
	case "ctrl+c":
		m.cancelPasteBurst()
		if m.running && m.cancelRun != nil {
			m.cancelRun()
			return m, nil
		}
		if strings.TrimSpace(m.composer.Value()) != "" {
			m.composer.Reset()
			m.historyIdx = -1
			m.syncComposerHeight()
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

	case "ctrl+t":
		m.showThinking = !m.showThinking
		m.refreshViewport()
		return m, nil

	case "ctrl+o":
		m.expandTools = !m.expandTools
		m.refreshViewport()
		return m, nil

	case "pgup", "ctrl+u":
		m.viewport.HalfViewUp()
		m.followTail = m.viewport.AtBottom()
		return m, nil

	case "pgdown":
		m.viewport.HalfViewDown()
		m.followTail = m.viewport.AtBottom()
		return m, nil

	case "enter":
		if m.running {
			return m, nil
		}
		// Debounce Enter briefly so non-bracketed multi-line pastes turn Enter into "\n" instead of splitting prompts.
		m.pendingEnter = true
		m.enterSeq++
		seq := m.enterSeq
		return m, tea.Tick(enterSubmitDelay, func(time.Time) tea.Msg {
			return submitEnterMsg{seq: seq}
		})

	case "up":
		if !m.running && m.composer.Line() == 0 && len(m.history) > 0 {
			if m.historyIdx == -1 {
				m.draft = m.composer.Value()
				m.historyIdx = len(m.history) - 1
			} else if m.historyIdx > 0 {
				m.historyIdx--
			}
			m.composer.SetValue(m.history[m.historyIdx])
			m.composer.CursorEnd()
			m.syncComposerHeight()
			return m, nil
		}

	case "down":
		if !m.running && m.historyIdx != -1 && m.composer.Line() == m.composer.LineCount()-1 {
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

	if m.running {
		// Allow arrow scrolling while agent is working.
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		m.followTail = m.viewport.AtBottom()
		return m, cmd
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

func (m *tuiModel) startAsyncRun(label string, fn func(ctx context.Context, emit func(agent.Event)) error) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan tea.Msg, 128)

	m.running = true
	m.runLabel = label
	m.runStartedAt = time.Now()
	m.cancelRun = cancel
	m.streamCh = ch
	m.composer.Blur()

	go func() {
		defer close(ch)
		err := fn(ctx, func(ev agent.Event) {
			ch <- agentEventMsg{ev: ev}
		})
		ch <- runFinishedMsg{err: err}
	}()

	return tea.Batch(m.spinner.Tick, tickStatus(), waitStreamMsg(ch))
}

func (m *tuiModel) startPrompt(prompt string) tea.Cmd {
	m.items = append(m.items, chatItem{kind: itemUser, text: prompt})
	m.refreshViewport()
	return m.startAsyncRun("Thinking...", func(ctx context.Context, emit func(agent.Event)) error {
		return m.rt.Prompt(ctx, prompt, emit)
	})
}

func (m *tuiModel) startBash(command string, excluded bool) tea.Cmd {
	return m.startAsyncRun("Running shell command...", func(ctx context.Context, emit func(agent.Event)) error {
		_, err := m.rt.ExecBash(ctx, command, excluded, emit)
		return err
	})
}

func (m *tuiModel) startCompaction(instructions string) tea.Cmd {
	return m.startAsyncRun("Compacting context...", func(ctx context.Context, emit func(agent.Event)) error {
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

func (m *tuiModel) applyAgentEvent(ev agent.Event) {
	switch ev.Kind {
	case agent.EventThoughtDelta:
		m.runLabel = "Thinking..."
		item := m.ensureStreamingAssistant()
		item.thought += ev.Delta

	case agent.EventTextDelta:
		m.runLabel = "Responding..."
		item := m.ensureStreamingAssistant()
		item.text += ev.Delta

	case agent.EventAssistantEnd:
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemAssistant && m.items[i].streaming {
				m.items[i].streaming = false
				break
			}
		}

	case agent.EventToolStart:
		if ev.FunctionCall != nil {
			m.runLabel = fmt.Sprintf("Running %s...", ev.FunctionCall.Name)
			m.items = append(m.items, chatItem{
				kind:     itemTool,
				toolKey:  ev.CallKey,
				toolCall: ev.FunctionCall,
			})
		}

	case agent.EventToolUpdate:
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].kind == itemTool && m.items[i].toolKey == ev.CallKey {
				m.items[i].toolOutput = ev.Output
				break
			}
		}

	case agent.EventToolEnd:
		m.runLabel = "Thinking..."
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
				break
			}
		}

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
				}
				break
			}
		}

	case agent.EventCompactionStart:
		m.runLabel = fmt.Sprintf("Compacting context (%s)...", ev.Reason)

	case agent.EventCompactionEnd:
		if ev.Err != nil {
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

	case agent.EventError:
		if ev.Err != nil {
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
					for _, fr := range responses {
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
							if out, ok := fr.Response["output"].(string); ok {
								m.items[idx].toolOutput = out
							} else if errMsg, ok := fr.Response["error"].(string); ok {
								m.items[idx].toolOutput = errMsg
								m.items[idx].isError = true
							} else if b, err := json.Marshal(fr.Response); err == nil {
								m.items[idx].toolOutput = string(b)
							}
						}
					}
				}
				if text := llm.ContentText(e.Content); text != "" {
					m.items = append(m.items, chatItem{kind: itemUser, text: text})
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
			// bubbles/textarea scrolls down when a newline is inserted at the previous height;
			// re-applying the value resets its internal viewport YOffset to 0 while keeping cursor position.
			val := m.composer.Value()
			row := m.composer.Line()
			info := m.composer.LineInfo()
			col := info.StartColumn + info.CharOffset
			m.composer.SetValue(val)
			for m.composer.Line() > row {
				m.composer.CursorUp()
			}
			m.composer.SetCursor(col)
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
		m.viewport = viewport.New(vpWidth, vpHeight)
		m.viewport.MouseWheelEnabled = true
		m.ready = true
	} else {
		m.viewport.Width = vpWidth
		m.viewport.Height = vpHeight
	}
}

func (m *tuiModel) refreshViewport() {
	if !m.ready {
		return
	}
	content := m.renderTranscript()
	m.viewport.SetContent(content)
	if m.followTail {
		m.viewport.GotoBottom()
	}
}

func (m *tuiModel) renderTranscript() string {
	contentWidth := max(24, m.width-2)
	if len(m.items) == 0 {
		welcome := strings.Join([]string{
			m.styles.heading.Render("pi-go · minimal Gemini coding agent"),
			m.styles.dim.Render("Tools: read, write, edit, bash"),
			m.styles.dim.Render("Type a prompt, /help for commands, or !<cmd> to run bash."),
		}, "\n")
		return "\n" + lipgloss.NewStyle().Padding(0, 1).Render(welcome)
	}

	blocks := make([]string, 0, len(m.items))
	for _, it := range m.items {
		if rendered := m.renderItem(it, contentWidth); rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	return lipgloss.NewStyle().Padding(0, 1).Render(strings.Join(blocks, "\n\n"))
}

func (m *tuiModel) renderItem(it chatItem, width int) string {
	switch it.kind {
	case itemUser:
		body := wrapLine(it.text, max(20, width-4))
		return m.styles.userBlock.Render(m.styles.userLabel.Render("you") + "\n" + body)

	case itemAssistant:
		var sections []string
		sections = append(sections, m.styles.assistLabel.Render("gemini"))
		if it.thought != "" {
			if m.showThinking {
				sections = append(sections, m.styles.thoughtHeader.Render("thinking"))
				sections = append(sections, m.styles.thoughtBody.Render(wrapLine(strings.TrimSpace(it.thought), max(20, width-4))))
			} else {
				sections = append(sections, m.styles.thoughtHeader.Render(
					fmt.Sprintf("[thinking · %d chars · Ctrl+T to show]", len(it.thought)),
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
			m.styles.toolArg.Render(formatToolCallArg(it.toolCall)),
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
				if toolName == "read" && !m.expandTools {
					maxLines = 6
				}
				body = m.styles.renderSnippet(it.toolOutput, maxLines, m.expandTools)
			}
		}
		inner := header
		if body != "" {
			inner += "\n" + body
		}
		return m.styles.toolBorder.Width(max(24, width-2)).Render(inner)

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
		return m.styles.bashBorder.Width(max(24, width-2)).Render(inner)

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

func (m *tuiModel) View() string {
	if !m.ready {
		return "Initializing pi-go..."
	}

	// During a high-speed paste burst, avoid re-rendering Lipgloss / textarea per character.
	if m.inPasteBurst && !m.pasteViewDirty && m.lastView != "" {
		return m.lastView
	}
	m.pasteViewDirty = false

	stats := m.stats

	// 1. Header bar.
	cwdShort := filepath.ToSlash(stats.CWD)
	if maxCWD := max(16, m.width-34); len(cwdShort) > maxCWD {
		cwdShort = "..." + cwdShort[len(cwdShort)-maxCWD+3:]
	}
	headerLeft := m.styles.headerBrand.Render("pi-go") + "  " + m.styles.headerMeta.Render(cwdShort)
	headerRight := m.styles.headerMeta.Render("session:" + stats.SessionID)
	headerGap := max(1, m.width-lipgloss.Width(headerLeft)-lipgloss.Width(headerRight)-2)
	header := m.styles.headerBar.Width(m.width).Render(headerLeft + strings.Repeat(" ", headerGap) + headerRight)

	// 2. Status / hint line.
	var statusText string
	switch {
	case m.inPasteBurst:
		statusText = m.styles.statusLine.Render(
			fmt.Sprintf("Pasting... (%d bytes buffered · Esc to cancel)", m.pasteBuf.Len()),
		)
	case m.running:
		elapsed := time.Since(m.runStartedAt).Round(time.Second)
		statusText = m.styles.statusLine.Render(
			fmt.Sprintf("%s %s (%s)  ·  Esc to cancel", m.spinner.View(), m.runLabel, elapsed),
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
	var composerInner string
	if m.inPasteBurst {
		composerInner = m.styles.dim.Render(fmt.Sprintf("› Pasting %d bytes...", m.pasteBuf.Len()))
	} else {
		composerInner = m.composer.View()
	}
	composerBox := boxStyle.Width(max(20, m.width-2)).Render(composerInner)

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
	footerRight := m.styles.footerDim.Render("Alt+V paste · Ctrl+T think · /help")

	footerContent := footerLeft + "   " + footerMid
	gap := m.width - lipgloss.Width(footerContent) - lipgloss.Width(footerRight) - 2
	if gap >= 2 {
		footerContent += strings.Repeat(" ", gap) + footerRight
	}
	footer := m.styles.footerBar.Width(m.width).Render(footerContent)

	out := lipgloss.JoinVertical(
		lipgloss.Left,
		header,
		m.viewport.View(),
		statusText,
		composerBox,
		footer,
	)
	m.lastView = out
	return out
}
