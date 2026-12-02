// Package jsonl appends records to a size-capped, line-delimited JSON log and
// reads them back.
//
// Broker receipts and prompt-atom selections use it to retain measurements
// across sessions and processes.
package jsonl

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"codenerd/internal/atomicfile"
	"codenerd/internal/filelock"
)

// DefaultMaxBytes caps a live log before rotation.
const DefaultMaxBytes int64 = 20 << 20 // 20 MiB

// Appender writes JSON records one per line.
//
// Appends and rotations serialize across cooperating writers through a
// persistent lock file. The data file is opened inside that lock and closed
// before release, so no writer remains attached to a retired generation.
// Writes do not fsync: this is measurement data and a power loss may still
// remove recent records.
type Appender struct {
	mu       sync.Mutex
	path     string
	absolute string
	closed   bool
	maxBytes int64

	// firstErr and errCount are recorded rather than returned because the
	// callers write from paths that cannot fail. An operator needs to be able
	// to tell "no data because nothing happened" from "no data because the
	// writer has been broken since boot".
	firstErr error
	errCount int
	// dropped counts rotated generations this appender overwrote: records the
	// log once held that no reader can recover. Only one generation is kept.
	dropped int
}

// Open creates or opens a log at path, creating parent directories.
func Open(path string) (*Appender, error) {
	if path == "" {
		return nil, errors.New("jsonl: path is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("jsonl: resolve %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
		return nil, fmt.Errorf("jsonl: create dir: %w", err)
	}

	lock, err := filelock.Acquire(absolute + ".lock")
	if err != nil {
		return nil, fmt.Errorf("jsonl: lock %s: %w", path, err)
	}
	f, err := openAppend(absolute)
	if err == nil {
		err = f.Close()
	}
	if err = errors.Join(err, lock.Release()); err != nil {
		return nil, fmt.Errorf("jsonl: open %s: %w", path, err)
	}
	return &Appender{path: path, absolute: absolute, maxBytes: DefaultMaxBytes}, nil
}

// SetMaxBytes overrides the rotation threshold. A non-positive value restores
// the default rather than disabling rotation: an unbounded log in a long agent
// session is the failure the cap exists to prevent.
func (a *Appender) SetMaxBytes(n int64) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if n <= 0 {
		n = DefaultMaxBytes
	}
	a.maxBytes = n
}

// Append marshals v and writes it as one line.
func (a *Appender) Append(v any) {
	if a == nil {
		return
	}
	line, err := json.Marshal(v)
	if err != nil {
		a.noteErr(err)
		return
	}
	line = append(line, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.closed {
		return
	}
	if err := a.appendLocked(line); err != nil {
		a.recordErrLocked(err)
	}
}

func openAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
}

func (a *Appender) appendLocked(line []byte) (err error) {
	lock, err := filelock.Acquire(a.absolute + ".lock")
	if err != nil {
		return fmt.Errorf("jsonl: lock: %w", err)
	}
	defer func() { err = errors.Join(err, lock.Release()) }()

	f, err := openAppend(a.absolute)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
	}()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if size > 0 {
		// Keep an oversized record whole in an empty generation. Rotating
		// an empty file would overwrite a recoverable backup for no reason.
		remaining := a.maxBytes - size
		rotate := int64(len(line)) > remaining
		if !rotate {
			var last [1]byte
			if _, err := f.ReadAt(last[:], size-1); err != nil {
				return err
			}
			if last[0] != '\n' {
				rotate = int64(len(line)) == remaining
				if !rotate {
					// Delimit an interrupted previous record and append the
					// next one in the same write.
					line = append([]byte{'\n'}, line...)
				}
			}
		}
		if rotate {
			err := f.Close()
			f = nil
			if err != nil {
				return err
			}
			if err := a.rotateLocked(); err != nil {
				return err
			}
			f, err = openAppend(a.absolute)
			if err != nil {
				return err
			}
		}
	}
	_, err = f.Write(line)
	return err
}

// rotateLocked replaces an old backup only while the shared log lock is held.
func (a *Appender) rotateLocked() error {
	backup := a.absolute + ".1"
	_, statErr := os.Stat(backup)
	if err := atomicfile.Replace(a.absolute, backup); err != nil {
		return err
	}
	if statErr == nil {
		a.dropped++
	}
	return nil
}

func (a *Appender) noteErr(err error) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recordErrLocked(err)
}

func (a *Appender) recordErrLocked(err error) {
	if a.firstErr == nil {
		a.firstErr = err
	}
	a.errCount++
}

// Failures returns how many writes have failed and the first failure.
//
// Reported rather than returned from Append because the callers write from
// paths that cannot fail. An operator needs to be able to tell "no data because
// nothing happened" from "no data because the writer has been broken since
// boot", and that distinction has nowhere else to live.
func (a *Appender) Failures() (count int, first error) {
	if a == nil {
		return 0, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.errCount, a.firstErr
}

// Dropped is how many rotated generations this appender has overwritten. A
// reader that needs every record (a cost export) must treat a non-zero count
// as an incomplete log, since a record older than the kept generation is gone.
func (a *Appender) Dropped() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dropped
}

// Path returns the live log path.
func (a *Appender) Path() string {
	if a == nil {
		return ""
	}
	return a.path
}

// Close prevents future appends. Safe to call more than once.
func (a *Appender) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	return nil
}

// Read decodes the valid lines from both retained generations, oldest first.
// The second return counts generations with a malformed record. Valid lines
// after a damaged one still stand. A complete final JSON value without a
// newline is accepted for logs written by earlier versions.
func Read[T any](path string) ([]T, int, error) {
	files, snapshotErr := openSnapshot(path)
	defer closeSnapshot(files)

	var out []T
	damaged := 0
	for _, file := range files {
		var bad bool
		var err error
		out, bad, err = readLines(out, io.LimitReader(file.handle, file.size))
		if bad {
			damaged++
		}
		if err != nil {
			return out, damaged, err
		}
	}
	return out, damaged, snapshotErr
}

type generation struct {
	handle *os.File
	size   int64
}

// Open the two generations and capture their lengths while writes are
// blocked. Reads can then decode outside that lock, including on Windows
// where atomicfile.Open permits replacing the files under an open reader.
func openSnapshot(path string) ([]generation, error) {
	marker := path + ".lock"
	lock, err := filelock.AcquireExisting(marker)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := checkSnapshotParents(path); err != nil {
			return nil, err
		}
	}
	files, err := snapshotFiles(path)
	if lock != nil {
		return files, errors.Join(err, lock.Release())
	}
	if err == nil {
		// Old logs may be read-only or have no sidecar. If a cooperating
		// writer started during the open, capture both again under its lock.
		if _, statErr := os.Stat(marker); statErr == nil {
			closeSnapshot(files)
			return openSnapshot(path)
		}
	}
	return files, err
}

// Windows reports a path below a file as missing. Verify the nearest
// existing ancestor before treating a missing lock/generation as an empty log.
func checkSnapshotParents(path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return &os.PathError{Op: "open", Path: path, Err: syscall.ENOTDIR}
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

func snapshotFiles(path string) ([]generation, error) {
	var files []generation
	for _, p := range []string{path + ".1", path} {
		f, err := atomicfile.Open(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return files, err
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return files, err
		}
		if !info.Mode().IsRegular() {
			_ = f.Close()
			return files, fmt.Errorf("jsonl: %s is not a regular file", p)
		}
		files = append(files, generation{handle: f, size: info.Size()})
	}
	return files, nil
}

func closeSnapshot(files []generation) {
	for _, file := range files {
		_ = file.handle.Close()
	}
}

func readLines[T any](out []T, source io.Reader) ([]T, bool, error) {
	reader := bufio.NewReaderSize(source, 64<<10)
	var partial []byte
	bad := false
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			partial = append(partial, line...)
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return out, bad, err
		}
		if len(partial) > 0 {
			line = append(partial, line...)
			partial = partial[:0]
		}
		if line = bytes.TrimSpace(line); len(line) != 0 {
			var rec T
			if json.Unmarshal(line, &rec) != nil {
				bad = true
			} else {
				out = append(out, rec)
			}
		}
		if errors.Is(err, io.EOF) {
			return out, bad, nil
		}
	}
}
