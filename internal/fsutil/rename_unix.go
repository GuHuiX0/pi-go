//go:build !windows

package fsutil

import "os"

// RenameWithRetry renames oldPath to newPath atomically.
func RenameWithRetry(oldPath, newPath string) error {
	return os.Rename(oldPath, newPath)
}
