package fsutil

import "os"

// Lock acquires an exclusive advisory OS lock on a stable sidecar file.
// Never unlink the sidecar while other processes may still open its original inode.
func Lock(path string, wait bool) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err = lockFile(f, wait); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
