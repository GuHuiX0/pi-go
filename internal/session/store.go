package session

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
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
	ReadFiles     []string `json:"read_files,omitempty"`
	ModifiedFiles []string `json:"modified_files,omitempty"`
}

// ConfigRecord records a model or thinking-level change within a session.
type ConfigRecord struct {
	Model         string            `json:"model,omitempty"`
	ThinkingLevel llm.ThinkingLevel `json:"thinking_level,omitempty"`
}

// BlobRef references an external content-addressed binary attachment (e.g. inline image)
// stored under <sessionDir>/blobs/<sha256> instead of base64 inside JSONL lines.
type BlobRef struct {
	SHA256   string `json:"sha256"`
	MIMEType string `json:"mime_type"`
	Size     int    `json:"size"`
}

// Entry is one line in a session JSONL file, storing native *genai.Content directly.
type Entry struct {
	Type       EntryType         `json:"type"`
	Version    int               `json:"version,omitempty"`
	ID         string            `json:"id"`
	CWD        string            `json:"cwd,omitempty"`
	Timestamp  time.Time         `json:"timestamp"`
	Content    *genai.Content    `json:"content,omitempty"`
	Model      string            `json:"model,omitempty"`
	StopReason string            `json:"stop_reason,omitempty"`
	Usage      *llm.Usage        `json:"usage,omitempty"`
	ToolDiffs  map[string]string `json:"tool_diffs,omitempty"`
	BlobRefs   map[int]BlobRef   `json:"blob_refs,omitempty"`
	Bash       *BashRecord       `json:"bash,omitempty"`
	Compaction *CompactionRecord `json:"compaction,omitempty"`
	Config     *ConfigRecord     `json:"config,omitempty"`
}

// SessionSummary provides metadata for listing and resuming saved sessions.
type SessionSummary struct {
	ID           string
	Path         string
	CWD          string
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
	ContextTokens int
	TotalUsage    llm.Usage
	EntryCount    int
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
	mu            sync.RWMutex
	id            string
	cwd           string
	filePath      string // empty when in-memory (--no-session)
	headerSaved   bool
	createdAt     time.Time
	entries       []Entry
	totalUsage    llm.Usage
	contextTokens int
}

// DefaultSessionsRoot returns ~/.pi-go/sessions.
func DefaultSessionsRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pi-go", "sessions"), nil
}

// EncodeCWD turns a working directory path into a short, collision-free, filesystem-safe
// directory name (<slug>-<12-hex-sha256>).
func EncodeCWD(cwd string) string {
	canon := canonicalCWD(cwd)
	sum := sha256.Sum256([]byte(canon))
	hashHex := hex.EncodeToString(sum[:6])

	slug := sanitizeSlug(cwdSlugBase(canon), 48)
	if slug == "" {
		slug = "root"
	}
	return slug + "-" + hashHex
}

func canonicalCWD(cwd string) string {
	clean := filepath.Clean(cwd)
	slash := strings.ReplaceAll(clean, "\\", "/")
	if len(slash) >= 2 && slash[1] == ':' && isASCIIAlpha(slash[0]) {
		slash = strings.ToLower(slash[:1]) + slash[1:]
	}
	return slash
}

func cwdSlugBase(canon string) string {
	trimmed := strings.TrimRight(canon, "/")
	if trimmed == "" {
		return ""
	}
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.HasSuffix(trimmed, ":") {
		return ""
	}
	return trimmed
}

func sanitizeSlug(s string, maxLen int) string {
	var b strings.Builder
	prevSep := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isASCIIAlpha(c) || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' {
			b.WriteByte(c)
			prevSep = false
		} else if !prevSep {
			b.WriteByte('_')
			prevSep = true
		}
		if b.Len() >= maxLen {
			break
		}
	}
	return strings.Trim(b.String(), "-._")
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// ResolveSessionDir resolves the directory storing sessions for cwd.
func ResolveSessionDir(cwd, customDir string) (string, error) {
	if strings.TrimSpace(customDir) != "" {
		return filepath.Clean(customDir), nil
	}
	root, err := DefaultSessionsRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, EncodeCWD(cwd)), nil
}

// New creates a fresh persistent session store (file is created lazily on first entry).
func New(cwd, sessionDir string) (*Store, error) {
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return nil, err
	}
	id := newID()
	now := time.Now().UTC()
	filename := fmt.Sprintf("%s_%s.jsonl", now.Format("20060102T150405Z"), id)
	return &Store{
		id:        id,
		cwd:       cwd,
		filePath:  filepath.Join(dir, filename),
		createdAt: now,
	}, nil
}

// NewMemory creates an ephemeral session store that never writes to disk.
func NewMemory(cwd string) *Store {
	return &Store{
		id:        newID(),
		cwd:       cwd,
		createdAt: time.Now().UTC(),
	}
}

// Open loads an existing JSONL session file.
func Open(path string) (*Store, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	s := &Store{
		filePath:    path,
		headerSaved: true,
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxJSONLLineBytes)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue // tolerate truncated trailing line after an abrupt crash
		}
		if e.Type == EntryHeader {
			s.id = e.ID
			s.cwd = e.CWD
			s.createdAt = e.Timestamp
			continue
		}
		hydrateEntryBlobs(path, &e)
		s.entries = append(s.entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read session %s: %w", path, err)
	}
	if s.id == "" {
		s.id = strings.TrimSuffix(filepath.Base(path), ".jsonl")
	}
	s.recomputeStatsLocked()
	return s, nil
}

// ContinueLatest opens the most recently updated session for cwd, or creates a new one if none exists.
func ContinueLatest(cwd, sessionDir string) (*Store, error) {
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return New(cwd, sessionDir)
	}
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return New(cwd, sessionDir)
	}
	var (
		newestPath string
		newestTime time.Time
	)
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		info, ierr := de.Info()
		if ierr != nil {
			continue
		}
		if newestPath == "" || info.ModTime().After(newestTime) {
			newestPath = filepath.Join(dir, de.Name())
			newestTime = info.ModTime()
		}
	}
	if newestPath == "" {
		return New(cwd, sessionDir)
	}
	return Open(newestPath)
}

// FindSession locates a session file by path, exact ID, or unique ID prefix.
func FindSession(cwd, sessionDir, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("empty session reference")
	}
	if info, err := os.Stat(ref); err == nil && !info.IsDir() {
		return ref, nil
	}

	list, err := ListSessions(cwd, sessionDir)
	if err != nil {
		return "", err
	}
	var matches []SessionSummary
	for _, s := range list {
		if s.ID == ref {
			return s.Path, nil
		}
		if strings.HasPrefix(s.ID, ref) {
			matches = append(matches, s)
		}
	}
	if len(matches) == 1 {
		return matches[0].Path, nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous session prefix %q (%d matches)", ref, len(matches))
	}
	return "", fmt.Errorf("session %q not found", ref)
}

// ListSessions lists saved sessions for cwd sorted newest-first.
func ListSessions(cwd, sessionDir string) ([]SessionSummary, error) {
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return nil, err
	}
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var out []SessionSummary
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		fullPath := filepath.Join(dir, de.Name())
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, summarizeSessionFile(fullPath, info.Size(), info.ModTime()))
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

const (
	sessionSummaryFullScanMaxBytes = 128 * 1024
	sessionSummarySampleBytes      = 64 * 1024
)

type summaryLine struct {
	Type      EntryType       `json:"type"`
	ID        string          `json:"id"`
	CWD       string          `json:"cwd"`
	Timestamp time.Time       `json:"timestamp"`
	Model     string          `json:"model"`
	Config    *ConfigRecord   `json:"config"`
	Content   json.RawMessage `json:"content"`
}

func applySummaryLine(sum *SessionSummary, raw []byte, countMessages bool) {
	var e summaryLine
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	switch e.Type {
	case EntryHeader:
		if e.ID != "" {
			sum.ID = e.ID
		}
		sum.CWD = e.CWD
		sum.CreatedAt = e.Timestamp
	case EntryConfig:
		if e.Config != nil && e.Config.Model != "" {
			sum.Model = e.Config.Model
		}
	case EntryContent:
		if len(e.Content) == 0 || string(e.Content) == "null" {
			return
		}
		if countMessages {
			sum.MessageCount++
		}
		if e.Model != "" {
			sum.Model = e.Model
		}
		if sum.Preview == "" {
			var c genai.Content
			if json.Unmarshal(e.Content, &c) == nil && c.Role == genai.RoleUser && !llm.IsFunctionResponseContent(&c) {
				txt := strings.Join(strings.Fields(llm.ContentText(&c)), " ")
				if runes := []rune(txt); len(runes) > 80 {
					txt = string(runes[:77]) + "..."
				}
				sum.Preview = txt
			}
		}
	}
}

func summarizeSessionFile(path string, fileSize int64, modTime time.Time) SessionSummary {
	sum := SessionSummary{
		ID:        strings.TrimSuffix(filepath.Base(path), ".jsonl"),
		Path:      path,
		UpdatedAt: modTime,
		FileSize:  fileSize,
	}
	f, err := os.Open(path)
	if err != nil {
		return sum
	}
	defer f.Close()

	if fileSize <= sessionSummaryFullScanMaxBytes {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 32*1024), maxJSONLLineBytes)
		for scanner.Scan() {
			applySummaryLine(&sum, scanner.Bytes(), true)
		}
		return sum
	}

	// Large session file: read head for header + initial user preview, then seek to tail for latest model.
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 32*1024), maxJSONLLineBytes)
	headBytes := 0
	for lines := 0; scanner.Scan(); lines++ {
		raw := scanner.Bytes()
		headBytes += len(raw) + 1
		applySummaryLine(&sum, raw, false)
		if sum.Preview != "" && headBytes >= sessionSummarySampleBytes {
			break
		}
		if lines >= 20 && headBytes >= sessionSummarySampleBytes {
			break
		}
	}

	if offset := fileSize - sessionSummarySampleBytes; offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err == nil {
			tailScanner := bufio.NewScanner(f)
			tailScanner.Buffer(make([]byte, 32*1024), maxJSONLLineBytes)
			// Skip the first partial line landed on by the raw byte seek.
			if tailScanner.Scan() {
				for tailScanner.Scan() {
					applySummaryLine(&sum, tailScanner.Bytes(), false)
				}
			}
		}
	}
	return sum
}

func (s *Store) ID() string       { s.mu.RLock(); defer s.mu.RUnlock(); return s.id }
func (s *Store) CWD() string      { s.mu.RLock(); defer s.mu.RUnlock(); return s.cwd }
func (s *Store) FilePath() string { s.mu.RLock(); defer s.mu.RUnlock(); return s.filePath }

// Stats returns an O(1) snapshot of running token and entry counters.
func (s *Store) Stats() StoreStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return StoreStats{
		SessionID:     s.id,
		SessionPath:   s.filePath,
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

func cloneEntry(e Entry) Entry {
	cp := e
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

// AppendContent persists a native Gemini *genai.Content turn with optional model/usage metadata.
func (s *Store) AppendContent(content *genai.Content, model, stopReason string, usage *llm.Usage) (Entry, error) {
	return s.AppendContentWithDiffs(content, model, stopReason, usage, nil)
}

// AppendContentWithDiffs persists a native Gemini *genai.Content turn plus optional UI tool diffs
// (kept out of FunctionResponse payloads so diffs never inflate Gemini prompt tokens).
func (s *Store) AppendContentWithDiffs(content *genai.Content, model, stopReason string, usage *llm.Usage, toolDiffs map[string]string) (Entry, error) {
	var uCopy *llm.Usage
	if usage != nil {
		u := *usage
		uCopy = &u
	}
	var diffsCopy map[string]string
	if len(toolDiffs) > 0 {
		diffsCopy = make(map[string]string, len(toolDiffs))
		for k, v := range toolDiffs {
			if v != "" {
				diffsCopy[k] = v
			}
		}
		if len(diffsCopy) == 0 {
			diffsCopy = nil
		}
	}
	return s.appendEntry(Entry{
		Type:       EntryContent,
		ID:         newID(),
		Timestamp:  time.Now().UTC(),
		Content:    llm.CloneContent(content),
		Model:      model,
		StopReason: stopReason,
		Usage:      uCopy,
		ToolDiffs:  diffsCopy,
	})
}

// Fork clones the current session's history into a brand-new independent session (leaving the original untouched).
func (s *Store) Fork(sessionDir string) (*Store, error) {
	s.mu.RLock()
	cwd := s.cwd
	persistent := s.filePath != ""
	origDir := filepath.Dir(s.filePath)
	cloned := make([]Entry, len(s.entries))
	for i, e := range s.entries {
		cloned[i] = cloneEntry(e)
	}
	s.mu.RUnlock()

	id := newID()
	now := time.Now().UTC()
	forked := &Store{
		id:        id,
		cwd:       cwd,
		createdAt: now,
		entries:   cloned,
	}
	forked.recomputeStatsLocked()

	if !persistent {
		return forked, nil
	}

	dir := origDir
	if strings.TrimSpace(sessionDir) != "" {
		resolved, err := ResolveSessionDir(cwd, sessionDir)
		if err != nil {
			return nil, err
		}
		dir = resolved
	} else if dir == "" || dir == "." {
		resolved, err := ResolveSessionDir(cwd, "")
		if err != nil {
			return nil, err
		}
		dir = resolved
	}

	filename := fmt.Sprintf("%s_%s.jsonl", now.Format("20060102T150405Z"), id)
	forked.filePath = filepath.Join(dir, filename)
	hdr := Entry{
		Type:      EntryHeader,
		Version:   SessionVersion,
		ID:        forked.id,
		CWD:       forked.cwd,
		Timestamp: forked.createdAt,
	}
	if err := writeSessionFile(forked.filePath, hdr, forked.entries); err != nil {
		return nil, err
	}
	forked.headerSaved = true
	return forked, nil
}

// UndoLastTurn removes the most recent user turn (or bash/compaction entry) and all subsequent
// model/tool entries from the session, atomically rewriting the JSONL file if persisted.
func (s *Store) UndoLastTurn() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cutIdx := -1
	for i := len(s.entries) - 1; i >= 0; i-- {
		e := s.entries[i]
		switch e.Type {
		case EntryCompaction, EntryBash:
			cutIdx = i
		case EntryContent:
			if e.Content != nil && e.Content.Role == genai.RoleUser && !llm.IsFunctionResponseContent(e.Content) {
				cutIdx = i
			}
		}
		if cutIdx >= 0 {
			break
		}
	}
	if cutIdx < 0 {
		return 0, errors.New("nothing to undo")
	}

	removed := len(s.entries) - cutIdx
	remaining := append([]Entry(nil), s.entries[:cutIdx]...)

	if s.filePath != "" && s.headerSaved {
		hdr := Entry{
			Type:      EntryHeader,
			Version:   SessionVersion,
			ID:        s.id,
			CWD:       s.cwd,
			Timestamp: s.createdAt,
		}
		if err := writeSessionFile(s.filePath, hdr, remaining); err != nil {
			return 0, err
		}
	}

	s.entries = remaining
	s.recomputeStatsLocked()
	return removed, nil
}

func writeSessionFile(path string, hdr Entry, entries []Entry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.AtomicWrite(path, 0o600, ".pi-session-*", func(w io.Writer) error {
		writeLine := func(e Entry) error {
			b, merr := marshalEntryForDisk(path, e)
			if merr != nil {
				return merr
			}
			_, werr := w.Write(append(b, '\n'))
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

func hasInlineBlob(c *genai.Content) bool {
	if c == nil {
		return false
	}
	for _, p := range c.Parts {
		if p != nil && p.InlineData != nil && len(p.InlineData.Data) > 0 {
			return true
		}
	}
	return false
}

// marshalEntryForDisk externalizes InlineData binary payloads to content-addressed files under
// <sessionDir>/blobs/<sha256> so JSONL lines remain compact while keeping in-memory entries untouched.
func marshalEntryForDisk(sessionFilePath string, e Entry) ([]byte, error) {
	if e.Type != EntryContent || !hasInlineBlob(e.Content) || sessionFilePath == "" {
		return json.Marshal(e)
	}

	blobsDir := filepath.Join(filepath.Dir(sessionFilePath), "blobs")
	if err := os.MkdirAll(blobsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create session blobs dir: %w", err)
	}

	diskEntry := e
	partsCopy := make([]*genai.Part, len(e.Content.Parts))
	refs := make(map[int]BlobRef)

	for i, p := range e.Content.Parts {
		if p == nil || p.InlineData == nil || len(p.InlineData.Data) == 0 {
			partsCopy[i] = p
			continue
		}
		sum := sha256.Sum256(p.InlineData.Data)
		hashHex := hex.EncodeToString(sum[:])
		blobPath := filepath.Join(blobsDir, hashHex)
		if _, err := os.Stat(blobPath); errors.Is(err, os.ErrNotExist) {
			if werr := fsutil.AtomicWriteFile(blobPath, p.InlineData.Data, 0o600); werr != nil {
				return nil, fmt.Errorf("write session blob %s: %w", hashHex, werr)
			}
		} else if err != nil {
			return nil, fmt.Errorf("stat session blob %s: %w", hashHex, err)
		}

		pCopy := *p
		pCopy.InlineData = nil
		partsCopy[i] = &pCopy
		refs[i] = BlobRef{
			SHA256:   hashHex,
			MIMEType: p.InlineData.MIMEType,
			Size:     len(p.InlineData.Data),
		}
	}

	diskEntry.Content = &genai.Content{
		Role:  e.Content.Role,
		Parts: partsCopy,
	}
	diskEntry.BlobRefs = refs
	return json.Marshal(diskEntry)
}

func hydrateEntryBlobs(sessionFilePath string, e *Entry) {
	if e == nil || len(e.BlobRefs) == 0 || e.Content == nil {
		return
	}
	blobsDir := filepath.Join(filepath.Dir(sessionFilePath), "blobs")
	for idx, ref := range e.BlobRefs {
		if idx < 0 || idx >= len(e.Content.Parts) {
			continue
		}
		if e.Content.Parts[idx] == nil {
			e.Content.Parts[idx] = &genai.Part{}
		}
		if !isValidSHA256Hex(ref.SHA256) {
			e.Content.Parts[idx].Text = fmt.Sprintf("[invalid attachment ref %s]", ref.MIMEType)
			continue
		}
		data, err := os.ReadFile(filepath.Join(blobsDir, ref.SHA256))
		if err != nil {
			mime := ref.MIMEType
			if mime == "" {
				mime = "attachment"
			}
			e.Content.Parts[idx].Text = fmt.Sprintf("[missing attached %s (%s)]", mime, fsutil.FormatSize(int64(ref.Size)))
			continue
		}
		e.Content.Parts[idx].InlineData = &genai.Blob{
			MIMEType: ref.MIMEType,
			Data:     data,
		}
	}
	e.BlobRefs = nil
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (s *Store) AppendBash(rec BashRecord) (Entry, error) {
	r := rec
	return s.appendEntry(Entry{
		Type:      EntryBash,
		ID:        newID(),
		Timestamp: time.Now().UTC(),
		Bash:      &r,
	})
}

func (s *Store) AppendCompaction(rec CompactionRecord) (Entry, error) {
	r := rec
	if len(r.ReadFiles) > 0 {
		r.ReadFiles = append([]string(nil), r.ReadFiles...)
	}
	if len(r.ModifiedFiles) > 0 {
		r.ModifiedFiles = append([]string(nil), r.ModifiedFiles...)
	}
	return s.appendEntry(Entry{
		Type:       EntryCompaction,
		ID:         newID(),
		Timestamp:  time.Now().UTC(),
		Compaction: &r,
	})
}

func (s *Store) AppendConfig(model string, thinking llm.ThinkingLevel) (Entry, error) {
	return s.appendEntry(Entry{
		Type:      EntryConfig,
		ID:        newID(),
		Timestamp: time.Now().UTC(),
		Config: &ConfigRecord{
			Model:         model,
			ThinkingLevel: thinking,
		},
	})
}

func (s *Store) appendEntry(e Entry) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.filePath != "" {
		if err := s.persistLocked(e); err != nil {
			return Entry{}, err
		}
	}
	s.entries = append(s.entries, e)
	s.applyStatsEntryLocked(e)
	return cloneEntry(e), nil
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
	for _, e := range s.entries {
		if e.Type == EntryContent && e.Usage != nil {
			total.Add(*e.Usage)
		}
	}
	s.totalUsage = total
	s.contextTokens = EstimateContextTokens(s.entries)
}

func (s *Store) persistLocked(e Entry) error {
	if err := os.MkdirAll(filepath.Dir(s.filePath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	if !s.headerSaved {
		hdr := Entry{
			Type:      EntryHeader,
			Version:   SessionVersion,
			ID:        s.id,
			CWD:       s.cwd,
			Timestamp: s.createdAt,
		}
		b, err := json.Marshal(hdr)
		if err != nil {
			return err
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			return err
		}
		s.headerSaved = true
	}

	b, err := marshalEntryForDisk(s.filePath, e)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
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

// BuildAPIContents constructs API-ready []*genai.Content in a single copy pass, avoiding the
// double deep-copy of calling BuildContext followed by llm.PrepareContentsForAPI.
func (s *Store) BuildAPIContents() []*genai.Content {
	s.mu.RLock()
	defer s.mu.RUnlock()
	view := buildContextFromEntries(s.entries, false)
	return llm.PrepareContentsForAPI(view.Contents)
}

// BuildContext reconstructs active native []*genai.Content, config, and cumulative usage.
func (s *Store) BuildContext() ContextView {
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

	comp := entries[view.LastCompactionIndex].Compaction

	// 1. Compaction checkpoint summary.
	view.Contents = append(view.Contents, llm.UserContent(FormatCompactionContextMessage(*comp)))

	// 2. Kept entries from first_kept_id up to compaction boundary.
	if comp.FirstKeptID != "" {
		found := false
		for i := 0; i < view.LastCompactionIndex; i++ {
			if entries[i].ID == comp.FirstKeptID {
				found = true
			}
			if found {
				appendEntry(entries[i])
			}
		}
	}

	// 3. Entries appended after the compaction boundary.
	for i := view.LastCompactionIndex + 1; i < len(entries); i++ {
		appendEntry(entries[i])
	}

	return view
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
