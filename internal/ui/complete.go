package ui

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/genai"

	"pi-go/internal/llm"
)

const (
	maxAutocompleteFiles = 3000
	maxAutocompleteDepth = 8
	fileIndexCacheTTL    = 3 * time.Second
	maxInlineImageBytes  = 15 * 1024 * 1024 // safely below 32MB JSONL line cap after base64
)

var ignoredCompleteDirs = map[string]struct{}{
	".git":         {},
	".hg":          {},
	".svn":         {},
	"node_modules": {},
	"vendor":       {},
	"dist":         {},
	"build":        {},
	"target":       {},
	".next":        {},
	".cache":       {},
	"__pycache__":  {},
	".venv":        {},
}

var supportedImageMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

// slashCommandsWithArgs lists slash commands that expect an argument after a space.
var slashCommandsWithArgs = map[string]bool{
	"model":    true,
	"thinking": true,
	"compact":  true,
	"resume":   true,
	"fork":     true,
}

type fileIndexCache struct {
	cwd       string
	files     []string
	refreshed time.Time
}

func (c *fileIndexCache) List(cwd string) []string {
	if c.cwd == cwd && len(c.files) > 0 && time.Since(c.refreshed) < fileIndexCacheTTL {
		return c.files
	}
	c.cwd = cwd
	c.files = listWorkspaceFiles(cwd, maxAutocompleteFiles, maxAutocompleteDepth)
	c.refreshed = time.Now()
	return c.files
}

func listWorkspaceFiles(cwd string, maxFiles, maxDepth int) []string {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	root := filepath.Clean(cwd)
	var files []string

	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == root {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if _, skip := ignoredCompleteDirs[name]; skip {
				return filepath.SkipDir
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr == nil && strings.Count(filepath.ToSlash(rel), "/")+1 > maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= maxFiles {
			return fs.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files
}

type completionSession struct {
	active     bool
	row        int
	startByte  int // byte offset within logical line `row`
	endByte    int // byte offset within logical line `row` (updated after each replacement)
	lastValue  string
	candidates []string
	labels     []string // concise display labels for status hint bar
	index      int      // -1 when only LCP was inserted
}

func (cs *completionSession) reset() {
	*cs = completionSession{}
}

// computeCompletions inspects the text before the cursor on `row` and returns the
// replaceable byte span [startByte, endByte) on that line along with replacement candidates.
func computeCompletions(row int, lineBeforeCursor string, files []string) (startByte int, candidates []string, labels []string, addSpaceOnSingle bool) {
	// 1. Slash command or slash command argument on line 0.
	if row == 0 && strings.HasPrefix(lineBeforeCursor, "/") {
		spaceIdx := strings.IndexByte(lineBeforeCursor, ' ')
		if spaceIdx == -1 {
			prefix := strings.ToLower(strings.TrimPrefix(lineBeforeCursor, "/"))
			for _, cmd := range BuiltinCommands {
				if prefix == "" || strings.HasPrefix(cmd.Name, prefix) {
					tok := "/" + cmd.Name
					candidates = append(candidates, tok)
					labels = append(labels, tok)
				}
			}
			if len(candidates) == 1 {
				name := strings.TrimPrefix(candidates[0], "/")
				addSpaceOnSingle = slashCommandsWithArgs[name]
			}
			return 0, candidates, labels, addSpaceOnSingle
		}

		cmdName := strings.ToLower(strings.TrimPrefix(lineBeforeCursor[:spaceIdx], "/"))
		argStart := spaceIdx + 1
		for argStart < len(lineBeforeCursor) && lineBeforeCursor[argStart] == ' ' {
			argStart++
		}
		argPrefix := lineBeforeCursor[argStart:]
		if strings.ContainsRune(argPrefix, ' ') {
			// Fall through to @file completion for later arguments.
		} else {
			lowerPrefix := strings.ToLower(argPrefix)
			switch cmdName {
			case "model":
				for _, m := range llm.DefaultGeminiModels {
					if lowerPrefix == "" || strings.HasPrefix(strings.ToLower(m.ID), lowerPrefix) {
						candidates = append(candidates, m.ID)
						labels = append(labels, m.ID)
					}
				}
				return argStart, candidates, labels, false
			case "thinking":
				for _, lvl := range llm.ValidThinkingLevels {
					s := string(lvl)
					if lowerPrefix == "" || strings.HasPrefix(s, lowerPrefix) {
						candidates = append(candidates, s)
						labels = append(labels, s)
					}
				}
				return argStart, candidates, labels, false
			}
		}
	}

	// 2. @file path completion anywhere in the line.
	tokStart := len(lineBeforeCursor)
	for tokStart > 0 {
		r, size := utf8.DecodeLastRuneInString(lineBeforeCursor[:tokStart])
		if unicode.IsSpace(r) {
			break
		}
		tokStart -= size
	}
	token := lineBeforeCursor[tokStart:]
	if !strings.HasPrefix(token, "@") {
		return 0, nil, nil, false
	}

	query := strings.TrimPrefix(token, "@")
	query = strings.TrimPrefix(query, `"`)
	query = strings.ReplaceAll(query, "\\", "/")
	matched := matchFilePaths(files, query, 24)
	for _, p := range matched {
		if strings.ContainsRune(p, ' ') {
			candidates = append(candidates, `@"`+p+`"`)
		} else {
			candidates = append(candidates, "@"+p)
		}
		labels = append(labels, p)
	}
	return tokStart, candidates, labels, true
}

func matchFilePaths(files []string, query string, limit int) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	type scored struct {
		path string
		rank int
	}
	var hits []scored
	for _, p := range files {
		lp := strings.ToLower(p)
		base := lp
		if idx := strings.LastIndexByte(lp, '/'); idx >= 0 {
			base = lp[idx+1:]
		}
		switch {
		case q == "":
			hits = append(hits, scored{path: p, rank: 0})
		case strings.HasPrefix(lp, q):
			hits = append(hits, scored{path: p, rank: 0})
		case strings.HasPrefix(base, q):
			hits = append(hits, scored{path: p, rank: 1})
		case strings.Contains(lp, q):
			hits = append(hits, scored{path: p, rank: 2})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		if len(hits[i].path) != len(hits[j].path) {
			return len(hits[i].path) < len(hits[j].path)
		}
		return hits[i].path < hits[j].path
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.path
	}
	return out
}

func longestCommonPrefix(items []string) string {
	if len(items) == 0 {
		return ""
	}
	prefix := []rune(items[0])
	for _, s := range items[1:] {
		rs := []rune(s)
		n := min(len(prefix), len(rs))
		i := 0
		for i < n && prefix[i] == rs[i] {
			i++
		}
		prefix = prefix[:i]
		if len(prefix) == 0 {
			return ""
		}
	}
	return string(prefix)
}

func formatCompletionHints(cs completionSession, maxWidth int) string {
	if !cs.active || len(cs.labels) == 0 {
		return ""
	}
	header := fmt.Sprintf("Tab (%d/%d): ", max(1, cs.index+1), len(cs.labels))
	if cs.index < 0 {
		header = fmt.Sprintf("Tab (%d matches): ", len(cs.labels))
	}
	var parts []string
	start := 0
	if cs.index >= 4 {
		start = cs.index - 2
	}
	used := len(header)
	for i := start; i < len(cs.labels); i++ {
		lbl := cs.labels[i]
		if i == cs.index {
			lbl = "[" + lbl + "]"
		}
		need := len(lbl)
		if len(parts) > 0 {
			need += 2
		}
		if maxWidth > 20 && used+need > maxWidth-4 && len(parts) > 0 {
			parts = append(parts, "...")
			break
		}
		parts = append(parts, lbl)
		used += need
	}
	return header + strings.Join(parts, "  ")
}

// --- @image.png inline media attachment resolution ---

// buildUserContentWithImages inspects userText for @path references to local image files
// (.png, .jpg, .jpeg, .webp, .gif) and attaches them as genai.Part.InlineData alongside the text.
func buildUserContentWithImages(cwd, userText string) (content *genai.Content, labels []string, warnings []string) {
	parts := []*genai.Part{genai.NewPartFromText(userText)}
	seen := make(map[string]struct{})

	for _, rawRef := range extractAtFileRefs(userText) {
		absPath, ok := resolveExistingImagePath(cwd, rawRef)
		if !ok {
			continue
		}
		if _, dup := seen[absPath]; dup {
			continue
		}
		seen[absPath] = struct{}{}

		ext := strings.ToLower(filepath.Ext(absPath))
		mimeType, ok := supportedImageMIME[ext]
		if !ok {
			continue
		}
		info, err := os.Stat(absPath)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Size() == 0 {
			warnings = append(warnings, fmt.Sprintf("Skipped empty image %s", rawRef))
			continue
		}
		if info.Size() > maxInlineImageBytes {
			warnings = append(warnings, fmt.Sprintf("Skipped %s (%s exceeds 15MB inline limit)", rawRef, formatBytesCompact(info.Size())))
			continue
		}
		data, err := os.ReadFile(absPath)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Failed to read image %s: %v", rawRef, err))
			continue
		}
		parts = append(parts, genai.NewPartFromBytes(data, mimeType))
		labels = append(labels, fmt.Sprintf("%s (%s, %s)", filepath.Base(absPath), mimeType, formatBytesCompact(int64(len(data)))))
	}

	return &genai.Content{Role: genai.RoleUser, Parts: parts}, labels, warnings
}

// extractAtFileRefs finds @path and @"path with spaces" references without matching email addresses.
func extractAtFileRefs(text string) []string {
	var refs []string
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if !unicode.IsSpace(prev) && prev != '(' && prev != '[' && prev != '{' && prev != '"' && prev != '\'' {
				continue
			}
		}
		j := i + 1
		if j >= len(text) {
			break
		}
		if text[j] == '"' {
			j++
			end := strings.IndexByte(text[j:], '"')
			if end > 0 {
				refs = append(refs, text[j:j+end])
				i = j + end
			}
			continue
		}
		end := j
		for end < len(text) {
			r, size := utf8.DecodeRuneInString(text[end:])
			if unicode.IsSpace(r) {
				break
			}
			end += size
		}
		if end > j {
			refs = append(refs, text[j:end])
			i = end - 1
		}
	}
	return refs
}

func resolveExistingImagePath(cwd, rawRef string) (string, bool) {
	candidates := []string{rawRef}
	if trimmed := strings.TrimRight(rawRef, ",.;:!?)]}'\""); trimmed != "" && trimmed != rawRef {
		candidates = append(candidates, trimmed)
	}
	for _, c := range candidates {
		ext := strings.ToLower(filepath.Ext(c))
		if _, ok := supportedImageMIME[ext]; !ok {
			continue
		}
		p := resolveLocalPath(cwd, c)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, true
		}
	}
	return "", false
}

func resolveLocalPath(cwd, raw string) string {
	p := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

func inlineImageLabelsFromContent(c *genai.Content) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, p := range c.Parts {
		if p != nil && p.InlineData != nil {
			mime := p.InlineData.MIMEType
			if mime == "" {
				mime = "application/octet-stream"
			}
			out = append(out, fmt.Sprintf("image (%s, %s)", mime, formatBytesCompact(int64(len(p.InlineData.Data)))))
		}
	}
	return out
}

func formatBytesCompact(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	default:
		return fmt.Sprintf("%dB", n)
	}
}
