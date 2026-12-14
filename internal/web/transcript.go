package web

import (
	"fmt"
	"strings"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/app"
	"pi-go/internal/fsutil"
	"pi-go/internal/llm"
	"pi-go/internal/session"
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
	ID              string `json:"id"`
	EntryID         string `json:"entryId,omitempty"`
	ResponseEntryID string `json:"responseEntryId,omitempty"`
	Kind            string `json:"kind"` // user, assistant, tool, bash, compaction, notice

	// user / assistant / notice
	Text       string               `json:"text,omitempty"`
	Images     []string             `json:"images,omitempty"`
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
	if len(li.item.Images) > 0 {
		out.Images = append([]string(nil), li.item.Images...)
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

func (t *webTranscript) snapshot() []ViewItem {
	out := make([]ViewItem, len(t.items))
	for i := range t.items {
		out[i] = t.items[i].materialize()
	}
	return out
}

func toImageDTOs(refs []app.ImageAttachmentRef) ([]string, []ImageAttachmentDTO) {
	if len(refs) == 0 {
		return nil, nil
	}
	labels := make([]string, len(refs))
	dtos := make([]ImageAttachmentDTO, len(refs))
	for i, r := range refs {
		labels[i] = r.Label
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
	return labels, dtos
}

func (t *webTranscript) appendUser(entryID, text string, refs []app.ImageAttachmentRef) *ViewItem {
	if text == "" && len(refs) == 0 {
		return nil
	}
	labels, dtos := toImageDTOs(refs)
	item := ViewItem{
		ID:        t.nextID(),
		EntryID:   entryID,
		Kind:      "user",
		Text:      text,
		Images:    labels,
		ImageRefs: dtos,
	}
	t.items = append(t.items, liveItem{item: item})
	return &t.items[len(t.items)-1].item
}

func (t *webTranscript) setLastUserEntryID(entryID string) (string, bool) {
	if entryID == "" {
		return "", false
	}
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].item.Kind == "user" && t.items[i].item.EntryID == "" {
			t.items[i].item.EntryID = entryID
			return t.items[i].item.ID, true
		}
	}
	return "", false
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

func (t *webTranscript) appendAssistant(entryID, thought, text, stopReason string) {
	if thought == "" && text == "" {
		return
	}
	t.items = append(t.items, liveItem{
		item: ViewItem{
			ID:         t.nextID(),
			EntryID:    entryID,
			Kind:       "assistant",
			Thought:    thought,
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

func (t *webTranscript) finishStreamingAssistant(entryID, stopReason string) string {
	for i := len(t.items) - 1; i >= 0; i-- {
		if t.items[i].item.Kind == "assistant" && t.items[i].item.Streaming {
			if entryID != "" {
				t.items[i].item.EntryID = entryID
			}
			if stopReason != "" {
				t.items[i].item.StopReason = stopReason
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
	if len(meta) == 0 {
		return ""
	}
	var parts []string
	if code, ok := metaInt(meta["exit_code"]); ok && code != 0 {
		parts = append(parts, fmt.Sprintf("exit %d", code))
	}
	if dur, ok := meta["duration"].(string); ok && strings.TrimSpace(dur) != "" {
		parts = append(parts, strings.TrimSpace(dur))
	}
	if edits, ok := metaInt(meta["edits"]); ok && edits > 0 {
		if edits == 1 {
			parts = append(parts, "1 edit")
		} else {
			parts = append(parts, fmt.Sprintf("%d edits", edits))
		}
	}
	if lines, ok := metaInt(meta["lines"]); ok && lines > 0 {
		parts = append(parts, fmt.Sprintf("%d lines", lines))
	} else if totalLines, ok := metaInt(meta["total_lines"]); ok && totalLines > 0 {
		parts = append(parts, fmt.Sprintf("%d lines", totalLines))
	}
	if nBytes, ok := metaInt(meta["bytes"]); ok && nBytes > 0 {
		parts = append(parts, fsutil.FormatSize(nBytes))
	} else if sz, ok := metaInt(meta["file_size"]); ok && sz > 0 && len(parts) == 0 {
		parts = append(parts, fsutil.FormatSize(sz))
	}
	if trunc, ok := meta["truncated"].(bool); ok && trunc {
		parts = append(parts, "truncated")
	}
	return strings.Join(parts, " · ")
}

func metaInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	default:
		return 0, false
	}
}

func (t *webTranscript) applyToolResponses(respEntryID string, responses []*genai.FunctionResponse, diffs map[string]string) {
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
		text, isErr := llm.FunctionResponseText(fr)
		diff := ""
		if len(diffs) > 0 {
			if d, ok := diffs[fr.ID]; ok && fr.ID != "" {
				diff = d
			} else if d, ok := diffs[fmt.Sprintf("#%d", respIdx)]; ok {
				diff = d
			}
		}
		t.finishToolByIndex(idx, text, diff, "", isErr)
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
	switch e.Type {
	case session.EntryContent:
		if e.Content == nil {
			return
		}
		switch e.Content.Role {
		case genai.RoleUser:
			if responses := llm.ContentFunctionResponses(e.Content); len(responses) > 0 {
				t.applyToolResponses(e.ID, responses, e.ToolDiffs)
			}
			t.appendUser(e.ID, llm.ContentText(e.Content), app.InlineImageRefsFromEntry(e))
		case genai.RoleModel:
			t.appendAssistant(e.ID, llm.ContentThoughts(e.Content), llm.ContentText(e.Content), e.StopReason)
			for _, call := range llm.ContentFunctionCalls(e.Content) {
				t.startTool(rt, e.ID, call.ID, call, false)
			}
		}
	case session.EntryBash:
		if e.Bash != nil {
			t.startBash(e.Bash.Command, e.Bash.ExcludeFromContext)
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
