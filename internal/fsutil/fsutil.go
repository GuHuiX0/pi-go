package fsutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ResolvePath resolves a user- or model-supplied path relative to cwd, expanding ~ and stripping leading @.
func ResolvePath(cwd, raw string) string {
	p := strings.TrimSpace(raw)
	p = strings.TrimPrefix(p, "@")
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

// FormatSize formats a byte count concisely as B, KB, or MB.
func FormatSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	}
}

// ResolveWriteTarget follows symlinks (including dangling symlink chains) so atomic writes
// update the symlink target rather than replacing the symlink itself with a regular file.
func ResolveWriteTarget(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	cur := path
	for i := 0; i < 40; i++ {
		li, lerr := os.Lstat(cur)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return cur, nil
			}
			return "", lerr
		}
		if li.Mode()&os.ModeSymlink == 0 {
			return cur, nil
		}
		target, rerr := os.Readlink(cur)
		if rerr != nil {
			return "", rerr
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cur), target)
		}
		cur = filepath.Clean(target)
	}
	return "", fmt.Errorf("too many symlink hops resolving %s", path)
}

// AtomicWrite streams content produced by writeFn into a temp file beside the resolved target,
// applies perm, fsyncs, and atomically replaces the target using RenameWithRetry.
func AtomicWrite(path string, perm os.FileMode, tempPattern string, writeFn func(io.Writer) error) error {
	targetPath, err := ResolveWriteTarget(path)
	if err != nil {
		return err
	}
	if tempPattern == "" {
		tempPattern = ".pi-tmp-*"
	}
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := writeFn(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := RenameWithRetry(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// AtomicWriteFile writes data atomically to path, preserving symlinks and retrying transient Windows renames.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	return AtomicWrite(path, perm, ".pi-tmp-*", func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}
