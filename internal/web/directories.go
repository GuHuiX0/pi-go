package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Resolve against the requesting session, never the process's working directory.
func resolveDirectory(base, path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[min(2, len(path)):])
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s does not exist", abs)
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", abs)
	}
	return abs, nil
}

func (s *Server) handleDirectories(w http.ResponseWriter, r *http.Request) {
	path, err := resolveDirectory(s.rt.CWD(), r.URL.Query().Get("path"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	names := make([]string, 0)
	for _, entry := range entries {
		if r.Context().Err() != nil {
			return
		}
		isDir := entry.IsDir()
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Stat(filepath.Join(path, entry.Name()))
			isDir = err == nil && target.IsDir()
		}
		if isDir {
			names = append(names, entry.Name())
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":        filepath.ToSlash(path),
		"parent":      filepath.ToSlash(filepath.Dir(path)),
		"directories": names,
	})
}
