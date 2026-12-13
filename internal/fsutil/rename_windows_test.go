//go:build windows

package fsutil

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRenameWithRetryRecoversTransientSharingViolation(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.tmp")
	dst := filepath.Join(dir, "dst.txt")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	origRename := osRename
	origDelays := renameRetryDelays
	defer func() {
		osRename = origRename
		renameRetryDelays = origDelays
	}()

	renameRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	attempts := 0
	osRename = func(oldPath, newPath string) error {
		attempts++
		if attempts <= 2 {
			return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: errSharingViolation}
		}
		return origRename(oldPath, newPath)
	}

	if err := RenameWithRetry(src, dst); err != nil {
		t.Fatalf("RenameWithRetry failed: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("expected dst content 'new', got %q", string(got))
	}
}
