package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"pi-go/internal/fsutil"
)

const (
	metaFileName        = "meta.json"
	maxTitleRunes       = 120
	maxMetaCacheEntries = 64
)

// SessionMeta stores mutable UI metadata (custom title, pinned state) outside append-only
// JSONL transcripts so renaming or pinning never rewrites session logs or alters ModTime.
type SessionMeta struct {
	Title  string `json:"title,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
}

type cachedMetaFile struct {
	size        int64
	modTimeNano int64
	data        map[string]SessionMeta
}

var (
	metaWriteMu    sync.Mutex
	metaCacheMu    sync.RWMutex
	metaCache      = make(map[string]cachedMetaFile)
	metaCacheOrder []string
)

func putMetaCacheLocked(dir string, entry cachedMetaFile) {
	if _, exists := metaCache[dir]; !exists {
		for len(metaCache) >= maxMetaCacheEntries && len(metaCacheOrder) > 0 {
			oldest := metaCacheOrder[0]
			metaCacheOrder = metaCacheOrder[1:]
			if _, ok := metaCache[oldest]; ok {
				delete(metaCache, oldest)
				break
			}
		}
		if len(metaCache) >= maxMetaCacheEntries {
			clear(metaCache)
			metaCacheOrder = nil
		}
		metaCacheOrder = append(metaCacheOrder, dir)
	}
	metaCache[dir] = entry
}

func cloneMetaMap(src map[string]SessionMeta) map[string]SessionMeta {
	dst := make(map[string]SessionMeta, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// loadMetaFileCached returns a read-only map of session metadata for dir, caching parsed
// meta.json contents by (dir, size, modTime) so frequent reads never re-read or re-unmarshal disk.
// Callers must NOT mutate the returned map.
func loadMetaFileCached(dir string) map[string]SessionMeta {
	path := filepath.Join(dir, metaFileName)
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			metaCacheMu.Lock()
			delete(metaCache, dir)
			metaCacheMu.Unlock()
		}
		return nil
	}

	size := info.Size()
	modNano := info.ModTime().UnixNano()

	metaCacheMu.RLock()
	if hit, ok := metaCache[dir]; ok && hit.size == size && hit.modTimeNano == modNano {
		data := hit.data
		metaCacheMu.RUnlock()
		return data
	}
	metaCacheMu.RUnlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	parsed := make(map[string]SessionMeta)
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}

	metaCacheMu.Lock()
	putMetaCacheLocked(dir, cachedMetaFile{
		size:        size,
		modTimeNano: modNano,
		data:        parsed,
	})
	metaCacheMu.Unlock()
	return parsed
}

func saveMetaFileLocked(dir string, meta map[string]SessionMeta) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, metaFileName)
	encoded, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if err := fsutil.AtomicWrite(path, 0o600, ".pi-meta-*", func(w io.Writer) error {
		_, werr := w.Write(encoded)
		return werr
	}); err != nil {
		return err
	}

	if info, serr := os.Stat(path); serr == nil {
		snapshot := cloneMetaMap(meta)
		metaCacheMu.Lock()
		putMetaCacheLocked(dir, cachedMetaFile{
			size:        info.Size(),
			modTimeNano: info.ModTime().UnixNano(),
			data:        snapshot,
		})
		metaCacheMu.Unlock()
	} else {
		metaCacheMu.Lock()
		delete(metaCache, dir)
		metaCacheMu.Unlock()
	}
	return nil
}

// GetSessionMeta returns saved title/pinned metadata for sessionID.
func GetSessionMeta(cwd, sessionDir, sessionID string) SessionMeta {
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return SessionMeta{}
	}
	return loadMetaFileCached(dir)[sessionID]
}

// UpdateSessionMeta updates title and/or pinned state for sessionID in meta.json.
// Nil pointer arguments leave the corresponding field unchanged.
func UpdateSessionMeta(cwd, sessionDir, sessionID string, title *string, pinned *bool) (SessionMeta, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return SessionMeta{}, errors.New("session ID is required")
	}
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return SessionMeta{}, err
	}

	all, unlock, err := editMeta(dir)
	if err != nil {
		return SessionMeta{}, err
	}
	defer unlock()
	cur := all[sessionID]
	if title != nil {
		clean := strings.Join(strings.Fields(strings.TrimSpace(*title)), " ")
		if runes := []rune(clean); len(runes) > maxTitleRunes {
			clean = string(runes[:maxTitleRunes])
		}
		cur.Title = clean
	}
	if pinned != nil {
		cur.Pinned = *pinned
	}

	if cur.Title == "" && !cur.Pinned {
		delete(all, sessionID)
	} else {
		all[sessionID] = cur
	}
	if err := saveMetaFileLocked(dir, all); err != nil {
		return SessionMeta{}, err
	}
	return cur, nil
}

// editMeta loads the authoritative meta.json under both the process mutex and cross-process file lock.
func editMeta(dir string) (map[string]SessionMeta, func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	metaWriteMu.Lock()
	release, err := fsutil.Lock(filepath.Join(dir, "meta.lock"), true)
	if err != nil {
		metaWriteMu.Unlock()
		return nil, nil, err
	}
	unlock := func() {
		release()
		metaWriteMu.Unlock()
	}
	data, err := os.ReadFile(filepath.Join(dir, metaFileName))
	m := make(map[string]SessionMeta)
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		unlock()
		return nil, nil, err
	}
	if m == nil {
		m = make(map[string]SessionMeta)
	}
	return m, unlock, nil
}

// DeleteSession deletes a persisted session's JSONL file and removes its meta.json entry.
// Shared content-addressed blob files are preserved so sibling/forked sessions remain intact.
func DeleteSession(cwd, sessionDir, ref string) (string, error) {
	path, err := FindSession(cwd, sessionDir, ref)
	if err != nil {
		return "", err
	}
	if resolved, rerr := filepath.EvalSymlinks(path); rerr == nil {
		path = resolved
	}

	release, err := fsutil.Lock(path+".run", false)
	if err != nil {
		return "", fmt.Errorf("session in use: %w", err)
	}
	defer release()
	unlock, err := fsutil.Lock(path+".lock", true)
	if err != nil {
		return "", err
	}
	defer unlock()

	// Determine the session's canonical ID before removing the file.
	info, statErr := os.Stat(path)
	var sessID string
	if statErr == nil {
		sessID = getCachedSummary(path, info.Size(), info.ModTime()).ID
	}
	if sessID == "" || sessID != ref {
		return "", errors.New("delete requires the exact session ID")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("delete session file: %w", err)
	}

	summaryCacheMu.Lock()
	delete(summaryCache, path)
	summaryCacheMu.Unlock()

	if dir, derr := ResolveSessionDir(cwd, sessionDir); derr == nil && sessID != "" {
		all, done, err := editMeta(dir)
		if err != nil {
			return sessID, err
		}
		defer done()
		if _, exists := all[sessID]; exists {
			delete(all, sessID)
			if err := saveMetaFileLocked(dir, all); err != nil {
				return sessID, err
			}
		}
	}
	return sessID, nil
}
