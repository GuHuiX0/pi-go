//go:build !windows

package tool

import "os"

func renameWithRetry(oldPath, newPath string) error {
	return os.Rename(oldPath, newPath)
}
