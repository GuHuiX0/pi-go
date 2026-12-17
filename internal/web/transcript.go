package web

import (
	"fmt"
	"strings"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/app"
	"pi-go/internal/llm"
	"pi-go/internal/session"
	"pi-go/internal/tool"
)

// ImageAttachmentDTO describes a renderable image attachment on a user transcript card.
type ImageAttachmentDTO struct {
	Label    string `json:"label"`
	SHA256   string `json:"sha256,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Size     int    `json:"size,omitempty"`
	URL      string `json:"url,omitempty"`
}

// ViewItem is the JSON-serializable transcript card sent to WebUI clients in snapshots.
type ViewItem struct {
	Span            *session.Span `json:"span,omitempty"`
	Deferred        bool          `json:"deferred,omitempty"`
	ID              string        `json:"id"`
	EntryID         string        `json:"entryId,omitempty"`
	ResponseEntryID string        `json:"responseEntryId,omitempty"`
	Kind            string        `json:"kind"` // user, assistant, tool, bash, compaction, notice

	// user / assistant / notice
	Text       string               `json:"text,omitempty"`
	ImageRefs  []ImageAttachmentDTO `json:"imageRefs,omitempty"`
	Thought    string               `json:"thought,omitempty"`
	StopReason string               `json:"stopReason,omitempty"`
	Streaming  bool                 `json:"streaming,omitempty"`
	IsError    bool                 `json:"isError,omitempty"`

	// tool
	ToolKey      string `json:"toolKey,omitempty"`
	ToolName     string `json:"toolName,omitempty"`
	ToolArg      string `json:"toolArg,omitempty"`
	ToolCmd      string `json:"toolCmd,omitempty"`
	ToolMeta     string `json:"toolMeta,omitempty"`
	ToolOutput   string `json:"toolOutput,omitempty"`
	ToolDiff     string `json:"toolDiff,omitempty"`
	ToolDone     bool   `json:"toolDone,omitempty"`
	ToolReadOnly bool   `json:"toolReadOnly,omitempty"`

	// bash
	BashCmd       string `json:"bashCmd,omitempty"`
	BashExcluded  bool   `json:"bashExcluded,omitempty"`
	BashOutput    string `json:"bashOutput,omitempty"`
	BashExitCode  int    `json:"bashExitCode,omitempty"`
	BashDone      bool   `json:"bashDone,omitempty"`
	BashCancelled bool   `json:"bashCancelled,omitempty"`
	BashTruncated bool   `json:"bashTruncated,omitempty"`
	BashSpill     string `json:"bashSpill,omitempty"`

	// compaction
	CompactSummary     string   `json:"compactSummary,omitempty"`
	CompactBefore      int      `json:"compactBefore,omitempty"`
	CompactFirstKeptID string   `json:"compactFirstKeptId,omitempty"`
	CompactReason      string   `json:"compactReason,omitempty"`
	CompactRead        []string `json:"compactRead,omitempty"`
	CompactMod         []string `json:"compactMod,omitempty"`
}

type liveItem struct {
	item       ViewItem
	textBuf    *strings.Builder
	thoughtBuf *strings.Builder
}

func (li *liveItem) appendText(delta string) {
	if delta == "" {
		return
	}
	if li.textBuf == nil {
		li.textBuf = &strings.Builder{}
		if li.item.Text != "" {
			li.textBuf.WriteString(li.item.Text)
			li.item.Text = ""
		}
	}
	li.textBuf.WriteString(delta)
}

func (li *liveItem) appendThought(delta string) {
	if delta == "" {
		return
	}
	if li.thoughtBuf == nil {
		li.thoughtBuf = &strings.Builder{}
		if li.item.Thought != "" {
			li.thoughtBuf.WriteString(li.item.Thought)
			li.item.Thought = ""
		}
	}
	li.thoughtBuf.WriteString(delta)
}

func (li *liveItem) finishStreaming() {
	if li.textBuf != nil {
		li.item.Text = li.textBuf.String()
		li.textBuf = nil
	}
	if li.thoughtBuf != nil {
		li.item.Thought = li.thoughtBuf.String()
		li.thoughtBuf = nil
	}
	li.item.Streaming = false
}

func (li *liveItem) materialize() ViewItem {
	out := li.item
	if li.textBuf != nil {
		out.Text = li.textBuf.String()
	}
	if li.thoughtBuf != nil {
		out.Thought = li.thoughtBuf.String()
	}
	if len(li.item.ImageRefs) > 0 {
		out.ImageRefs = append([]ImageAttachmentDTO(nil), li.item.ImageRefs...)
	}
	if len(li.item.CompactRead) > 0 {
		out.CompactRead = append([]string(nil), li.item.CompactRead...)
	}
	if len(li.item.CompactMod) > 0 {
		out.CompactMod = append([]string(nil), li.item.CompactMod...)
	}
	return out
}

// webTranscript mirrors the current session plus any in-flight streaming items so
// page reloads and newly connected SSE tabs always receive a complete atomic snapshot.
type webTranscript struct {
	seq                uint64
	items              []liveItem
	toolIndexByKey     map[string]int
	pendingToolIndices []int
}

func (t *webTranscript) nextID() string {
	t.seq++
	return fmt.Sprintf("i%d", t.seq)
}

func (t *webTranscript) reset() {
	t.items = nil
	t.toolIndexByKey = nil
	t.pendingToolIndices = nil
}

// sidebarPreview ignores transient notices such as /help. An image or
// shell command counts as a conversation even without any prompt text.
func (t *webTranscript) sidebarPreview() (preview string, empty bool) {
	for i := range t.items {
		it := &t.items[i].item
		switch it.Kind {
		case "notice":
			continue
		case "bash":
			return "!" + shortPreview(it.BashCmd), false
		case "user":
			if it.Text == "" && len(it.ImageRefs) > 0 {
				return "Image attachment", false
			}
			return shortPreview(it.Text), false
		default:
			return "", false
		}
	}
	return "", true
}

func (t *webTranscript) snapshot() []ViewItem {
	return t.page(max(0, len(t.items)-historyWindow), historyWindow)
}

func toImageDTOs(refs []app.ImageAttachmentRef) []ImageAttachmentDTO {
	if len(refs) == 0 {
		return nil
	}
	dtos := make([]ImageAttachmentDTO, len(refs))
	for i, r := range refs {
		dto := ImageAttachmentDTO{
			Label:    r.Label,
			SHA256:   r.SHA256,
			MIMEType: r.MIMEType,
			Size:     r.Size,
		}
		if _, ok := app.NormalizeImageMIME(r.MIMEType); ok && session.IsValidSHA256Hex(r.SHA256) {
			dto.URL = "/api/blobs/" + r.SHA256
		}
		dtos[i] = dto
	}
	return dtos
}

func (t *webTranscript) appendUser(entryID, text string, refs []app.ImageAttachmentRef) *ViewItem {
	if text == "" && len(refs) == 0 {
		return nil
	}
	item := ViewItem{
		ID:        t.nextID(),
		EntryID:   entryID,
		Kind:      "user",
		Text:      text,
		ImageRefs: toImageDTOs(refs),
	}
	t.items = append(t.items, liveItem{item: item})
	return &t.items[len(t.items)-1].item
}

func (t *webTranscript) appendNotice(text string, isError bool) *ViewItem {
	if text == "" {
		return nil
	}
	item := ViewItem{
		ID:      t.nextID(),
		Kind:    "notice",
		Text:    text,
		IsError: isError,
	}
	t.items = append(t.items, liveItem{item: item})
	return &t.items[len(t.items)-1].item
}

func (t *webTranscript) appendAssistant(entryID, thought, text, stopReason string, span *session.Span) {
	if thought == "" && text == "" && span == nil {
		return
	}
	t.items = append(t.items, liveItem{
		item: ViewItem{
			ID:      t.nextID(),
			EntryID: entryID,
			Kind:    "assistant",
			Thought: thought, Span: span,
			Text:       text,
			StopReason: stopReason,
		},
	})
}

func (t *webTranscript) ensureStreamingAssistant() (*liveItem, bool) {
	if n := len(t.items); n > 0 && t.items[n-1].item.Kind == "assistant" && t.items[n-1].item.Streaming {
		return &t.items[n-1], false
	}
	t.items = append(t.items, liveItem{
		item: ViewItem{
			ID:        t.nextID(),
			Kind:      "assistant",
			Streaming: true,
		},
	})
	return &t.items[len(t.items)-1], true
}

func (t *webTranscript) finishStreamingAssistant(entryID, stopReason string, span *session.Span) string {
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].item.Kind == "assistant" && t.items[i].item.Streaming {
			if entryID != "" {
				t.items[i].item.EntryID = entryID
			}
			if stopReason != "" {
				t.items[i].item.StopReason = stopReason
			}
			if span != nil {
				t.items[i].item.Span = span
			}
			t.items[i].finishStreaming()
			return t.items[i].item.ID
		}
	}
	return ""
}

func (t *webTranscript) startTool(rt *agent.Runtime, entryID, key string, call *genai.FunctionCall, done bool) *ViewItem {
	if call == nil {
		return nil
	}
	if key == "" {
		key = call.ID
	}
	var toolCmd string
	if rawCmd, ok := call.Args["command"].(string); ok {
		toolCmd = strings.TrimRight(rawCmd, "\r\n")
	}
	idx := len(t.items)
	item := ViewItem{
		ID:           t.nextID(),
		EntryID:      entryID,
		Kind:         "tool",
		ToolKey:      key,
		ToolName:     call.Name,
		ToolArg:      rt.SummarizeToolCall(call),
		ToolCmd:      toolCmd,
		ToolDone:     done,
		ToolReadOnly: rt.IsReadOnlyTool(call.Name),
	}
	t.items = append(t.items, liveItem{item: item})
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
	return &t.items[idx].item
}

func (t *webTranscript) lookupToolIndex(key string) int {
	if key != "" && t.toolIndexByKey != nil {
		if idx, ok := t.toolIndexByKey[key]; ok && idx >= 0 && idx < len(t.items) {
			return idx
		}
	}
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].item.Kind == "tool" && t.items[i].item.ToolKey == key {
			return i
		}
	}
	return -1
}

func (t *webTranscript) removePendingTool(idx int) {
	for i, p := range t.pendingToolIndices {
		if p == idx {
			t.pendingToolIndices = append(t.pendingToolIndices[:i], t.pendingToolIndices[i+1:]...)
			return
		}
	}
}

func (t *webTranscript) updateTool(key, output string) (string, bool) {
	idx := t.lookupToolIndex(key)
	if idx < 0 {
		return "", false
	}
	t.items[idx].item.ToolOutput = output
	return t.items[idx].item.ID, true
}

func (t *webTranscript) finishToolByIndex(idx int, output, diff, meta string, isErr bool) *ViewItem {
	if idx < 0 || idx >= len(t.items) {
		return nil
	}
	it := &t.items[idx].item
	it.ToolDone = true
	if output != "" {
		it.ToolOutput = output
	}
	if diff != "" {
		it.ToolDiff = diff
	}
	if meta != "" {
		it.ToolMeta = meta
	}
	if isErr {
		it.IsError = true
	}
	t.removePendingTool(idx)
	return it
}

func (t *webTranscript) finishTool(key, output, diff string, meta map[string]any, err error) *ViewItem {
	idx := t.lookupToolIndex(key)
	if idx < 0 {
		return nil
	}
	isErr := err != nil
	if isErr && output == "" && t.items[idx].item.ToolOutput == "" {
		output = err.Error()
	}
	return t.finishToolByIndex(idx, output, diff, formatToolMeta(meta), isErr)
}

func formatToolMeta(meta map[string]any) string {
	return tool.FormatMeta(meta)
}

func lookupCallMap(m map[string]string, callID string, respIdx int) string {
	if len(m) == 0 {
		return ""
	}
	if callID != "" {
		if v, ok := m[callID]; ok {
			return v
		}
	}
	return m[fmt.Sprintf("#%d", respIdx)]
}

func (t *webTranscript) applyToolResponses(respEntryID string, responses []*genai.FunctionResponse, diffs, metas map[string]string, spans []session.Span) {
	for respIdx, fr := range responses {
		idx := -1
		if fr.ID != "" && t.toolIndexByKey != nil {
			if found, ok := t.toolIndexByKey[fr.ID]; ok {
				idx = found
			}
		}
		if idx == -1 {
			for _, itemIdx := range t.pendingToolIndices {
				if itemIdx < len(t.items) && t.items[itemIdx].item.ToolName == fr.Name {
					idx = itemIdx
					break
				}
			}
		}
		if idx < 0 {
			continue
		}
		if respEntryID != "" {
			t.items[idx].item.ResponseEntryID = respEntryID
		}
		if respIdx < len(spans) && spans[respIdx].ID != "" {
			t.items[idx].item.Span = &spans[respIdx]
		}
		text, isErr := llm.FunctionResponseText(fr)
		diff := lookupCallMap(diffs, fr.ID, respIdx)
		meta := lookupCallMap(metas, fr.ID, respIdx)
		t.finishToolByIndex(idx, text, diff, meta, isErr)
	}
}

func (t *webTranscript) startBash(cmd string, excluded bool) *ViewItem {
	item := ViewItem{
		ID:           t.nextID(),
		Kind:         "bash",
		BashCmd:      cmd,
		BashExcluded: excluded,
	}
	t.items = append(t.items, liveItem{item: item})
	return &t.items[len(t.items)-1].item
}

func (t *webTranscript) updateBash(output string) (string, bool) {
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].item.Kind == "bash" && !t.items[i].item.BashDone {
			t.items[i].item.BashOutput = output
			return t.items[i].item.ID, true
		}
	}
	return "", false
}

func (t *webTranscript) finishBash(entryID string, rec *session.BashRecord, err error) *ViewItem {
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].item.Kind == "bash" && !t.items[i].item.BashDone {
			it := &t.items[i].item
			if entryID != "" {
				it.EntryID = entryID
			}
			it.BashDone = true
			if rec != nil {
				it.BashOutput = rec.Output
				it.BashExitCode = rec.ExitCode
				it.BashCancelled = rec.Cancelled
				it.BashTruncated = rec.Truncated
				it.BashSpill = rec.FullOutputPath
			}
			if err != nil {
				it.IsError = true
				it.BashOutput = err.Error()
			}
			return it
		}
	}
	return nil
}

func (t *webTranscript) appendCompaction(entryID, reason string, rec *session.CompactionRecord) *ViewItem {
	if rec == nil {
		return nil
	}
	if reason == "" {
		reason = rec.Reason
	}
	item := ViewItem{
		ID:                 t.nextID(),
		EntryID:            entryID,
		Kind:               "compaction",
		CompactSummary:     rec.Summary,
		CompactBefore:      rec.TokensBefore,
		CompactFirstKeptID: rec.FirstKeptID,
		CompactReason:      reason,
		CompactRead:        append([]string(nil), rec.ReadFiles...),
		CompactMod:         append([]string(nil), rec.ModifiedFiles...),
	}
	t.items = append(t.items, liveItem{item: item})
	return &t.items[len(t.items)-1].item
}

func (t *webTranscript) loadFromStore(rt *agent.Runtime, store *session.Store) {
	t.reset()
	if store == nil {
		return
	}
	store.ForEachEntry(func(e session.Entry) bool {
		t.applyStoredEntry(rt, e)
		return true
	})
	// Any tool call left without a matching FunctionResponse (e.g. process crash mid-tool)
	// must be marked as errored/interrupted rather than displaying a misleading ✓ checkmark.
	for _, idx := range t.pendingToolIndices {
		if idx >= 0 && idx < len(t.items) {
			it := &t.items[idx].item
			it.ToolDone = true
			it.IsError = true
			if it.ToolOutput == "" {
				it.ToolOutput = "(interrupted — no tool response recorded)"
			}
		}
	}
	t.pendingToolIndices = nil
}

func (t *webTranscript) applyStoredEntry(rt *agent.Runtime, e session.Entry) {
	var span *session.Span
	if len(e.Spans) > 0 && e.Spans[0].ID != "" {
		span = &e.Spans[0]
	}
	switch e.Type {
	case session.EntryContent:
		if e.Content == nil {
			return
		}
		switch e.Content.Role {
		case genai.RoleUser:
			if responses := llm.ContentFunctionResponses(e.Content); len(responses) > 0 {
				t.applyToolResponses(e.ID, responses, e.ToolDiffs, e.ToolMeta, e.Spans)
			}
			t.appendUser(e.ID, llm.ContentText(e.Content), app.InlineImageRefsFromEntry(e))
		case genai.RoleModel:
			t.appendAssistant(e.ID, llm.ContentThoughts(e.Content), llm.ContentText(e.Content), e.StopReason, span)
			for _, call := range llm.ContentFunctionCalls(e.Content) {
				t.startTool(rt, e.ID, call.ID, call, false)
			}
		}
	case session.EntryBash:
		if e.Bash != nil {
			t.startBash(e.Bash.Command, e.Bash.ExcludeFromContext).Span = span
			t.finishBash(e.ID, e.Bash, nil)
		}
	case session.EntryCompaction:
		t.appendCompaction(e.ID, "", e.Compaction)
	}
}

func (t *webTranscript) activeToolsSummary(latestName string) string {
	active := 0
	lastActiveName := latestName
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].item.Kind == "tool" && !t.items[i].item.ToolDone {
			active++
			if lastActiveName == "" {
				lastActiveName = t.items[i].item.ToolName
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
