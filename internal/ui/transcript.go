package ui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/app"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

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
	text       string
	textBuf    *strings.Builder // O(n) streaming accumulator; flushed to text on finish
	images     []string
	thought    string
	thoughtBuf *strings.Builder // O(n) streaming accumulator; flushed to thought on finish
	streaming  bool
	isError    bool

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
	lines        []string
	version      uint64
	width        int
	showThinking bool
	expandTools  bool
}

func (it *chatItem) touch() {
	it.version++
	it.cache.valid = false
}

func (it *chatItem) appendText(delta string) {
	if delta == "" {
		return
	}
	if it.textBuf == nil {
		it.textBuf = &strings.Builder{}
		if it.text != "" {
			it.textBuf.WriteString(it.text)
			it.text = ""
		}
	}
	it.textBuf.WriteString(delta)
	it.touch()
}

func (it *chatItem) appendThought(delta string) {
	if delta == "" {
		return
	}
	if it.thoughtBuf == nil {
		it.thoughtBuf = &strings.Builder{}
		if it.thought != "" {
			it.thoughtBuf.WriteString(it.thought)
			it.thought = ""
		}
	}
	it.thoughtBuf.WriteString(delta)
	it.touch()
}

func (it *chatItem) textContent() string {
	if it.textBuf != nil {
		return it.textBuf.String()
	}
	return it.text
}

func (it *chatItem) thoughtContent() string {
	if it.thoughtBuf != nil {
		return it.thoughtBuf.String()
	}
	return it.thought
}

func (it *chatItem) finishStreaming() {
	if it.textBuf != nil {
		it.text = it.textBuf.String()
		it.textBuf = nil
	}
	if it.thoughtBuf != nil {
		it.thought = it.thoughtBuf.String()
		it.thoughtBuf = nil
	}
	it.streaming = false
	it.touch()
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

// transcript is the single unified builder for visual transcript cards, fed by both
// live agent events and stored session entries so replay and live views never drift apart.
type transcript struct {
	items              []chatItem
	toolIndexByKey     map[string]int
	pendingToolIndices []int
}

func (t *transcript) resetTranscript() {
	t.items = nil
	t.toolIndexByKey = nil
	t.pendingToolIndices = nil
}

func (t *transcript) appendUser(text string, images []string) {
	if text == "" && len(images) == 0 {
		return
	}
	t.items = append(t.items, chatItem{kind: itemUser, text: text, images: images})
}

func (t *transcript) appendUserContent(c *genai.Content) {
	if c == nil {
		return
	}
	t.appendUser(llm.ContentText(c), app.InlineImageLabelsFromContent(c))
}

func (t *transcript) appendNotice(text string, isError bool) {
	if text == "" {
		return
	}
	t.items = append(t.items, chatItem{kind: itemNotice, text: text, isError: isError})
}

func (t *transcript) appendAssistant(thought, text string) {
	if thought == "" && text == "" {
		return
	}
	t.items = append(t.items, chatItem{
		kind:    itemAssistant,
		thought: thought,
		text:    text,
	})
}

func (t *transcript) ensureStreamingAssistant() *chatItem {
	if n := len(t.items); n > 0 && t.items[n-1].kind == itemAssistant && t.items[n-1].streaming {
		return &t.items[n-1]
	}
	t.items = append(t.items, chatItem{kind: itemAssistant, streaming: true})
	return &t.items[len(t.items)-1]
}

func (t *transcript) finishStreamingAssistant() {
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].kind == itemAssistant && t.items[i].streaming {
			t.items[i].finishStreaming()
			break
		}
	}
}

func (t *transcript) startTool(key string, call *genai.FunctionCall, done bool) int {
	if call == nil {
		return -1
	}
	if key == "" {
		key = call.ID
	}
	idx := len(t.items)
	t.items = append(t.items, chatItem{
		kind:     itemTool,
		toolKey:  key,
		toolCall: call,
		toolDone: done,
	})
	if t.toolIndexByKey == nil {
		t.toolIndexByKey = make(map[string]int)
	}
	if key != "" {
		t.toolIndexByKey[key] = idx
	}
	if call.ID != "" {
		t.toolIndexByKey[call.ID] = idx
	}
	t.pendingToolIndices = append(t.pendingToolIndices, idx)
	return idx
}

func (t *transcript) lookupToolIndex(key string) int {
	if key != "" && t.toolIndexByKey != nil {
		if idx, ok := t.toolIndexByKey[key]; ok && idx >= 0 && idx < len(t.items) {
			return idx
		}
	}
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].kind == itemTool && t.items[i].toolKey == key {
			return i
		}
	}
	return -1
}

func (t *transcript) removePendingTool(idx int) {
	for i, p := range t.pendingToolIndices {
		if p == idx {
			t.pendingToolIndices = append(t.pendingToolIndices[:i], t.pendingToolIndices[i+1:]...)
			return
		}
	}
}

func (t *transcript) updateTool(key, output string) {
	idx := t.lookupToolIndex(key)
	if idx < 0 {
		return
	}
	t.items[idx].toolOutput = output
	t.items[idx].touch()
}

func (t *transcript) finishToolByIndex(idx int, output, diff string, isErr bool) {
	if idx < 0 || idx >= len(t.items) {
		return
	}
	it := &t.items[idx]
	it.toolDone = true
	if output != "" {
		it.toolOutput = output
	}
	if diff != "" {
		it.toolDiff = diff
	}
	if isErr {
		it.isError = true
	}
	t.removePendingTool(idx)
	it.touch()
}

func (t *transcript) finishTool(key string, res *toolResultView, err error) {
	idx := t.lookupToolIndex(key)
	if idx < 0 {
		return
	}
	var output, diff string
	if res != nil {
		output = res.output
		diff = res.diff
	}
	isErr := err != nil
	if isErr && output == "" && t.items[idx].toolOutput == "" {
		output = err.Error()
	}
	t.finishToolByIndex(idx, output, diff, isErr)
}

type toolResultView struct {
	output string
	diff   string
}

func (t *transcript) applyToolResponses(responses []*genai.FunctionResponse, diffs map[string]string) {
	for respIdx, fr := range responses {
		idx := -1
		if fr.ID != "" && t.toolIndexByKey != nil {
			if found, ok := t.toolIndexByKey[fr.ID]; ok {
				idx = found
			}
		}
		if idx == -1 {
			for _, itemIdx := range t.pendingToolIndices {
				if itemIdx < len(t.items) && t.items[itemIdx].toolCall != nil && t.items[itemIdx].toolCall.Name == fr.Name {
					idx = itemIdx
					break
				}
			}
		}
		if idx < 0 {
			continue
		}
		text, isErr := llm.FunctionResponseText(fr)
		diff := ""
		if len(diffs) > 0 {
			if d, ok := diffs[fr.ID]; ok && fr.ID != "" {
				diff = d
			} else if d, ok := diffs[fmt.Sprintf("#%d", respIdx)]; ok {
				diff = d
			}
		}
		t.finishToolByIndex(idx, text, diff, isErr)
	}
}

func (t *transcript) startBash(cmd string, excluded bool) int {
	idx := len(t.items)
	t.items = append(t.items, chatItem{
		kind:         itemBash,
		bashCmd:      cmd,
		bashExcluded: excluded,
	})
	return idx
}

func (t *transcript) updateBash(output string) {
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].kind == itemBash && !t.items[i].bashDone {
			t.items[i].bashOutput = output
			t.items[i].touch()
			return
		}
	}
}

func (t *transcript) finishBash(rec *session.BashRecord, err error) {
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].kind == itemBash && !t.items[i].bashDone {
			it := &t.items[i]
			it.bashDone = true
			if rec != nil {
				it.bashOutput = rec.Output
				it.bashExitCode = rec.ExitCode
				it.bashCancel = rec.Cancelled
				it.bashTrunc = rec.Truncated
				it.bashSpill = rec.FullOutputPath
			}
			if err != nil {
				it.isError = true
				it.bashOutput = err.Error()
			}
			it.touch()
			return
		}
	}
}

func (t *transcript) appendCompaction(rec *session.CompactionRecord) {
	if rec == nil {
		return
	}
	t.items = append(t.items, chatItem{
		kind:           itemCompaction,
		compactSummary: rec.Summary,
		compactBefore:  rec.TokensBefore,
		compactRead:    rec.ReadFiles,
		compactMod:     rec.ModifiedFiles,
	})
}

func (t *transcript) loadEntries(entries []session.Entry) {
	t.resetTranscript()
	for _, e := range entries {
		t.applyEntry(e)
	}
}

func (t *transcript) applyEntry(e session.Entry) {
	switch e.Type {
	case session.EntryContent:
		if e.Content == nil {
			return
		}
		switch e.Content.Role {
		case genai.RoleUser:
			if responses := llm.ContentFunctionResponses(e.Content); len(responses) > 0 {
				t.applyToolResponses(responses, e.ToolDiffs)
			}
			t.appendUser(llm.ContentText(e.Content), app.InlineImageLabelsFromEntry(e))
		case genai.RoleModel:
			t.appendAssistant(llm.ContentThoughts(e.Content), llm.ContentText(e.Content))
			for _, call := range llm.ContentFunctionCalls(e.Content) {
				t.startTool(call.ID, call, true)
			}
		}

	case session.EntryBash:
		if e.Bash != nil {
			t.startBash(e.Bash.Command, e.Bash.ExcludeFromContext)
			t.finishBash(e.Bash, nil)
		}

	case session.EntryCompaction:
		t.appendCompaction(e.Compaction)
	}
}

func (t *transcript) hasActiveSpinnerItem() bool {
	for i := len(t.items) - 1; i >= 0; i-- {
		switch t.items[i].kind {
		case itemTool:
			if !t.items[i].toolDone {
				return true
			}
		case itemBash:
			if !t.items[i].bashDone {
				return true
			}
		}
	}
	return false
}

func (t *transcript) activeToolsSummary(latestName string) string {
	active := 0
	lastActiveName := latestName
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].kind == itemTool && !t.items[i].toolDone {
			active++
			if lastActiveName == "" && t.items[i].toolCall != nil {
				lastActiveName = t.items[i].toolCall.Name
			}
		}
	}
	switch {
	case active == 0:
		return "Thinking..."
	case active == 1 && lastActiveName != "":
		return fmt.Sprintf("Running %s...", lastActiveName)
	default:
		return fmt.Sprintf("Running %d tools...", active)
	}
}

// --- Live event application and session reload on tuiModel ---

func (m *tuiModel) loadItemsFromStore() {
	m.loadEntries(m.rt.Store().Entries())
}

func (m *tuiModel) applyAgentEvent(ev agent.Event) {
	switch ev.Kind {
	case agent.EventThoughtDelta:
		m.runLabel = "Thinking..."
		m.ensureStreamingAssistant().appendThought(ev.Delta)

	case agent.EventTextDelta:
		m.runLabel = "Responding..."
		m.ensureStreamingAssistant().appendText(ev.Delta)

	case agent.EventAssistantEnd:
		m.finishStreamingAssistant()

	case agent.EventToolStart:
		if ev.FunctionCall != nil {
			m.startTool(ev.CallKey, ev.FunctionCall, false)
			m.runLabel = m.activeToolsSummary(ev.FunctionCall.Name)
		}

	case agent.EventToolUpdate:
		m.updateTool(ev.CallKey, ev.Output)

	case agent.EventToolEnd:
		var resView *toolResultView
		if ev.ToolResult != nil {
			resView = &toolResultView{output: ev.ToolResult.Output, diff: ev.ToolResult.Diff}
		}
		m.finishTool(ev.CallKey, resView, ev.Err)
		m.runLabel = m.activeToolsSummary("")

	case agent.EventBashStart:
		m.startBash(ev.Command, ev.ExcludeFromContext)

	case agent.EventBashUpdate:
		m.updateBash(ev.Output)

	case agent.EventBashEnd:
		m.finishBash(ev.Bash, ev.Err)
		if ev.Err != nil {
			m.runErrorShown = true
		}

	case agent.EventCompactionStart:
		m.runLabel = fmt.Sprintf("Compacting context (%s)...", ev.Reason)

	case agent.EventCompactionEnd:
		if ev.Err != nil {
			m.runErrorShown = true
			m.appendNotice("Compaction failed: "+ev.Err.Error(), true)
		} else {
			m.appendCompaction(ev.Compaction)
		}

	case agent.EventSteeringInjected:
		if len(m.queuedSteering) > 0 {
			m.queuedSteering = m.queuedSteering[1:]
		}
		m.appendUserContent(ev.Content)

	case agent.EventError:
		if ev.Err != nil {
			m.runErrorShown = true
			m.appendNotice(ev.Err.Error(), true)
		}
	}
}

// --- Transcript rendering ---

func (m *tuiModel) renderTranscriptLines() []string {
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
		return strings.Split("\n"+m.styles.itemPad.Render(welcome), "\n")
	}

	totalLines := 0
	nonEmpty := 0
	itemLines := make([][]string, len(m.items))
	for i := range m.items {
		it := &m.items[i]
		var lines []string
		if it.isFinished() && it.cache.valid &&
			it.cache.version == it.version &&
			it.cache.width == contentWidth &&
			it.cache.showThinking == m.showThinking &&
			it.cache.expandTools == m.expandTools {
			lines = it.cache.lines
		} else {
			rendered := m.renderItem(it, contentWidth)
			if rendered != "" {
				rendered = m.styles.itemPad.Render(rendered)
				lines = strings.Split(rendered, "\n")
			}
			if it.isFinished() {
				it.cache = itemRenderCache{
					valid:        true,
					lines:        lines,
					version:      it.version,
					width:        contentWidth,
					showThinking: m.showThinking,
					expandTools:  m.expandTools,
				}
			} else {
				it.cache.valid = false
			}
		}
		if len(lines) > 0 {
			itemLines[i] = lines
			totalLines += len(lines)
			nonEmpty++
		}
	}

	if nonEmpty == 0 {
		return nil
	}
	out := make([]string, 0, totalLines+nonEmpty-1)
	first := true
	for _, lines := range itemLines {
		if len(lines) == 0 {
			continue
		}
		if !first {
			out = append(out, "")
		}
		first = false
		out = append(out, lines...)
	}
	return out
}

func (m *tuiModel) renderItem(it *chatItem, width int) string {
	switch it.kind {
	case itemUser:
		var sections []string
		sections = append(sections, m.styles.userLabel.Render("you"))
		if txt := it.textContent(); txt != "" {
			sections = append(sections, wrapLine(txt, max(20, width-4)))
		}
		if len(it.images) > 0 {
			sections = append(sections, m.styles.dim.Render("attached: "+strings.Join(it.images, ", ")))
		}
		return m.styles.userBlock.Render(strings.Join(sections, "\n"))

	case itemAssistant:
		var sections []string
		sections = append(sections, m.styles.assistLabel.Render("gemini"))
		if thought := it.thoughtContent(); thought != "" {
			if m.showThinking {
				sections = append(sections, m.styles.thoughtHeader.Render("thinking"))
				sections = append(sections, m.styles.thoughtBody.Render(wrapLine(strings.TrimSpace(thought), max(20, width-4))))
			} else {
				sections = append(sections, m.styles.thoughtHeader.Render(
					fmt.Sprintf("[thinking · %d chars · Ctrl+T to show]", utf8.RuneCountInString(thought)),
				))
			}
		}
		if txt := it.textContent(); txt != "" {
			sections = append(sections, m.styles.renderMarkdownLight(txt, max(20, width-2)))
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
				body = m.styles.renderSnippetStyled(it.toolOutput, 10, m.expandTools, m.styles.diffDel)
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
		title := fmt.Sprintf("Context compacted (~%s tokens summarized)", app.FormatTokens(it.compactBefore))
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
		body := wrapLine(it.textContent(), max(20, width-4))
		if it.isError {
			return m.styles.errorNotice.Render("error: " + body)
		}
		return m.styles.systemNotice.Render(body)
	}
	return ""
}
