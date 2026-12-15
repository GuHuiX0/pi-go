package session

import (
	"bufio"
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

	"pi-go/internal/llm"
)

const (
	sessionSummaryFullScanMaxBytes = 128 * 1024
	sessionSummarySampleBytes      = 64 * 1024
	maxSummaryCacheEntries         = 512
)

type cachedSessionSummary struct {
	size        int64
	modTimeNano int64
	summary     SessionSummary
}

var (
	summaryCacheMu    sync.RWMutex
	summaryCache      = make(map[string]cachedSessionSummary)
	summaryCacheOrder []string
)

func putCachedSummaryLocked(path string, entry cachedSessionSummary) {
	if _, exists := summaryCache[path]; !exists {
		for len(summaryCache) >= maxSummaryCacheEntries && len(summaryCacheOrder) > 0 {
			oldest := summaryCacheOrder[0]
			summaryCacheOrder = summaryCacheOrder[1:]
			if _, ok := summaryCache[oldest]; ok {
				delete(summaryCache, oldest)
				break
			}
		}
		if len(summaryCache) >= maxSummaryCacheEntries {
			clear(summaryCache)
			summaryCacheOrder = nil
		}
		summaryCacheOrder = append(summaryCacheOrder, path)
	}
	summaryCache[path] = entry
}

func getCachedSummary(path string, size int64, modTime time.Time) SessionSummary {
	modNano := modTime.UnixNano()
	summaryCacheMu.RLock()
	if hit, ok := summaryCache[path]; ok && hit.size == size && hit.modTimeNano == modNano {
		summaryCacheMu.RUnlock()
		return hit.summary
	}
	summaryCacheMu.RUnlock()

	sum := summarizeSessionFile(path, size, modTime)

	summaryCacheMu.Lock()
	putCachedSummaryLocked(path, cachedSessionSummary{
		size:        size,
		modTimeNano: modNano,
		summary:     sum,
	})
	summaryCacheMu.Unlock()
	return sum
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

	metaMap := loadMetaFileCached(dir)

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
		sum := getCachedSummary(fullPath, info.Size(), info.ModTime())
		if m, ok := metaMap[sum.ID]; ok {
			sum.Title = m.Title
			sum.Pinned = m.Pinned
		}
		out = append(out, sum)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

type summaryLine struct {
	Type         EntryType       `json:"type"`
	ID           string          `json:"id"`
	CWD          string          `json:"cwd"`
	ParentID     string          `json:"parent_id"`
	BranchFromID string          `json:"branch_from_id"`
	Timestamp    time.Time       `json:"timestamp"`
	Model        string          `json:"model"`
	Config       *ConfigRecord   `json:"config"`
	Content      json.RawMessage `json:"content"`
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
		sum.ParentID = e.ParentID
		sum.BranchFromID = e.BranchFromID
		sum.CreatedAt = e.Timestamp
	case EntryConfig:
		if e.Config != nil && e.Config.Model != "" {
			sum.Model = e.Config.Model
		}
	case EntryBash, EntryCompaction:
		sum.Empty = false
	case EntryContent:
		sum.Empty = false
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
		sum.Empty = true
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 32*1024), maxJSONLLineBytes)
		for scanner.Scan() {
			applySummaryLine(&sum, scanner.Bytes(), true)
		}
		if scanner.Err() != nil || sum.CWD == "" {
			sum.Empty = false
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
