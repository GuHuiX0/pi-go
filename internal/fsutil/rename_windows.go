//go:build windows

package fsutil

import (
	"errors"
	"os"
	"syscall"
	"time"
)

const (
	errSharingViolation syscall.Errno = 32
	errLockViolation    syscall.Errno = 33
)

var (
	osRename          = os.Rename
	renameRetryDelays = []time.Duration{
		10 * time.Millisecond,
		20 * time.Millisecond,
		40 * time.Millisecond,
		80 * time.Millisecond,
		160 * time.Millisecond,
	}
)

func isTransientRenameError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno == syscall.ERROR_ACCESS_DENIED ||
			errno == errSharingViolation ||
			errno == errLockViolation
	}
	return false
}

// RenameWithRetry retries transient Windows sharing/access errors (e.g. Defender, git, gopls)
// when atomically replacing an existing file.
func RenameWithRetry(oldPath, newPath string) error {
	err := osRename(oldPath, newPath)
	for _, delay := range renameRetryDelays {
		if !isTransientRenameError(err) {
			return err
		}
		time.Sleep(delay)
		err = osRename(oldPath, newPath)
	}
	return err
}
