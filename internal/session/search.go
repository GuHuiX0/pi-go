package session

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	maxSnippetsPerSession = 3
	snippetContextRunes   = 44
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
			Thought      bool   `json:"thought"`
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

	var results []SessionSearchResult
	for _, sum := range sessions {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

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
		fileMatches, fileHits, serr := scanSessionFile(ctx, sum.Path, q, maxSnippetsPerSession-len(matches))
		if serr != nil {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		hits += fileHits
		matches = append(matches, fileMatches...)

		if hits > 0 {
			results = append(results, SessionSearchResult{
				Summary:  sum,
				Matches:  matches,
				HitCount: hits,
			})
			if len(results) >= limit {
				break
			}
		}
	}
	return results, nil
}

func scanSessionFile(ctx context.Context, path, lowerQuery string, maxSnippets int) ([]SearchSnippet, int, error) {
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
		if len(snippets) < maxSnippets {
			snippets = append(snippets, SearchSnippet{
				EntryID: e.ID,
				Role:    role,
				Text:    buildSnippet(text, idx, len(lowerQuery)),
			})
			if len(snippets) >= maxSnippets {
				// Stop early once we have enough snippets for this session.
				break
			}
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
	for n := 0; n < snippetContextRunes && end < len(text); n++ {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}

	window := strings.Join(strings.Fields(text[start:end]), " ")
	if start > 0 {
		window = "..." + window
	}
	if end < len(text) {
		window = window + "..."
	}
	return window
}
