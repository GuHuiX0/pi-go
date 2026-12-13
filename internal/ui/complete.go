package ui

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"pi-go/internal/llm"
)

const (
	maxAutocompleteFiles = 3000
	maxAutocompleteDepth = 8
	fileIndexCacheTTL    = 3 * time.Second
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

// slashCommandsWithArgs lists slash commands that expect an argument after a space.
var slashCommandsWithArgs = map[string]bool{
	"model":    true,
	"thinking": true,
	"compact":  true,
	"resume":   true,
}

type indexedFile struct {
	path      string
	lower     string
	lowerBase string
}

func makeIndexedFile(slashPath string) indexedFile {
	lp := strings.ToLower(slashPath)
	base := lp
	if idx := strings.LastIndexByte(lp, '/'); idx >= 0 {
		base = lp[idx+1:]
	}
	return indexedFile{
		path:      slashPath,
		lower:     lp,
		lowerBase: base,
	}
}

type fileIndexCache struct {
	mu         sync.Mutex
	cwd        string
	files      []indexedFile
	refreshed  time.Time
	refreshing bool
}

// Warmup triggers a non-blocking background refresh so the first Tab press is instant.
func (c *fileIndexCache) Warmup(cwd string) {
	if strings.TrimSpace(cwd) == "" {
		return
	}
	c.mu.Lock()
	if c.refreshing || (c.cwd == cwd && len(c.files) > 0 && time.Since(c.refreshed) < fileIndexCacheTTL) {
		c.mu.Unlock()
		return
	}
	c.refreshing = true
	c.mu.Unlock()

	go c.refreshAsync(cwd)
}

// List returns cached workspace files, refreshing stale entries asynchronously in the background
// (stale-while-revalidate) and scanning synchronously only on a completely cold cache.
func (c *fileIndexCache) List(cwd string) []indexedFile {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	c.mu.Lock()
	if c.cwd == cwd && len(c.files) > 0 {
		files := c.files
		stale := time.Since(c.refreshed) >= fileIndexCacheTTL
		if stale && !c.refreshing {
			c.refreshing = true
			go c.refreshAsync(cwd)
		}
		c.mu.Unlock()
		return files
	}
	c.mu.Unlock()

	files := listWorkspaceFiles(cwd, maxAutocompleteFiles, maxAutocompleteDepth)
	c.mu.Lock()
	c.cwd = cwd
	c.files = files
	c.refreshed = time.Now()
	c.mu.Unlock()
	return files
}

func (c *fileIndexCache) refreshAsync(cwd string) {
	files := listWorkspaceFiles(cwd, maxAutocompleteFiles, maxAutocompleteDepth)
	c.mu.Lock()
	c.cwd = cwd
	c.files = files
	c.refreshed = time.Now()
	c.refreshing = false
	c.mu.Unlock()
}

func listWorkspaceFiles(cwd string, maxFiles, maxDepth int) []indexedFile {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	root := filepath.Clean(cwd)
	if gitFiles, ok := listGitWorkspaceFiles(root, maxFiles, maxDepth); ok {
		return gitFiles
	}
	return walkWorkspaceFiles(root, maxFiles, maxDepth)
}

func hasGitRoot(dir string) bool {
	cur := dir
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// listGitWorkspaceFiles uses `git ls-files -z --cached --others --exclude-standard`
// so @file completion respects .gitignore cleanly without manual ignore parsing.
func listGitWorkspaceFiles(root string, maxFiles, maxDepth int) ([]indexedFile, bool) {
	if !hasGitRoot(root) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}

	rawPaths := bytes.Split(out, []byte{0})
	seen := make(map[string]struct{}, min(len(rawPaths), maxFiles))
	paths := make([]string, 0, min(len(rawPaths), maxFiles))
	for _, rp := range rawPaths {
		if len(rp) == 0 {
			continue
		}
		p := strings.TrimPrefix(filepath.ToSlash(string(rp)), "./")
		if p == "" {
			continue
		}
		if maxDepth > 0 && strings.Count(p, "/")+1 > maxDepth {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
		if len(paths) >= maxFiles {
			break
		}
	}
	sort.Strings(paths)
	indexed := make([]indexedFile, len(paths))
	for i, p := range paths {
		indexed[i] = makeIndexedFile(p)
	}
	return indexed, true
}

func walkWorkspaceFiles(root string, maxFiles, maxDepth int) []indexedFile {
	rootPrefix := root
	if !strings.HasSuffix(rootPrefix, string(filepath.Separator)) {
		rootPrefix += string(filepath.Separator)
	}
	var paths []string

	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == root {
			return nil
		}
		rel := strings.TrimPrefix(path, rootPrefix)
		slashRel := filepath.ToSlash(rel)
		if d.IsDir() {
			if _, skip := ignoredCompleteDirs[d.Name()]; skip {
				return filepath.SkipDir
			}
			if strings.Count(slashRel, "/")+1 > maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		paths = append(paths, slashRel)
		if len(paths) >= maxFiles {
			return fs.SkipAll
		}
		return nil
	})
	sort.Strings(paths)
	indexed := make([]indexedFile, len(paths))
	for i, p := range paths {
		indexed[i] = makeIndexedFile(p)
	}
	return indexed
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
func computeCompletions(row int, lineBeforeCursor string, files []indexedFile) (startByte int, candidates []string, labels []string, addSpaceOnSingle bool) {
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
		if !strings.ContainsRune(argPrefix, ' ') {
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

func matchFilePaths(files []indexedFile, query string, limit int) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	type scored struct {
		path string
		rank int
	}
	var hits []scored
	for _, f := range files {
		switch {
		case q == "":
			hits = append(hits, scored{path: f.path, rank: 0})
		case strings.HasPrefix(f.lower, q):
			hits = append(hits, scored{path: f.path, rank: 0})
		case strings.HasPrefix(f.lowerBase, q):
			hits = append(hits, scored{path: f.path, rank: 1})
		case strings.Contains(f.lower, q):
			hits = append(hits, scored{path: f.path, rank: 2})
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
