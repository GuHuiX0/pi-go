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
	metaFileName  = "meta.json"
	maxTitleRunes = 120
)

// SessionMeta stores mutable UI metadata (custom title, pinned state) outside append-only
// JSONL transcripts so renaming or pinning never rewrites session logs or alters ModTime.
type SessionMeta struct {
	Title  string `json:"title,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
}

var metaMu sync.Mutex

func loadMetaFile(dir string) map[string]SessionMeta {
	path := filepath.Join(dir, metaFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return make(map[string]SessionMeta)
	}
	out := make(map[string]SessionMeta)
	if err := json.Unmarshal(data, &out); err != nil {
		return make(map[string]SessionMeta)
	}
	return out
}

func saveMetaFile(dir string, meta map[string]SessionMeta) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, metaFileName)
	encoded, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return fsutil.AtomicWrite(path, 0o600, ".pi-meta-*", func(w io.Writer) error {
		_, werr := w.Write(encoded)
		return werr
	})
}

// GetSessionMeta returns saved title/pinned metadata for sessionID.
func GetSessionMeta(cwd, sessionDir, sessionID string) SessionMeta {
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return SessionMeta{}
	}
	metaMu.Lock()
	defer metaMu.Unlock()
	return loadMetaFile(dir)[sessionID]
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

	metaMu.Lock()
	defer metaMu.Unlock()

	all := loadMetaFile(dir)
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
	if err := saveMetaFile(dir, all); err != nil {
		return SessionMeta{}, err
	}
	return cur, nil
}

// DeleteSession deletes a persisted session's JSONL file and removes its meta.json entry.
// Shared content-addressed blob files are preserved so sibling/forked sessions remain intact.
func DeleteSession(cwd, sessionDir, ref string) (string, error) {
	path, err := FindSession(cwd, sessionDir, ref)
	if err != nil {
		return "", err
	}

	// Determine the session's canonical ID before removing the file.
	info, statErr := os.Stat(path)
	var sessID string
	if statErr == nil {
		sessID = getCachedSummary(path, info.Size(), info.ModTime()).ID
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("delete session file: %w", err)
	}

	summaryCacheMu.Lock()
	delete(summaryCache, path)
	summaryCacheMu.Unlock()

	if dir, derr := ResolveSessionDir(cwd, sessionDir); derr == nil && sessID != "" {
		metaMu.Lock()
		all := loadMetaFile(dir)
		if _, exists := all[sessID]; exists {
			delete(all, sessID)
			_ = saveMetaFile(dir, all)
		}
		metaMu.Unlock()
	}
	return sessID, nil
}
