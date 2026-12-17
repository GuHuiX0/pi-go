package session

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/genai"

	"pi-go/internal/fsutil"
	"pi-go/internal/llm"
)

const (
	SessionVersion    = 2
	maxJSONLLineBytes = 32 * 1024 * 1024 // 32MB max per session line
)

// EntryType distinguishes records stored in a session JSONL file.
type EntryType string

const (
	EntryHeader     EntryType = "session"
	EntryContent    EntryType = "content"
	EntryBash       EntryType = "bash"
	EntryCompaction EntryType = "compaction"
	EntryConfig     EntryType = "config"
)

// BashRecord captures an interactive !cmd or !!cmd shell execution.
type BashRecord struct {
	Command            string `json:"command"`
	Output             string `json:"output"`
	ExitCode           int    `json:"exit_code"`
	Cancelled          bool   `json:"cancelled,omitempty"`
	Truncated          bool   `json:"truncated,omitempty"`
	FullOutputPath     string `json:"full_output_path,omitempty"`
	ExcludeFromContext bool   `json:"exclude_from_context,omitempty"`
}

// ToLLMText formats a BashRecord as a user turn for Gemini context.
func (b BashRecord) ToLLMText() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Ran `%s`\n", b.Command)
	if b.Output != "" {
		fmt.Fprintf(&sb, "```\n%s\n```", b.Output)
	} else {
		sb.WriteString("(no output)")
	}
	if b.Cancelled {
		sb.WriteString("\n\n(command cancelled)")
	} else if b.ExitCode != 0 {
		fmt.Fprintf(&sb, "\n\nCommand exited with code %d", b.ExitCode)
	}
	if b.Truncated {
		if b.FullOutputPath != "" {
			fmt.Fprintf(&sb, "\n\n[Output truncated. Full output: %s]", b.FullOutputPath)
		} else {
			sb.WriteString("\n\n[Output truncated]")
		}
	}
	return sb.String()
}

// CompactionRecord stores a compacted summary checkpoint and the boundary entry kept verbatim.
type CompactionRecord struct {
	Summary       string   `json:"summary"`
	FirstKeptID   string   `json:"first_kept_id,omitempty"`
	TokensBefore  int      `json:"tokens_before"`
	Reason        string   `json:"reason,omitempty"`
	ReadFiles     []string `json:"read_files,omitempty"`
	ModifiedFiles []string `json:"modified_files,omitempty"`
}

// ConfigRecord records a model or thinking-level change within a session.
type ConfigRecord struct {
	Model         string            `json:"model,omitempty"`
	ThinkingLevel llm.ThinkingLevel `json:"thinking_level,omitempty"`
}

// Span describes execution only. The model never receives this metadata.
// Offsets are fractional milliseconds from Epoch, measured on a monotonic clock.
type Span struct {
	RunID     string   `json:"runId"`
	ID        string   `json:"spanId"`
	ParentID  string   `json:"parentSpanId,omitempty"`
	DependsOn []string `json:"dependsOn,omitempty"`
	Epoch     int64    `json:"epochMs"`
	Queued    float64  `json:"queuedOffsetMs"`
	Start     float64  `json:"startOffsetMs"`
	End       float64  `json:"endOffsetMs,omitempty"`
	Status    string   `json:"status"`
}

// Entry is one line in a session JSONL file, storing native *genai.Content directly.
type Entry struct {
	Spans        []Span            `json:"spans,omitempty"`
	Type         EntryType         `json:"type"`
	Version      int               `json:"version,omitempty"`
	ID           string            `json:"id"`
	CWD          string            `json:"cwd,omitempty"`
	ParentID     string            `json:"parent_id,omitempty"`
	BranchFromID string            `json:"branch_from_id,omitempty"`
	Timestamp    time.Time         `json:"timestamp"`
	Content      *genai.Content    `json:"content,omitempty"`
	Model        string            `json:"model,omitempty"`
	StopReason   string            `json:"stop_reason,omitempty"`
	Usage        *llm.Usage        `json:"usage,omitempty"`
	ToolDiffs    map[string]string `json:"tool_diffs,omitempty"`
	ToolMeta     map[string]string `json:"tool_meta,omitempty"`
	BlobRefs     map[int]BlobRef   `json:"blob_refs,omitempty"`
	Bash         *BashRecord       `json:"bash,omitempty"`
	Compaction   *CompactionRecord `json:"compaction,omitempty"`
	Config       *ConfigRecord     `json:"config,omitempty"`
}

// SessionSummary provides metadata for listing, searching, and managing saved sessions.
type SessionSummary struct {
	Empty        bool // confirmed header/config-only file, never inferred from a sampled count
	ID           string
	Path         string
	CWD          string
	Title        string
	Pinned       bool
	ParentID     string
	BranchFromID string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Model        string
	MessageCount int // exact for normal files; 0 when sampled on large (>128KB) files
	FileSize     int64
	Preview      string
}

// StoreStats is an O(1) snapshot of running session counters.
type StoreStats struct {
	SessionID     string
	SessionPath   string
	ParentID      string
	BranchFromID  string
	ContextTokens int
	TotalUsage    llm.Usage
	EntryCount    int
}

// CutMode specifies whether a rewind or branch cuts before or after the target entry.
type CutMode string

const (
	CutBefore CutMode = "before"
	CutAfter  CutMode = "after"
)

// RewindResult reports the outcome of rewinding a session to an earlier entry.
type RewindResult struct {
	RemovedEntries int
	RestoredText   string
	HadSideEffects bool
}

// ContextView is the reconstructed native Gemini conversation state built from session entries.
type ContextView struct {
	Contents            []*genai.Content
	Model               string
	ThinkingLevel       llm.ThinkingLevel
	TotalUsage          llm.Usage
	HasCompaction       bool
	LastCompactionIndex int // -1 if none
}

// Store manages one append-only JSONL session (or an in-memory ephemeral session).
type Store struct {
	mu                sync.RWMutex
	id                string
	cwd               string
	parentID          string
	branchFromID      string
	filePath          string // empty when in-memory (--no-session)
	headerSaved       bool
	leased            bool
	disk              os.FileInfo
	recovery          string
	createdAt         time.Time
	entries           []Entry
	lastCompactionIdx int
	totalUsage        llm.Usage
	contextTokens     int
}

// New creates a fresh persistent session store (file is created lazily on first entry).
func New(cwd, sessionDir string) (*Store, error) {
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return nil, err
	}
	id := NewID()
	now := time.Now().UTC()
	filename := fmt.Sprintf("%s_%s.jsonl", now.Format("20060102T150405Z"), id)
	return &Store{
		id:                id,
		cwd:               cwd,
		filePath:          filepath.Join(dir, filename),
		createdAt:         now,
		lastCompactionIdx: -1,
	}, nil
}

// NewMemory creates an ephemeral session store that never writes to disk.
func NewMemory(cwd string) *Store {
	return &Store{
		id:                NewID(),
		cwd:               cwd,
		createdAt:         time.Now().UTC(),
		lastCompactionIdx: -1,
	}
}

func (s *Store) ID() string           { s.mu.RLock(); defer s.mu.RUnlock(); return s.id }
func (s *Store) CWD() string          { s.mu.RLock(); defer s.mu.RUnlock(); return s.cwd }
func (s *Store) FilePath() string     { s.mu.RLock(); defer s.mu.RUnlock(); return s.filePath }
func (s *Store) ParentID() string     { s.mu.RLock(); defer s.mu.RUnlock(); return s.parentID }
func (s *Store) BranchFromID() string { s.mu.RLock(); defer s.mu.RUnlock(); return s.branchFromID }

func (s *Store) headerEntryLocked() Entry {
	return Entry{
		Type:         EntryHeader,
		Version:      SessionVersion,
		ID:           s.id,
		CWD:          s.cwd,
		ParentID:     s.parentID,
		BranchFromID: s.branchFromID,
		Timestamp:    s.createdAt,
	}
}

// Stats returns an O(1) snapshot of running token and entry counters.
func (s *Store) Stats() StoreStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return StoreStats{
		SessionID:     s.id,
		SessionPath:   s.filePath,
		ParentID:      s.parentID,
		BranchFromID:  s.branchFromID,
		ContextTokens: s.contextTokens,
		TotalUsage:    s.totalUsage,
		EntryCount:    len(s.entries),
	}
}

func (s *Store) Entries() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]Entry, len(s.entries))
	for i, e := range s.entries {
		cp[i] = cloneEntry(e)
	}
	return cp
}

// ForEachEntry visits each stored entry in order under a read lock without deep-cloning.
// Callers must treat the visited Entry and its nested pointers as strictly read-only
// and must not call back into mutating Store methods during iteration.
func (s *Store) ForEachEntry(fn func(Entry) bool) {
	if fn == nil {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if !fn(e) {
			return
		}
	}
}

func cloneSpans(src []Span) []Span {
	dst := append([]Span(nil), src...)
	for i := range dst {
		dst[i].DependsOn = append([]string(nil), src[i].DependsOn...)
	}
	return dst
}

func cloneEntry(e Entry) Entry {
	cp := e
	cp.Spans = cloneSpans(e.Spans)
	if e.Content != nil {
		cp.Content = llm.CloneContent(e.Content)
	}
	if e.Usage != nil {
		u := *e.Usage
		cp.Usage = &u
	}
	if len(e.ToolDiffs) > 0 {
		diffs := make(map[string]string, len(e.ToolDiffs))
		for k, v := range e.ToolDiffs {
			diffs[k] = v
		}
		cp.ToolDiffs = diffs
	}
	if len(e.ToolMeta) > 0 {
		metas := make(map[string]string, len(e.ToolMeta))
		for k, v := range e.ToolMeta {
			metas[k] = v
		}
		cp.ToolMeta = metas
	}
	if len(e.BlobRefs) > 0 {
		refs := make(map[int]BlobRef, len(e.BlobRefs))
		for k, v := range e.BlobRefs {
			refs[k] = v
		}
		cp.BlobRefs = refs
	}
	if e.Bash != nil {
		b := *e.Bash
		cp.Bash = &b
	}
	if e.Compaction != nil {
		c := *e.Compaction
		if len(c.ReadFiles) > 0 {
			c.ReadFiles = append([]string(nil), c.ReadFiles...)
		}
		if len(c.ModifiedFiles) > 0 {
			c.ModifiedFiles = append([]string(nil), c.ModifiedFiles...)
		}
		cp.Compaction = &c
	}
	if e.Config != nil {
		cfg := *e.Config
		cp.Config = &cfg
	}
	return cp
}

// AppendContent persists a native Gemini *genai.Content turn with optional model/usage metadata
// and returns the assigned entry ID.
func (s *Store) AppendContent(content *genai.Content, model, stopReason string, usage *llm.Usage) (string, error) {
	return s.AppendContentWithDiffs(content, model, stopReason, usage, nil)
}

// AppendContentWithDiffs persists a native Gemini *genai.Content turn plus optional UI tool diffs
// (kept out of FunctionResponse payloads so diffs never inflate Gemini prompt tokens)
// and returns the assigned entry ID.
func (s *Store) AppendContentWithDiffs(content *genai.Content, model, stopReason string, usage *llm.Usage, toolDiffs map[string]string) (string, error) {
	return s.AppendContentWithToolData(content, model, stopReason, usage, toolDiffs, nil)
}

// AppendContentWithToolData persists a native Gemini *genai.Content turn plus optional UI tool
// diffs and formatted metadata summaries (kept out of FunctionResponse payloads) and returns the
// assigned entry ID.
func (s *Store) AppendContentWithToolData(content *genai.Content, model, stopReason string, usage *llm.Usage, toolDiffs, toolMeta map[string]string) (string, error) {
	return s.AppendTracedContent(content, model, stopReason, usage, toolDiffs, toolMeta, nil)
}

// AppendTracedContent records one model span or one span per tool response in request order.
func (s *Store) AppendTracedContent(content *genai.Content, model, stopReason string, usage *llm.Usage, toolDiffs, toolMeta map[string]string, spans []Span) (string, error) {
	var uCopy *llm.Usage
	if usage != nil {
		u := *usage
		uCopy = &u
	}
	diffsCopy := cloneNonEmptyStringMap(toolDiffs)
	metaCopy := cloneNonEmptyStringMap(toolMeta)
	return s.appendEntry(Entry{
		Type:       EntryContent,
		ID:         NewID(),
		Timestamp:  time.Now().UTC(),
		Content:    llm.CloneContentSharedMedia(content),
		Model:      model,
		StopReason: stopReason,
		Usage:      uCopy,
		ToolDiffs:  diffsCopy,
		ToolMeta:   metaCopy,
		Spans:      cloneSpans(spans),
	})
}

func cloneNonEmptyStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	var out map[string]string
	for k, v := range src {
		if v == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(src))
		}
		out[k] = v
	}
	return out
}

// Fork clones the current session's full history into a brand-new independent session (leaving the original untouched).
func (s *Store) Fork(sessionDir string) (*Store, error) {
	forked, _, err := s.ForkAt("", CutAfter, sessionDir)
	return forked, err
}

// ForkAt clones the session up to entryID into a brand-new independent branch session, recording
// ParentID and BranchFromID in the new session header while leaving the original session untouched.
// When entryID is empty, the entire session history is cloned.
func (s *Store) ForkAt(entryID string, mode CutMode, sessionDir string) (*Store, string, error) {
	s.mu.RLock()
	cwd := s.cwd
	parentID := s.id
	srcPath := s.filePath
	persistent := srcPath != ""
	origDir := filepath.Dir(srcPath)

	cutIdx := len(s.entries)
	var restoredText string
	if strings.TrimSpace(entryID) != "" {
		idx, err := findEntryIndex(s.entries, entryID)
		if err != nil {
			s.mu.RUnlock()
			return nil, "", err
		}
		cutIdx, restoredText = computeCutPoint(s.entries, idx, mode)
	}

	cloned := make([]Entry, cutIdx)
	for i := 0; i < cutIdx; i++ {
		cloned[i] = cloneEntry(s.entries[i])
	}
	s.mu.RUnlock()

	id := NewID()
	now := time.Now().UTC()
	forked := &Store{
		id:                id,
		cwd:               cwd,
		parentID:          parentID,
		branchFromID:      strings.TrimSpace(entryID),
		createdAt:         now,
		entries:           cloned,
		lastCompactionIdx: -1,
	}
	forked.recomputeStatsLocked()

	if !persistent {
		return forked, restoredText, nil
	}

	dir := origDir
	if strings.TrimSpace(sessionDir) != "" {
		resolved, err := ResolveSessionDir(cwd, sessionDir)
		if err != nil {
			return nil, "", err
		}
		dir = resolved
	} else if dir == "" || dir == "." {
		resolved, err := ResolveSessionDir(cwd, "")
		if err != nil {
			return nil, "", err
		}
		dir = resolved
	}

	filename := fmt.Sprintf("%s_%s.jsonl", now.Format("20060102T150405Z"), id)
	forked.filePath = filepath.Join(dir, filename)
	if err := writeSessionFile(srcPath, forked.filePath, forked.headerEntryLocked(), forked.entries); err != nil {
		return nil, "", err
	}
	forked.headerSaved = true
	if err := forked.refreshDisk(); err != nil {
		return nil, "", err
	}
	return forked, restoredText, nil
}

// UndoLastTurn removes the most recent user turn (or bash/compaction entry) and all subsequent
// model/tool entries from the session, atomically rewriting the JSONL file if persisted.
func (s *Store) UndoLastTurn() (int, error) {
	s.mu.RLock()
	targetID := ""
	for i := len(s.entries) - 1; i >= 0; i-- {
		e := s.entries[i]
		switch e.Type {
		case EntryCompaction, EntryBash:
			targetID = e.ID
		case EntryContent:
			if e.Content != nil && e.Content.Role == genai.RoleUser && !llm.IsFunctionResponseContent(e.Content) {
				targetID = e.ID
			}
		}
		if targetID != "" {
			break
		}
	}
	s.mu.RUnlock()

	if targetID == "" {
		return 0, errors.New("nothing to undo")
	}
	res, err := s.RewindTo(targetID, CutBefore, nil)
	if err != nil {
		return 0, err
	}
	return res.RemovedEntries, nil
}

// RewindTo truncates the session before or after entryID and atomically rewrites the JSONL file.
// Conversation history is rewound only; disk edits performed by previous tools are never reverted.
func (s *Store) RewindTo(entryID string, mode CutMode, isMutatingCall func(*genai.FunctionCall) bool) (RewindResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx, err := findEntryIndex(s.entries, entryID)
	if err != nil {
		return RewindResult{}, err
	}
	cutIdx, restoredText := computeCutPoint(s.entries, idx, mode)
	if cutIdx >= len(s.entries) {
		return RewindResult{}, nil
	}

	removedSlice := s.entries[cutIdx:]
	hadSideEffects := entriesHaveSideEffects(removedSlice, isMutatingCall)
	remaining := append([]Entry(nil), s.entries[:cutIdx]...)

	if s.filePath != "" && s.headerSaved {
		unlock, err := s.beginWrite()
		if err != nil {
			return RewindResult{}, err
		}
		defer unlock()
		if err := writeSessionFile(s.filePath, s.filePath, s.headerEntryLocked(), remaining); err != nil {
			return RewindResult{}, err
		}
		if err := s.refreshDisk(); err != nil {
			return RewindResult{}, err
		}
	}

	s.entries = remaining
	s.recomputeStatsLocked()
	return RewindResult{
		RemovedEntries: len(removedSlice),
		RestoredText:   restoredText,
		HadSideEffects: hadSideEffects,
	}, nil
}

// InspectRewind previews how many entries would be removed and whether any discarded turns
// executed mutating tools or bash commands, without modifying the session.
func (s *Store) InspectRewind(entryID string, mode CutMode, isMutatingCall func(*genai.FunctionCall) bool) (RewindResult, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	idx, err := findEntryIndex(s.entries, entryID)
	if err != nil {
		return RewindResult{}, err
	}
	cutIdx, restoredText := computeCutPoint(s.entries, idx, mode)
	if cutIdx >= len(s.entries) {
		return RewindResult{}, nil
	}
	removedSlice := s.entries[cutIdx:]
	return RewindResult{
		RemovedEntries: len(removedSlice),
		RestoredText:   restoredText,
		HadSideEffects: entriesHaveSideEffects(removedSlice, isMutatingCall),
	}, nil
}

func findEntryIndex(entries []Entry, entryID string) (int, error) {
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return -1, errors.New("entry ID is required")
	}
	for i, e := range entries {
		if e.ID == entryID {
			return i, nil
		}
	}
	return -1, fmt.Errorf("entry %q not found in session", entryID)
}

func computeCutPoint(entries []Entry, targetIdx int, mode CutMode) (cutIdx int, restoredText string) {
	target := entries[targetIdx]
	if mode == CutBefore {
		if target.Type == EntryContent && target.Content != nil && target.Content.Role == genai.RoleUser && !llm.IsFunctionResponseContent(target.Content) {
			restoredText = llm.ContentText(target.Content)
		}
		return targetIdx, restoredText
	}
	// CutAfter keeps the target entry; if it is a model turn with function calls, keep its
	// immediately following FunctionResponse entry so tool call/response pairs remain valid.
	endIdx := targetIdx + 1
	if target.Type == EntryContent && target.Content != nil && target.Content.Role == genai.RoleModel && len(llm.ContentFunctionCalls(target.Content)) > 0 {
		if endIdx < len(entries) && entries[endIdx].Type == EntryContent && entries[endIdx].Content != nil && llm.IsFunctionResponseContent(entries[endIdx].Content) {
			endIdx++
		}
	}
	return endIdx, ""
}

func entriesHaveSideEffects(entries []Entry, isMutatingCall func(*genai.FunctionCall) bool) bool {
	for _, e := range entries {
		if e.Type == EntryBash {
			return true
		}
		if e.Type == EntryContent && e.Content != nil {
			for _, call := range llm.ContentFunctionCalls(e.Content) {
				if isMutatingCall == nil || isMutatingCall(call) {
					return true
				}
			}
		}
	}
	return false
}

func writeSessionFile(srcPath, dstPath string, hdr Entry, entries []Entry) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return err
	}
	return fsutil.AtomicWrite(dstPath, 0o600, ".pi-session-*", func(w io.Writer) error {
		writeLine := func(e Entry) error {
			b, merr := encodeLine(srcPath, dstPath, e)
			if merr != nil {
				return merr
			}
			_, werr := w.Write(b)
			return werr
		}
		if err := writeLine(hdr); err != nil {
			return err
		}
		for _, e := range entries {
			if err := writeLine(e); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) AppendBash(rec BashRecord) (string, error) {
	return s.AppendTracedBash(rec, nil)
}

func (s *Store) AppendTracedBash(rec BashRecord, spans []Span) (string, error) {
	r := rec
	return s.appendEntry(Entry{
		Type:      EntryBash,
		Spans:     cloneSpans(spans),
		ID:        NewID(),
		Timestamp: time.Now().UTC(),
		Bash:      &r,
	})
}

func (s *Store) AppendCompaction(rec CompactionRecord) (string, error) {
	r := rec
	if len(r.ReadFiles) > 0 {
		r.ReadFiles = append([]string(nil), r.ReadFiles...)
	}
	if len(r.ModifiedFiles) > 0 {
		r.ModifiedFiles = append([]string(nil), r.ModifiedFiles...)
	}
	return s.appendEntry(Entry{
		Type:       EntryCompaction,
		ID:         NewID(),
		Timestamp:  time.Now().UTC(),
		Compaction: &r,
	})
}

func (s *Store) AppendConfig(model string, thinking llm.ThinkingLevel) (string, error) {
	return s.appendEntry(Entry{
		Type:      EntryConfig,
		ID:        NewID(),
		Timestamp: time.Now().UTC(),
		Config:    &ConfigRecord{Model: model, ThinkingLevel: thinking},
	})
}

func (s *Store) appendEntry(e Entry) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.filePath != "" {
		if err := s.persistLocked(e); err != nil {
			return "", err
		}
	}
	s.entries = append(s.entries, e)
	if e.Type == EntryCompaction && e.Compaction != nil {
		s.lastCompactionIdx = len(s.entries) - 1
	}
	s.applyStatsEntryLocked(e)
	return e.ID, nil
}

func (s *Store) applyStatsEntryLocked(e Entry) {
	switch e.Type {
	case EntryCompaction:
		s.recomputeStatsLocked()
	case EntryContent:
		if e.Usage != nil {
			s.totalUsage.Add(*e.Usage)
		}
		if ct := entryModelContextTokens(e); ct > 0 {
			s.contextTokens = ct
			return
		}
		s.contextTokens += estimateEntryTokens(e)
	case EntryBash:
		if e.Bash == nil || e.Bash.ExcludeFromContext {
			return
		}
		s.contextTokens += estimateEntryTokens(e)
	}
}

func (s *Store) recomputeStatsLocked() {
	var total llm.Usage
	lastComp := -1
	for i, e := range s.entries {
		if e.Type == EntryContent && e.Usage != nil {
			total.Add(*e.Usage)
		}
		if e.Type == EntryCompaction && e.Compaction != nil {
			lastComp = i
		}
	}
	s.lastCompactionIdx = lastComp
	s.totalUsage = total
	s.contextTokens = EstimateContextTokens(s.entries)
}

// LastConfig returns the most recently recorded model and thinking level without cloning history.
func (s *Store) LastConfig() (model string, thinking llm.ThinkingLevel) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		switch e.Type {
		case EntryConfig:
			if e.Config != nil {
				if e.Config.Model != "" {
					model = e.Config.Model
				}
				if e.Config.ThinkingLevel != "" {
					thinking = e.Config.ThinkingLevel
				}
			}
		case EntryContent:
			if e.Model != "" {
				model = e.Model
			}
		}
	}
	return model, thinking
}

func findLastCompactionIndex(entries []Entry) int {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == EntryCompaction && entries[i].Compaction != nil {
			return i
		}
	}
	return -1
}

// activeEntryRange returns the kept pre-compaction start index and compaction index for entries.
// When lastCompIdx is -1 (or out of range / not a compaction entry), it returns (0, -1).
func activeEntryRange(entries []Entry, lastCompIdx int) (keptStart int, compIdx int) {
	if lastCompIdx < 0 || lastCompIdx >= len(entries) || entries[lastCompIdx].Compaction == nil {
		return 0, -1
	}
	firstKeptID := entries[lastCompIdx].Compaction.FirstKeptID
	if firstKeptID == "" {
		return lastCompIdx + 1, lastCompIdx
	}
	for i := lastCompIdx - 1; i >= 0; i-- {
		if entries[i].ID == firstKeptID {
			return i, lastCompIdx
		}
	}
	return lastCompIdx + 1, lastCompIdx
}

// activeEntryIndicesLocked returns the indices of entries active in the current context window
// (starting at the last compaction's FirstKeptID if compacted, skipping pre-compaction turns).
func (s *Store) activeEntryIndicesLocked() (keptStart int, compIdx int) {
	return activeEntryRange(s.entries, s.lastCompactionIdx)
}

func (s *Store) needsActiveHydrationLocked() bool {
	if s.filePath == "" {
		return false
	}
	keptStart, compIdx := s.activeEntryIndicesLocked()
	if compIdx < 0 {
		for i := range s.entries {
			if len(s.entries[i].BlobRefs) > 0 {
				return true
			}
		}
		return false
	}
	for i := keptStart; i < len(s.entries); i++ {
		if i != compIdx && len(s.entries[i].BlobRefs) > 0 {
			return true
		}
	}
	return false
}

func (s *Store) ensureActiveBlobsHydrated() {
	s.mu.RLock()
	need := s.needsActiveHydrationLocked()
	s.mu.RUnlock()
	if !need {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.filePath == "" {
		return
	}
	keptStart, compIdx := s.activeEntryIndicesLocked()
	for i := keptStart; i < len(s.entries); i++ {
		if i != compIdx && len(s.entries[i].BlobRefs) > 0 {
			hydrateEntryBlobs(s.filePath, &s.entries[i])
		}
	}
}

// BuildAPIContents constructs API-ready []*genai.Content starting directly from the latest
// compaction boundary, lazily hydrating only active inline media blobs and copying mutable
// fields once (sharing immutable InlineData.Data slices read-only).
func (s *Store) BuildAPIContents() []*genai.Content {
	s.ensureActiveBlobsHydrated()

	s.mu.RLock()
	defer s.mu.RUnlock()

	keptStart, compIdx := s.activeEntryIndicesLocked()
	var active []*genai.Content

	appendActive := func(e Entry) {
		switch e.Type {
		case EntryContent:
			if e.Content != nil {
				active = append(active, e.Content)
			}
		case EntryBash:
			if e.Bash != nil && !e.Bash.ExcludeFromContext {
				active = append(active, llm.UserContent(e.Bash.ToLLMText()))
			}
		}
	}

	if compIdx >= 0 {
		active = append(active, llm.UserContent(FormatCompactionContextMessage(*s.entries[compIdx].Compaction)))
		for i := keptStart; i < compIdx; i++ {
			appendActive(s.entries[i])
		}
		for i := compIdx + 1; i < len(s.entries); i++ {
			appendActive(s.entries[i])
		}
	} else {
		for _, e := range s.entries {
			appendActive(e)
		}
	}

	return llm.PrepareContentsForAPI(active)
}

// BuildContext reconstructs active native []*genai.Content, config, and cumulative usage.
func (s *Store) BuildContext() ContextView {
	s.ensureActiveBlobsHydrated()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return buildContextFromEntries(s.entries, true)
}

// BuildContextFromEntries projects session entries into native Gemini []*genai.Content.
func BuildContextFromEntries(entries []Entry) ContextView {
	return buildContextFromEntries(entries, true)
}

func buildContextFromEntries(entries []Entry, clone bool) ContextView {
	view := ContextView{LastCompactionIndex: -1}

	for i, e := range entries {
		switch e.Type {
		case EntryCompaction:
			if e.Compaction != nil {
				view.LastCompactionIndex = i
				view.HasCompaction = true
			}
		case EntryConfig:
			if e.Config != nil {
				if e.Config.Model != "" {
					view.Model = e.Config.Model
				}
				if e.Config.ThinkingLevel != "" {
					view.ThinkingLevel = e.Config.ThinkingLevel
				}
			}
		case EntryContent:
			if e.Model != "" {
				view.Model = e.Model
			}
			if e.Usage != nil {
				view.TotalUsage.Add(*e.Usage)
			}
		}
	}

	appendEntry := func(e Entry) {
		switch e.Type {
		case EntryContent:
			if e.Content != nil {
				if clone {
					view.Contents = append(view.Contents, llm.CloneContent(e.Content))
				} else {
					view.Contents = append(view.Contents, e.Content)
				}
			}
		case EntryBash:
			if e.Bash != nil && !e.Bash.ExcludeFromContext {
				view.Contents = append(view.Contents, llm.UserContent(e.Bash.ToLLMText()))
			}
		}
	}

	if view.LastCompactionIndex == -1 {
		for _, e := range entries {
			appendEntry(e)
		}
		return view
	}

	keptStart, compIdx := activeEntryRange(entries, view.LastCompactionIndex)
	comp := entries[compIdx].Compaction

	// 1. Compaction checkpoint summary.
	view.Contents = append(view.Contents, llm.UserContent(FormatCompactionContextMessage(*comp)))

	// 2. Kept entries from first_kept_id up to compaction boundary.
	for i := keptStart; i < compIdx; i++ {
		appendEntry(entries[i])
	}

	// 3. Entries appended after the compaction boundary.
	for i := compIdx + 1; i < len(entries); i++ {
		appendEntry(entries[i])
	}

	return view
}

// NewID returns a random identifier for a session, entry, or run.
func NewID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// CompactionEntries snapshots the active entry range and latest compaction checkpoint
// without cloning historical attachments; inline media byte slices are shared read-only.
func (s *Store) CompactionEntries() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	start, cp := s.activeEntryIndicesLocked()
	if cp >= 0 && start > cp {
		start = cp
	}
	out := make([]Entry, 0, len(s.entries)-start)
	for _, e := range s.entries[start:] {
		if e.Type == EntryCompaction && cp >= 0 && e.ID != s.entries[cp].ID {
			continue
		}
		c := e.Content
		e.Content = nil
		e.ToolDiffs = nil
		e.ToolMeta = nil
		cpEntry := cloneEntry(e)
		cpEntry.Content = llm.CloneContentSharedMedia(c)
		out = append(out, cpEntry)
	}
	return out
}
