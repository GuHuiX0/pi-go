package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"google.golang.org/genai"

	"pi-go/internal/llm"
)

const (
	DefaultReserveTokens    = 16_384
	DefaultKeepRecentTokens = 20_000
	summaryToolMaxChars     = 2_000
)

// FileOpExtractor inspects a model FunctionCall and reports workspace file paths read or modified.
type FileOpExtractor func(call *genai.FunctionCall) (readPaths, modifiedPaths []string)

// CompactionConfig controls automatic and manual context compaction.
type CompactionConfig struct {
	Enabled          bool
	ReserveTokens    int
	KeepRecentTokens int
	FileOps          FileOpExtractor
}

// DefaultCompactionConfig returns standard compaction thresholds.
func DefaultCompactionConfig() CompactionConfig {
	return CompactionConfig{
		Enabled:          true,
		ReserveTokens:    DefaultReserveTokens,
		KeepRecentTokens: DefaultKeepRecentTokens,
	}
}

// FormatCompactionContextMessage wraps a CompactionRecord into the user prompt injected into Gemini context.
func FormatCompactionContextMessage(c CompactionRecord) string {
	var sb strings.Builder
	sb.WriteString("The conversation history before this point was compacted into the following summary:\n\n<summary>\n")
	sb.WriteString(strings.TrimSpace(c.Summary))
	sb.WriteString("\n</summary>")
	if len(c.ReadFiles) > 0 {
		sb.WriteString("\n\n<read-files>\n")
		sb.WriteString(strings.Join(c.ReadFiles, "\n"))
		sb.WriteString("\n</read-files>")
	}
	if len(c.ModifiedFiles) > 0 {
		sb.WriteString("\n\n<modified-files>\n")
		sb.WriteString(strings.Join(c.ModifiedFiles, "\n"))
		sb.WriteString("\n</modified-files>")
	}
	return sb.String()
}

// EstimateContentTokens conservatively estimates tokens for a native *genai.Content (chars / 4)
// without allocating intermediate JSON buffers.
func EstimateContentTokens(c *genai.Content) int {
	if c == nil {
		return 0
	}
	chars := 0
	mediaTokens := 0
	for _, p := range c.Parts {
		if p == nil {
			continue
		}
		if !p.Thought && p.Text != "" {
			chars += len(p.Text)
		}
		if p.InlineData != nil {
			mediaTokens += 258
		}
		if p.FunctionCall != nil {
			chars += len(p.FunctionCall.Name)
			chars += estimateJSONValueChars(p.FunctionCall.Args)
		}
		if p.FunctionResponse != nil {
			chars += len(p.FunctionResponse.Name)
			chars += estimateJSONValueChars(p.FunctionResponse.Response)
		}
	}
	tokens := mediaTokens
	if chars > 0 {
		tokens += (chars + 3) / 4
	}
	return tokens
}

// estimateJSONValueChars estimates the marshaled JSON byte length of a map/slice/primitive value
// with zero heap allocations.
func estimateJSONValueChars(v any) int {
	switch x := v.(type) {
	case nil:
		return 4 // null
	case string:
		return len(x) + 2
	case bool:
		if x {
			return 4
		}
		return 5
	case int, int64, int32, uint, uint64, uint32, float64, float32, json.Number:
		return 8
	case map[string]any:
		n := 2 // {}
		for k, val := range x {
			n += len(k) + 4 + estimateJSONValueChars(val) // "k":v,
		}
		return n
	case []any:
		n := 2 // []
		for _, elem := range x {
			n += estimateJSONValueChars(elem) + 1
		}
		return n
	case []string:
		n := 2
		for _, s := range x {
			n += len(s) + 3
		}
		return n
	default:
		return 16
	}
}

// entryModelContextTokens returns the reported context token count for a completed model turn,
// or 0 if the entry has no usable usage metadata.
func entryModelContextTokens(e Entry) int {
	if e.Type != EntryContent || e.Content == nil || e.Content.Role != genai.RoleModel ||
		e.Usage == nil || e.StopReason == "aborted" || e.StopReason == "error" {
		return 0
	}
	return e.Usage.ContextTokens()
}

// EstimateContextTokens estimates the current prompt size using the latest valid model usage
// (recorded after any compaction) plus estimated tokens of any subsequent entries.
func EstimateContextTokens(entries []Entry) int {
	view := buildContextFromEntries(entries, false)
	if len(view.Contents) == 0 {
		return 0
	}

	// Look for the latest valid model usage recorded after the most recent compaction.
	startIdx := 0
	if view.LastCompactionIndex >= 0 {
		startIdx = view.LastCompactionIndex + 1
	}

	lastUsageEntry := -1
	var usageTokens int
	for i := len(entries) - 1; i >= startIdx; i-- {
		if ct := entryModelContextTokens(entries[i]); ct > 0 {
			lastUsageEntry = i
			usageTokens = ct
			break
		}
	}

	if lastUsageEntry == -1 {
		total := 0
		if view.LastCompactionIndex >= 0 {
			comp := entries[view.LastCompactionIndex].Compaction
			total += EstimateContentTokens(llm.UserContent(FormatCompactionContextMessage(*comp)))
			if comp.FirstKeptID != "" {
				found := false
				for i := 0; i < view.LastCompactionIndex; i++ {
					if entries[i].ID == comp.FirstKeptID {
						found = true
					}
					if found {
						total += estimateEntryTokens(entries[i])
					}
				}
			}
			for i := view.LastCompactionIndex + 1; i < len(entries); i++ {
				total += estimateEntryTokens(entries[i])
			}
			return total
		}
		for _, e := range entries {
			total += estimateEntryTokens(e)
		}
		return total
	}

	trailing := 0
	for i := lastUsageEntry + 1; i < len(entries); i++ {
		trailing += estimateEntryTokens(entries[i])
	}
	return usageTokens + trailing
}

// ShouldCompact checks whether the current context size crossed the compaction threshold.
func ShouldCompact(contextTokens, contextWindow int, cfg CompactionConfig) bool {
	if !cfg.Enabled || contextWindow <= 0 {
		return false
	}
	reserve := cfg.ReserveTokens
	if reserve <= 0 {
		reserve = DefaultReserveTokens
	}
	return contextTokens > contextWindow-reserve
}

// CompactionPlan holds the split selected before calling Gemini to summarize.
type CompactionPlan struct {
	ToSummarize    []Entry
	FirstKeptID    string
	Previous       *CompactionRecord
	TokensBefore   int
	ReadFiles      []string
	ModifiedFiles  []string
	NothingCompact bool
}

// PrepareCompaction chooses a clean turn-aligned cut point keeping recent tokens verbatim.
func PrepareCompaction(entries []Entry, cfg CompactionConfig) CompactionPlan {
	keepTokens := cfg.KeepRecentTokens
	if keepTokens <= 0 {
		keepTokens = DefaultKeepRecentTokens
	}

	tokensBefore := EstimateContextTokens(entries)

	lastCompIdx := -1
	var prevComp *CompactionRecord
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == EntryCompaction && entries[i].Compaction != nil {
			lastCompIdx = i
			cp := *entries[i].Compaction
			prevComp = &cp
			break
		}
	}

	var active []Entry
	if lastCompIdx >= 0 && prevComp.FirstKeptID != "" {
		found := false
		for i := 0; i < lastCompIdx; i++ {
			if entries[i].ID == prevComp.FirstKeptID {
				found = true
			}
			if found && isConversationEntry(entries[i]) {
				active = append(active, entries[i])
			}
		}
	}
	for i := lastCompIdx + 1; i < len(entries); i++ {
		if isConversationEntry(entries[i]) {
			active = append(active, entries[i])
		}
	}

	if len(active) < 2 {
		return CompactionPlan{TokensBefore: tokensBefore, NothingCompact: true}
	}

	cutIdx := len(active)
	accum := 0
	for i := len(active) - 1; i >= 0; i-- {
		accum += estimateEntryTokens(active[i])
		if accum >= keepTokens && isValidCutBoundary(active[i]) {
			cutIdx = i
			break
		}
	}

	// For manual /compact on shorter sessions, summarize up to the latest valid user turn.
	if cutIdx == len(active) {
		for i := len(active) - 1; i >= 1; i-- {
			if isValidCutBoundary(active[i]) {
				cutIdx = i
				break
			}
		}
	}

	if cutIdx <= 0 || cutIdx >= len(active) {
		if len(active) >= 2 && isValidCutBoundary(active[len(active)-1]) {
			cutIdx = len(active) - 1
		} else {
			return CompactionPlan{TokensBefore: tokensBefore, NothingCompact: true}
		}
	}

	toSummarize := active[:cutIdx]
	firstKeptID := active[cutIdx].ID
	readFiles, modifiedFiles := collectFileOps(toSummarize, prevComp, cfg.FileOps)

	return CompactionPlan{
		ToSummarize:   toSummarize,
		FirstKeptID:   firstKeptID,
		Previous:      prevComp,
		TokensBefore:  tokensBefore,
		ReadFiles:     readFiles,
		ModifiedFiles: modifiedFiles,
	}
}

func isConversationEntry(e Entry) bool {
	if e.Type == EntryContent && e.Content != nil {
		return true
	}
	if e.Type == EntryBash && e.Bash != nil && !e.Bash.ExcludeFromContext {
		return true
	}
	return false
}

// isValidCutBoundary ensures we never start kept history on a FunctionResponse turn
// (which would orphan it from its preceding model FunctionCall).
func isValidCutBoundary(e Entry) bool {
	if e.Type == EntryBash {
		return true
	}
	if e.Type == EntryContent && e.Content != nil {
		return e.Content.Role == genai.RoleUser && !llm.IsFunctionResponseContent(e.Content)
	}
	return false
}

func estimateEntryTokens(e Entry) int {
	switch e.Type {
	case EntryContent:
		tokens := EstimateContentTokens(e.Content)
		if len(e.BlobRefs) > 0 {
			// Unhydrated side-file blobs still contribute media tokens even before disk hydration.
			tokens += len(e.BlobRefs) * 258
		}
		return tokens
	case EntryBash:
		if e.Bash != nil && !e.Bash.ExcludeFromContext {
			return EstimateContentTokens(llm.UserContent(e.Bash.ToLLMText()))
		}
	}
	return 0
}

func collectFileOps(entries []Entry, prev *CompactionRecord, extract FileOpExtractor) (readFiles []string, modifiedFiles []string) {
	readSet := make(map[string]struct{})
	modSet := make(map[string]struct{})

	if prev != nil {
		for _, f := range prev.ReadFiles {
			readSet[f] = struct{}{}
		}
		for _, f := range prev.ModifiedFiles {
			modSet[f] = struct{}{}
		}
	}

	if extract != nil {
		for _, e := range entries {
			if e.Type != EntryContent || e.Content == nil || e.Content.Role != genai.RoleModel {
				continue
			}
			for _, call := range llm.ContentFunctionCalls(e.Content) {
				rPaths, mPaths := extract(call)
				for _, p := range rPaths {
					if p != "" {
						readSet[p] = struct{}{}
					}
				}
				for _, p := range mPaths {
					if p != "" {
						modSet[p] = struct{}{}
					}
				}
			}
		}
	}

	for f := range modSet {
		modifiedFiles = append(modifiedFiles, f)
	}
	for f := range readSet {
		if _, modified := modSet[f]; !modified {
			readFiles = append(readFiles, f)
		}
	}
	sort.Strings(readFiles)
	sort.Strings(modifiedFiles)
	return readFiles, modifiedFiles
}

// Compact summarizes older entries via Gemini and returns a CompactionRecord ready to persist.
func Compact(
	ctx context.Context,
	stream llm.StreamFunc,
	model string,
	entries []Entry,
	cfg CompactionConfig,
	customInstructions string,
) (CompactionRecord, error) {
	plan := PrepareCompaction(entries, cfg)
	if plan.NothingCompact {
		return CompactionRecord{}, errors.New("nothing to compact yet (conversation is too short)")
	}

	transcript := serializeEntriesForSummary(plan.ToSummarize)
	prompt := buildSummarizationPrompt(transcript, plan.Previous, customInstructions)

	genCfg := &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(summarizationSystemPrompt, genai.RoleUser),
		ThinkingConfig:    llm.BuildThinkingConfig(model, llm.ThinkingLow),
	}

	res, err := llm.Collect(ctx, stream, model, []*genai.Content{llm.UserContent(prompt)}, genCfg, llm.StreamCallbacks{})
	if err != nil {
		return CompactionRecord{}, fmt.Errorf("compaction summarization failed: %w", err)
	}
	if res.StopReason == "length" {
		return CompactionRecord{}, errors.New("compaction summary hit token limit and was incomplete")
	}
	summary := strings.TrimSpace(llm.ContentText(res.Content))
	if summary == "" {
		return CompactionRecord{}, errors.New("compaction returned an empty summary")
	}

	return CompactionRecord{
		Summary:       summary,
		FirstKeptID:   plan.FirstKeptID,
		TokensBefore:  plan.TokensBefore,
		ReadFiles:     plan.ReadFiles,
		ModifiedFiles: plan.ModifiedFiles,
	}, nil
}

func serializeEntriesForSummary(entries []Entry) string {
	var parts []string
	for _, e := range entries {
		switch e.Type {
		case EntryBash:
			if e.Bash != nil && !e.Bash.ExcludeFromContext {
				parts = append(parts, "[User shell]: "+truncateSummaryText(e.Bash.ToLLMText(), summaryToolMaxChars))
			}
		case EntryContent:
			if e.Content == nil {
				continue
			}
			switch e.Content.Role {
			case genai.RoleUser:
				if responses := llm.ContentFunctionResponses(e.Content); len(responses) > 0 {
					for _, fr := range responses {
						val, isErr := llm.FunctionResponseText(fr)
						if isErr {
							val = "ERROR: " + val
						}
						parts = append(parts, fmt.Sprintf("[Tool result %s]: %s", fr.Name, truncateSummaryText(val, summaryToolMaxChars)))
					}
				}
				if txt := strings.TrimSpace(llm.ContentText(e.Content)); txt != "" {
					parts = append(parts, "[User]: "+txt)
				}
				for i, p := range e.Content.Parts {
					if p != nil && p.InlineData != nil {
						parts = append(parts, fmt.Sprintf("[User attached %s]", p.InlineData.MIMEType))
					} else if ref, ok := e.BlobRefs[i]; ok {
						parts = append(parts, fmt.Sprintf("[User attached %s]", ref.MIMEType))
					}
				}
			case genai.RoleModel:
				if txt := strings.TrimSpace(llm.ContentText(e.Content)); txt != "" {
					parts = append(parts, "[Assistant]: "+txt)
				}
				if calls := llm.ContentFunctionCalls(e.Content); len(calls) > 0 {
					var desc []string
					for _, c := range calls {
						b, _ := json.Marshal(c.Args)
						desc = append(desc, fmt.Sprintf("%s(%s)", c.Name, truncateSummaryText(string(b), 300)))
					}
					parts = append(parts, "[Assistant tool calls]: "+strings.Join(desc, "; "))
				}
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

func truncateSummaryText(s string, maxChars int) string {
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	return fmt.Sprintf("%s\n[... %d more chars truncated]", string(runes[:maxChars]), len(runes)-maxChars)
}

func buildSummarizationPrompt(transcript string, prev *CompactionRecord, custom string) string {
	var sb strings.Builder
	sb.WriteString("<conversation>\n")
	sb.WriteString(transcript)
	sb.WriteString("\n</conversation>\n\n")

	if prev != nil && strings.TrimSpace(prev.Summary) != "" {
		sb.WriteString("<previous-summary>\n")
		sb.WriteString(strings.TrimSpace(prev.Summary))
		sb.WriteString("\n</previous-summary>\n\n")
		sb.WriteString(updateSummarizationPrompt)
	} else {
		sb.WriteString(initialSummarizationPrompt)
	}

	if strings.TrimSpace(custom) != "" {
		sb.WriteString("\n\nAdditional focus instructions from the user:\n")
		sb.WriteString(strings.TrimSpace(custom))
	}
	return sb.String()
}

const summarizationSystemPrompt = `You are a context summarization assistant. Your task is to read a conversation between a user and a coding assistant and produce a concise, structured checkpoint summary so the assistant can seamlessly continue work.

Do NOT continue the conversation. Do NOT answer pending questions. ONLY output the structured summary.`

const initialSummarizationPrompt = `Summarize the conversation above into a structured context checkpoint using this exact format:

## Goal
[What the user is trying to accomplish.]

## Constraints & Preferences
- [Constraints, preferences, or requirements mentioned by the user, or "(none)"]

## Progress
### Done
- [x] [Completed tasks/changes]

### In Progress
- [ ] [Current work]

### Blocked
- [Issues preventing progress, or "(none)"]

## Key Decisions
- **[Decision]**: [Brief rationale]

## Next Steps
1. [Ordered list of what should happen next]

## Critical Context
- [Exact file paths, symbols, commands, or error messages needed to continue]

Keep each section concise while preserving exact file paths, symbol names, and error messages.`

const updateSummarizationPrompt = `Update <previous-summary> with the new conversation messages above.
Rules:
- Preserve still-relevant details from the previous summary.
- Add new progress, decisions, and context from the new messages.
- Move completed items from "In Progress" to "Done" and update "Next Steps".
- Preserve exact file paths, symbol names, and error messages.

Use the exact same structured sections (## Goal, ## Constraints & Preferences, ## Progress [Done/In Progress/Blocked], ## Key Decisions, ## Next Steps, ## Critical Context).`
