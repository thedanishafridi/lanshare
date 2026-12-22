//go:build windows

package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const (
	defaultLockPollInterval = 15 * time.Millisecond
	defaultSharingRetries   = 12
	defaultSharingDelay     = 20 * time.Millisecond
	// maxAccessDeniedAttempts bounds retries of ERROR_ACCESS_DENIED. Windows reports it
	// briefly while an antivirus scanner or a pending delete holds a file, but it is also
	// the answer for a real permission problem, which retrying 12 times only delays.
	maxAccessDeniedAttempts = 3
)

var (
	// ErrLockContended is returned when a dedicated .lock file cannot be acquired before ctx expires.
	ErrLockContended = errors.New("lock file contended")
)

// LocksDirName is the directory under the data dir that holds every per-file lock file.
const LocksDirName = ".locks"

// LockPathFor returns the dedicated .lock file path for targetPath.
// LANShare ALWAYS locks a dedicated .lock file, never the .part or target data file itself.
// targetPath sits in a staging directory (downloads/ or outbox/), or in a folder below it when
// it came with one, and its lock file lives in the <data-dir>/.locks directory under a name
// hashed from the target path, so lock files never appear next to the user's files. That is the
// nearest .locks above the target; without one, it goes beside the target's own directory.
// A path that already ends in .lock is returned unchanged.
func LockPathFor(targetPath string) string {
	cleaned := filepath.Clean(targetPath)
	if strings.HasSuffix(strings.ToLower(cleaned), ".lock") {
		return cleaned
	}
	sum := sha256.Sum256([]byte(strings.ToLower(cleaned)))
	name := hex.EncodeToString(sum[:16]) + ".lock"
	base := filepath.Dir(filepath.Dir(cleaned))
	for dir := base; ; {
		locksDir := filepath.Join(dir, LocksDirName)
		if info, err := os.Stat(locksDir); err == nil && info.IsDir() {
			return filepath.Join(locksDir, name)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return filepath.Join(base, LocksDirName, name)
		}
		dir = parent
	}
}

// FileLock holds an active OS-level LockFileEx lock on a dedicated .lock file.
type FileLock struct {
	path   string
	file   *os.File
	handle windows.Handle
	mu     sync.Mutex
	closed bool
}

// Path returns the path of the dedicated .lock file held by this lock.
func (l *FileLock) Path() string {
	return l.path
}

// AcquireFileLock opens or creates the dedicated .lock file at lockPath and acquires
// an OS-level LockFileEx lock (exclusive when exclusive=true, shared when false).
// It retries briefly on contention until acquired or ctx is cancelled/expired.
func AcquireFileLock(ctx context.Context, lockPath string, exclusive bool) (*FileLock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lockPath = LockPathFor(lockPath)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("create lock parent dir for %q: %w", lockPath, err)
	}

	var f *os.File
	err := RetrySharingViolation(ctx, func() error {
		var openErr error
		f, openErr = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
		return openErr
	})
	if err != nil {
		return nil, fmt.Errorf("open lock file %q: %w", lockPath, err)
	}

	handle := windows.Handle(f.Fd())
	var flags uint32 = windows.LOCKFILE_FAIL_IMMEDIATELY
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}

	var ol windows.Overlapped
	for {
		lockErr := windows.LockFileEx(handle, flags, 0, 1, 0, &ol)
		if lockErr == nil {
			return &FileLock{
				path:   lockPath,
				file:   f,
				handle: handle,
			}, nil
		}
		if !isLockContentionError(lockErr) {
			_ = f.Close()
			return nil, fmt.Errorf("LockFileEx(%q): %w", lockPath, lockErr)
		}

		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("%w (%q): %w", ErrLockContended, lockPath, ctx.Err())
		case <-time.After(defaultLockPollInterval):
		}
	}
}

// Unlock releases the Windows LockFileEx lock via UnlockFileEx and closes the lock file handle.
func (l *FileLock) Unlock() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true

	var ol windows.Overlapped
	unlockErr := windows.UnlockFileEx(l.handle, 0, 1, 0, &ol)
	closeErr := l.file.Close()
	if unlockErr != nil {
		return fmt.Errorf("UnlockFileEx(%q): %w", l.path, unlockErr)
	}
	return closeErr
}

// RetrySharingViolation retries fn on transient Windows sharing/lock violations
// (such as antivirus scanners or brief handle teardown during os.Rename/os.Remove).
func RetrySharingViolation(ctx context.Context, fn func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt < defaultSharingRetries; attempt++ {
		lastErr = fn()
		if lastErr == nil {
			return nil
		}
		if !isWindowsSharingError(lastErr) {
			return lastErr
		}
		if isAccessDeniedOnly(lastErr) && attempt+1 >= maxAccessDeniedAttempts {
			return lastErr
		}
		delay := defaultSharingDelay * time.Duration(attempt+1)
		if delay > 150*time.Millisecond {
			delay = 150 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return lastErr
		case <-time.After(delay):
		}
	}
	return lastErr
}

func isLockContentionError(err error) bool {
	return errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_IO_PENDING)
}

// isAccessDeniedOnly reports an ACCESS_DENIED that is not also a sharing or lock violation.
func isAccessDeniedOnly(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) &&
		!errors.Is(err, windows.ERROR_SHARING_VIOLATION) &&
		!errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func isWindowsSharingError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
