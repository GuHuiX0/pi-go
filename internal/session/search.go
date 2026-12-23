package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"pi-go/internal/limits"
)

var scanSlots = make(limits.Pool, limits.Setting("PI_SEARCH_SLOTS", 8, 32))

const (
	maxSnippetsPerSession = 3
	snippetContextRunes   = 44
	maxPartialWordBytes   = 24
	maxSearchWorkers      = 8
)

// SearchSnippet describes a single matching line or turn inside a session.
type SearchSnippet struct {
	EntryID string `json:"entryId,omitempty"`
	Role    string `json:"role,omitempty"`
	Text    string `json:"text"`
}

// SessionSearchResult pairs a matched session summary with up to 3 text snippets.
type SessionSearchResult struct {
	Summary  SessionSummary
	Matches  []SearchSnippet
	HitCount int
}

// searchLine decodes only text-bearing fields of a JSONL entry, skipping binary InlineData payloads.
type searchLine struct {
	Type    EntryType `json:"type"`
	ID      string    `json:"id"`
	Content *struct {
		Role  string `json:"role"`
		Parts []struct {
			Text         string `json:"text"`
			FunctionCall *struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"functionCall"`
			FunctionResponse *struct {
				Name     string         `json:"name"`
				Response map[string]any `json:"response"`
			} `json:"functionResponse"`
		} `json:"parts"`
	} `json:"content"`
	Bash *struct {
		Command string `json:"command"`
		Output  string `json:"output"`
	} `json:"bash"`
	Compaction *struct {
		Summary string `json:"summary"`
	} `json:"compaction"`
}

// SearchSessions searches titles, previews, IDs, and full JSONL transcript text across
// all saved sessions for cwd, returning up to limit matching sessions ordered by relevance/recency.
func SearchSessions(ctx context.Context, cwd, sessionDir, query string, limit int) ([]SessionSearchResult, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 30
	}

	sessions, err := ListSessions(cwd, sessionDir)
	if err != nil {
		return nil, err
	}
	if len(sessions) == 0 {
		return nil, nil
	}

	prefilter := canBytePrefilter(q)
	slots := make([]SessionSearchResult, len(sessions))

	searchOne := func(i int) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		sum := sessions[i]
		var matches []SearchSnippet
		hits := 0

		// Fast metadata match (title / ID).
		if sum.Title != "" && strings.Contains(strings.ToLower(sum.Title), q) {
			hits++
			matches = append(matches, SearchSnippet{Role: "title", Text: sum.Title})
		} else if strings.Contains(strings.ToLower(sum.ID), q) {
			hits++
			matches = append(matches, SearchSnippet{Role: "id", Text: sum.ID})
		}

		// Stream-scan full session JSONL text for deeper hits and EntryID navigation.
		if err := scanSlots.Acquire(ctx); err != nil {
			return err
		}
		fileMatches, fileHits, serr := scanSessionFile(ctx, sum.Path, q, prefilter, maxSnippetsPerSession-len(matches))
		scanSlots.Release()
		if serr != nil && ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		hits += fileHits
		matches = append(matches, fileMatches...)

		if hits > 0 {
			slots[i] = SessionSearchResult{
				Summary:  sum,
				Matches:  matches,
				HitCount: hits,
			}
		}
		return nil
	}

	workers := runtime.GOMAXPROCS(0)
	if workers > maxSearchWorkers {
		workers = maxSearchWorkers
	}
	if workers > len(sessions) {
		workers = len(sessions)
	}

	if workers <= 1 {
		hitsCount := 0
		for i := range sessions {
			if err := searchOne(i); err != nil {
				return nil, err
			}
			if slots[i].HitCount > 0 {
				hitsCount++
				if hitsCount >= limit {
					break
				}
			}
		}
	} else {
		var (
			nextIdx    atomic.Int64
			stop       atomic.Bool
			progressMu sync.Mutex
			done       = make([]bool, len(sessions))
			watermark  int
			prefixHits int
			wg         sync.WaitGroup
		)
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					if stop.Load() || (ctx != nil && ctx.Err() != nil) {
						return
					}
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(sessions) {
						return
					}
					_ = searchOne(idx)
					progressMu.Lock()
					done[idx] = true
					for watermark < len(sessions) && done[watermark] {
						if slots[watermark].HitCount > 0 {
							prefixHits++
						}
						watermark++
					}
					if prefixHits >= limit {
						stop.Store(true)
					}
					progressMu.Unlock()
				}
			}()
		}
		wg.Wait()
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	results := make([]SessionSearchResult, 0, min(limit, len(sessions)))
	for i := range slots {
		if slots[i].HitCount > 0 {
			results = append(results, slots[i])
			if len(results) >= limit {
				break
			}
		}
	}
	return results, nil
}

// canBytePrefilter reports whether lowerQuery can safely pre-filter raw JSONL bytes before
// json.Unmarshal without false negatives. Queries containing JSON-escaped characters (<, >, &,
// ", \, control chars, U+2028/U+2029) or case-folding non-ASCII letters fall back to full decode.
func canBytePrefilter(lowerQuery string) bool {
	if lowerQuery == "" {
		return false
	}
	for _, r := range lowerQuery {
		if r < 0x20 {
			return false
		}
		switch r {
		case '<', '>', '&', '"', '\\', '\u2028', '\u2029':
			return false
		}
		if r >= 0x80 && unicode.SimpleFold(r) != r {
			return false
		}
	}
	return true
}

// containsFoldASCII reports whether haystack contains lowerNeedle with ASCII case-folding
// and exact byte matching for non-ASCII UTF-8 bytes (zero allocations).
func containsFoldASCII(haystack []byte, lowerNeedle string) bool {
	nLen := len(lowerNeedle)
	if nLen == 0 {
		return true
	}
	hLen := len(haystack)
	if nLen > hLen {
		return false
	}
	first := lowerNeedle[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := hLen - nLen
	for pos := 0; pos <= limit; {
		rem := haystack[pos : limit+1]
		idx := bytes.IndexByte(rem, first)
		if firstUpper != first && idx != 0 {
			searchWin := rem
			if idx > 0 {
				searchWin = rem[:idx]
			}
			if uIdx := bytes.IndexByte(searchWin, firstUpper); uIdx >= 0 {
				idx = uIdx
			}
		}
		if idx < 0 {
			return false
		}
		cand := pos + idx
		matched := true
		for j := 1; j < nLen; j++ {
			hb := haystack[cand+j]
			if hb >= 'A' && hb <= 'Z' {
				hb += 'a' - 'A'
			}
			if hb != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
		pos = cand + 1
	}
	return false
}

func scanSessionFile(ctx context.Context, path, lowerQuery string, prefilter bool, maxSnippets int) ([]SearchSnippet, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxJSONLLineBytes)

	var snippets []SearchSnippet
	hits := 0
	lineNum := 0

	for sc.Scan() {
		lineNum++
		if ctx != nil && lineNum%64 == 0 && ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		if prefilter && !containsFoldASCII(raw, lowerQuery) {
			continue
		}

		var e searchLine
		if json.Unmarshal(raw, &e) != nil {
			continue
		}

		role, text := extractSearchableText(&e)
		if text == "" {
			continue
		}
		lower := strings.ToLower(text)
		idx := strings.Index(lower, lowerQuery)
		if idx < 0 {
			continue
		}
		hits++
		if maxSnippets > 0 && len(snippets) < maxSnippets {
			snippets = append(snippets, SearchSnippet{
				EntryID: e.ID,
				Role:    role,
				Text:    buildSnippet(text, idx, len(lowerQuery)),
			})
		}
	}
	return snippets, hits, sc.Err()
}

func extractSearchableText(e *searchLine) (role, text string) {
	switch e.Type {
	case EntryContent:
		if e.Content == nil {
			return "", ""
		}
		var parts []string
		isFuncResp := false
		for _, p := range e.Content.Parts {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
			if p.FunctionCall != nil {
				parts = append(parts, p.FunctionCall.Name)
				for _, v := range p.FunctionCall.Args {
					if s, ok := v.(string); ok && s != "" {
						parts = append(parts, s)
					}
				}
			}
			if p.FunctionResponse != nil {
				isFuncResp = true
				for _, key := range []string{"output", "error"} {
					if s, ok := p.FunctionResponse.Response[key].(string); ok && s != "" {
						parts = append(parts, s)
					}
				}
			}
		}
		if len(parts) == 0 {
			return "", ""
		}
		role = e.Content.Role
		if isFuncResp {
			role = "tool"
		} else if role == "model" {
			role = "assistant"
		}
		return role, strings.Join(parts, "\n")

	case EntryBash:
		if e.Bash == nil {
			return "", ""
		}
		if e.Bash.Output != "" {
			return "bash", e.Bash.Command + "\n" + e.Bash.Output
		}
		return "bash", e.Bash.Command

	case EntryCompaction:
		if e.Compaction == nil {
			return "", ""
		}
		return "compaction", e.Compaction.Summary
	}
	return "", ""
}

// buildSnippet extracts a clean single-line window around byteIdx in text, safely respecting UTF-8 runes.
// A word cut off at either end is dropped. A longer run without spaces, such as Chinese, is cut at the window.
func buildSnippet(text string, matchByteIdx, matchLen int) string {
	// Convert byte offset from lowercased string safely by clamping within original text bounds.
	if matchByteIdx < 0 {
		matchByteIdx = 0
	}
	if matchByteIdx > len(text) {
		matchByteIdx = len(text)
	}
	for matchByteIdx > 0 && !utf8.RuneStart(text[matchByteIdx]) {
		matchByteIdx--
	}
	// Walk backward ~snippetContextRunes runes from matchByteIdx.
	start := matchByteIdx
	for n := 0; n < snippetContextRunes && start > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(text[:start])
		start -= size
	}
	// Walk forward from match end.
	end := matchByteIdx + matchLen
	if end > len(text) {
		end = len(text)
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	matchEnd := end
	for n := 0; n < snippetContextRunes && end < len(text); n++ {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}

	if cut := strings.IndexFunc(text[start:matchByteIdx], unicode.IsSpace); start > 0 && cut >= 0 && cut < maxPartialWordBytes {
		start += cut
	}
	if cut := strings.LastIndexFunc(text[matchEnd:end], unicode.IsSpace); end < len(text) && cut >= 0 && end-matchEnd-cut < maxPartialWordBytes {
		end = matchEnd + cut
	}

	window := strings.Join(strings.Fields(text[start:end]), " ")
	if start > 0 {
		window = "…" + window
	}
	if end < len(text) {
		window += "…"
	}
	return window
}
