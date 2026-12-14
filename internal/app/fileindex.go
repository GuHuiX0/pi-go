package app

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	MaxAutocompleteFiles = 3000
	MaxAutocompleteDepth = 8
	fileIndexCacheTTL    = 15 * time.Second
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

// IndexedFile stores a slash-normalized relative workspace path with precomputed lowercase keys.
type IndexedFile struct {
	Path      string
	Lower     string
	LowerBase string
}

func makeIndexedFile(slashPath string) IndexedFile {
	lp := strings.ToLower(slashPath)
	base := lp
	if idx := strings.LastIndexByte(lp, '/'); idx >= 0 {
		base = lp[idx+1:]
	}
	return IndexedFile{
		Path:      slashPath,
		Lower:     lp,
		LowerBase: base,
	}
}

// FileIndexCache caches workspace file listings with stale-while-revalidate background refreshes.
type FileIndexCache struct {
	mu         sync.Mutex
	cwd        string
	files      []IndexedFile
	refreshed  time.Time
	refreshing bool
}

// Warmup triggers a non-blocking background refresh so the first @file lookup is instant.
func (c *FileIndexCache) Warmup(cwd string) {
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
func (c *FileIndexCache) List(cwd string) []IndexedFile {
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

	files := ListWorkspaceFiles(cwd, MaxAutocompleteFiles, MaxAutocompleteDepth)
	c.mu.Lock()
	c.cwd = cwd
	c.files = files
	c.refreshed = time.Now()
	c.mu.Unlock()
	return files
}

// Match returns up to limit ranked workspace paths matching query.
func (c *FileIndexCache) Match(cwd, query string, limit int) []string {
	return MatchFilePaths(c.List(cwd), query, limit)
}

func (c *FileIndexCache) refreshAsync(cwd string) {
	files := ListWorkspaceFiles(cwd, MaxAutocompleteFiles, MaxAutocompleteDepth)
	c.mu.Lock()
	c.cwd = cwd
	c.files = files
	c.refreshed = time.Now()
	c.refreshing = false
	c.mu.Unlock()
}

// ListWorkspaceFiles indexes workspace files, preferring git ls-files when inside a git repo
// so .gitignore rules are respected, falling back to filepath.WalkDir otherwise.
func ListWorkspaceFiles(cwd string, maxFiles, maxDepth int) []IndexedFile {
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
func listGitWorkspaceFiles(root string, maxFiles, maxDepth int) ([]IndexedFile, bool) {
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
	indexed := make([]IndexedFile, len(paths))
	for i, p := range paths {
		indexed[i] = makeIndexedFile(p)
	}
	return indexed, true
}

func walkWorkspaceFiles(root string, maxFiles, maxDepth int) []IndexedFile {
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
	indexed := make([]IndexedFile, len(paths))
	for i, p := range paths {
		indexed[i] = makeIndexedFile(p)
	}
	return indexed
}

// MatchFilePaths ranks indexed workspace files by prefix, basename prefix, and substring match.
func MatchFilePaths(files []IndexedFile, query string, limit int) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" && limit > 0 && limit < len(files) {
		return selectShortestPaths(files, limit)
	}
	type scored struct {
		path string
		rank int
	}
	var hits []scored
	for _, f := range files {
		switch {
		case q == "":
			hits = append(hits, scored{path: f.Path, rank: 0})
		case strings.HasPrefix(f.Lower, q):
			hits = append(hits, scored{path: f.Path, rank: 0})
		case strings.HasPrefix(f.LowerBase, q):
			hits = append(hits, scored{path: f.Path, rank: 1})
		case strings.Contains(f.Lower, q):
			hits = append(hits, scored{path: f.Path, rank: 2})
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

func worsePath(a, b string) bool {
	if len(a) != len(b) {
		return len(a) > len(b)
	}
	return a > b
}

// selectShortestPaths returns the top limit paths ordered by (len(path), path) using a bounded
// max-heap in O(N log limit) time instead of sorting all workspace files.
func selectShortestPaths(files []IndexedFile, limit int) []string {
	h := make([]string, 0, limit)
	for _, f := range files {
		p := f.Path
		if len(h) < limit {
			h = append(h, p)
			for idx := len(h) - 1; idx > 0; {
				parent := (idx - 1) / 2
				if !worsePath(h[idx], h[parent]) {
					break
				}
				h[idx], h[parent] = h[parent], h[idx]
				idx = parent
			}
			continue
		}
		if worsePath(h[0], p) {
			h[0] = p
			for idx := 0; ; {
				left := 2*idx + 1
				if left >= limit {
					break
				}
				largest := left
				if right := left + 1; right < limit && worsePath(h[right], h[left]) {
					largest = right
				}
				if !worsePath(h[largest], h[idx]) {
					break
				}
				h[idx], h[largest] = h[largest], h[idx]
				idx = largest
			}
		}
	}
	sort.Slice(h, func(i, j int) bool {
		if len(h[i]) != len(h[j]) {
			return len(h[i]) < len(h[j])
		}
		return h[i] < h[j]
	})
	return h
}
