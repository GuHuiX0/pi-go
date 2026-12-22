package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"pi-go/internal/fsutil"
)

// ErrConflict indicates the session file on disk was modified or deleted outside this Store.
var ErrConflict = errors.New("session changed on disk, reopen it before continuing")

// beginWrite acquires a short transaction lock (and verifies or claims the active run lease),
// ensuring stale Store views never append to or overwrite a log modified elsewhere.
func (s *Store) beginWrite() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(s.filePath), 0o700); err != nil {
		return nil, err
	}
	release := func() {}
	if !s.leased {
		var err error
		release, err = fsutil.Lock(s.filePath+".run", false)
		if err != nil {
			return nil, fmt.Errorf("session in use: %w", err)
		}
	}
	remove, err := fsutil.Lock(s.filePath+".lock", true)
	if err != nil {
		release()
		return nil, err
	}
	unlock := func() {
		remove()
		release()
	}

	now, err := os.Stat(s.filePath)
	if s.disk == nil && errors.Is(err, os.ErrNotExist) {
		return unlock, nil
	}
	if err == nil && s.disk != nil && os.SameFile(now, s.disk) && now.Size() == s.disk.Size() && now.ModTime().Equal(s.disk.ModTime()) {
		return unlock, nil
	}
	unlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return nil, ErrConflict
}

func (s *Store) refreshDisk() error {
	var err error
	s.disk, err = os.Stat(s.filePath)
	return err
}

func encodeLine(src, dst string, e Entry) ([]byte, error) {
	b, err := marshalEntryForDisk(src, dst, e)
	if err != nil {
		return nil, err
	}
	if len(b) >= maxJSONLLineBytes {
		return nil, fmt.Errorf("session record exceeds %d bytes", maxJSONLLineBytes)
	}
	return append(b, '\n'), nil
}

// truncateFile opens path without O_APPEND because Windows maps O_APPEND to
// FILE_APPEND_DATA without FILE_WRITE_DATA, causing Truncate to fail with Access is denied.
func truncateFile(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(f.Truncate(size), f.Sync(), f.Close())
}

func repairTail(path string, offset int64, terminate bool) error {
	if !terminate {
		return truncateFile(path, offset)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString("\n")
	return errors.Join(werr, f.Sync(), f.Close())
}

func (s *Store) persistLocked(e Entry) error {
	unlock, err := s.beginWrite()
	if err != nil {
		return err
	}
	defer unlock()

	if !s.headerSaved {
		if err := writeSessionFile(s.filePath, s.filePath, s.headerEntryLocked(), []Entry{e}); err != nil {
			return err
		}
		s.headerSaved = true
		return s.refreshDisk()
	}

	b, err := encodeLine(s.filePath, s.filePath, e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.filePath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		if rollbackErr := truncateFile(s.filePath, s.disk.Size()); rollbackErr != nil {
			err = errors.Join(err, rollbackErr)
		}
		return errors.Join(err, closeErr)
	}
	if closeErr != nil {
		return closeErr
	}
	return s.refreshDisk()
}

// Open loads an existing JSONL session file, repairing only an incomplete trailing line
// (backing up its bytes to a sibling .partial-* file) while rejecting interior corruption.
func Open(path string) (*Store, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	unlock, err := fsutil.Lock(path+".lock", true)
	if err != nil {
		return nil, err
	}
	defer unlock()

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	s := &Store{filePath: path, headerSaved: true, lastCompactionIdx: -1}
	reader := bufio.NewReaderSize(f, 64<<10)
	var offset int64
	for {
		var line []byte
		for {
			frag, readErr := reader.ReadSlice('\n')
			if len(line)+len(frag) > maxJSONLLineBytes {
				return nil, fmt.Errorf("%s at byte %d: record too large", path, offset)
			}
			line = append(line, frag...)
			if readErr == bufio.ErrBufferFull {
				continue
			}
			err = readErr
			break
		}
		if err != nil && err != io.EOF {
			return nil, err
		}
		if len(line) == 0 {
			break
		}
		if len(bytes.TrimSpace(line)) == 0 {
			if err == io.EOF {
				if line[len(line)-1] != '\n' {
					_ = f.Close()
					closed = true
					if rerr := repairTail(path, offset, false); rerr != nil {
						return nil, rerr
					}
				}
				break
			}
			offset += int64(len(line))
			continue
		}

		var e Entry
		decodeErr := json.Unmarshal(line, &e)
		if decodeErr != nil && (err != io.EOF || offset == 0 || json.Valid(line)) {
			return nil, fmt.Errorf("%s at byte %d: %w", path, offset, decodeErr)
		}
		if err == io.EOF {
			_ = f.Close()
			closed = true
			if decodeErr != nil {
				backup := path + ".partial-" + NewID()
				if werr := fsutil.AtomicWriteFile(backup, line, 0o600); werr != nil {
					return nil, werr
				}
				if rerr := repairTail(path, offset, false); rerr != nil {
					return nil, rerr
				}
				s.recovery = "Recovered incomplete session tail. Saved original bytes to " + backup
				fmt.Fprintln(os.Stderr, s.recovery)
				break
			}
			if len(line) >= maxJSONLLineBytes {
				return nil, errors.New("record too large to terminate")
			}
			if rerr := repairTail(path, offset, true); rerr != nil {
				return nil, rerr
			}
		}

		if e.ID == "" || (offset == 0) != (e.Type == EntryHeader) {
			return nil, fmt.Errorf("invalid session header or entry at byte %d", offset)
		}
		switch e.Type {
		case EntryHeader:
			s.id, s.cwd, s.parentID, s.branchFromID, s.createdAt = e.ID, e.CWD, e.ParentID, e.BranchFromID, e.Timestamp
		case EntryContent, EntryConfig, EntryCompaction, EntryBash, EntryLeaf:
			if err := s.tree.replay(e); err != nil {
				return nil, fmt.Errorf("%s at byte %d: %w", path, offset, err)
			}
		default:
			return nil, fmt.Errorf("unsupported record at byte %d", offset)
		}
		offset += int64(len(line))
		if err == io.EOF {
			break
		}
	}
	if !closed {
		closed = true
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	if s.id == "" {
		return nil, errors.New("missing session header")
	}
	s.rebuildPathLocked()
	return s, s.refreshDisk()
}

// RecoveryNotice describes any torn trailing record repaired when this session was opened.
func (s *Store) RecoveryNotice() string { return s.recovery }

// BeginRun acquires an exclusive run lease on the session file so another runtime
// cannot mutate or delete the log mid-run.
func (s *Store) BeginRun() (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.filePath == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(s.filePath), 0o700); err != nil {
		return nil, err
	}
	release, err := fsutil.Lock(s.filePath+".run", false)
	if err != nil {
		return nil, fmt.Errorf("session is already active or unavailable: %w", err)
	}
	s.leased = true
	done := func() {
		s.leased = false
		release()
	}
	unlock, err := s.beginWrite()
	if err != nil {
		done()
		return nil, err
	}
	unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		done()
	}, nil
}
