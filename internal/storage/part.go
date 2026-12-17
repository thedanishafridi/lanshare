package storage

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"lanshare/internal/security"
)

var (
	// ErrResumeMetaMismatch indicates an existing .part/.meta.json does not match incoming transfer metadata.
	ErrResumeMetaMismatch = errors.New("part resume metadata mismatch")
	// ErrInvalidOffset indicates a requested seek/resume offset is out of valid bounds.
	ErrInvalidOffset = errors.New("invalid part offset")
	// ErrHashMismatch indicates the received .part file failed SHA-256 verification.
	ErrHashMismatch = errors.New("sha256 checksum mismatch")
	// ErrSizeMismatch indicates the received .part file size does not match expected Size.
	ErrSizeMismatch = errors.New("received file size mismatch")
)

// PartMeta is persisted in <dest>.meta.json alongside <dest>.part to guard safe resume.
type PartMeta struct {
	TransferID   string `json:"transfer_id"`
	Size         int64  `json:"size"`
	ModTimeUnix  int64  `json:"mod_time_unix"`
	BytesWritten int64  `json:"bytes_written"`
}

// PartOpenOptions configures opening or resuming a staged .part file.
type PartOpenOptions struct {
	FileName       string
	TransferID     string
	Size           int64
	ModTimeUnix    int64
	Offset         int64
	MaxFileSize    int64
	ConflictPolicy security.ConflictPolicy
}

// PartStore manages .part + .meta.json staging inside a root directory (downloads/ or outbox/).
type PartStore struct {
	root string
}

// NewPartStore constructs a PartStore jailed to root (e.g. downloads/ or outbox/).
func NewPartStore(root string) *PartStore {
	return &PartStore{root: root}
}

// InspectResume checks whether a valid resumable .part + .meta.json exists for (fileName, transferID, size, modTimeUnix)
// and returns the safe resume offset (BytesWritten), or 0 if no .part exists yet.
// Returns ErrResumeMetaMismatch if an existing .part/.meta.json does not match.
func (s *PartStore) InspectResume(ctx context.Context, fileName, transferID string, size, modTimeUnix int64) (int64, error) {
	safeName, err := security.SanitizeFilename(fileName)
	if err != nil {
		return 0, err
	}
	targetBase, err := security.ResolveSafeFilePath(s.root, safeName)
	if err != nil {
		return 0, err
	}
	lock, err := AcquireFileLock(ctx, LockPathFor(targetBase), false)
	if err != nil {
		return 0, err
	}
	defer lock.Unlock()

	partPath := targetBase + ".part"
	metaPath := targetBase + ".meta.json"

	partInfo, partErr := os.Stat(partPath)
	meta, metaErr := readPartMeta(metaPath)

	if os.IsNotExist(partErr) && os.IsNotExist(metaErr) {
		return 0, nil
	}
	if partErr != nil || metaErr != nil {
		return 0, fmt.Errorf("%w: incomplete part/meta sidecar state", ErrResumeMetaMismatch)
	}
	if err := validatePartMetaMatch(meta, transferID, size, modTimeUnix); err != nil {
		return 0, err
	}
	if partInfo.Size() < meta.BytesWritten {
		return 0, fmt.Errorf("%w: part file size %d < meta bytes_written %d", ErrResumeMetaMismatch, partInfo.Size(), meta.BytesWritten)
	}
	return meta.BytesWritten, nil
}

// PartWriter holds the dedicated <file>.lock and an open .part file handle for chunk writing and atomic commit.
type PartWriter struct {
	root           string
	origName       string
	targetBase     string
	partPath       string
	metaPath       string
	lock           *FileLock
	file           *os.File
	meta           PartMeta
	conflictPolicy security.ConflictPolicy
	closed         bool
}

// OpenPart acquires <file>.lock (NEVER locking the .part or target file itself),
// validates resume metadata when resuming, seeks to opts.Offset, and returns a PartWriter.
func (s *PartStore) OpenPart(ctx context.Context, opts PartOpenOptions) (*PartWriter, error) {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return nil, fmt.Errorf("create staging root %q: %w", s.root, err)
	}
	if strings.TrimSpace(opts.TransferID) == "" {
		return nil, errors.New("transfer_id must not be empty")
	}
	if err := security.ValidateFileSize(opts.Size, opts.MaxFileSize); err != nil {
		return nil, err
	}
	if opts.Offset < 0 || opts.Offset > opts.Size {
		return nil, fmt.Errorf("%w: offset %d out of range [0,%d]", ErrInvalidOffset, opts.Offset, opts.Size)
	}
	policy := opts.ConflictPolicy
	if policy == "" {
		policy = security.ConflictRename
	}
	if !policy.Valid() {
		return nil, fmt.Errorf("%w: %q", security.ErrInvalidPolicy, policy)
	}

	safeName, err := security.SanitizeFilename(opts.FileName)
	if err != nil {
		return nil, err
	}
	targetBase, err := security.ResolveSafeFilePath(s.root, safeName)
	if err != nil {
		return nil, err
	}

	// ALWAYS lock the dedicated <file>.lock sidecar, never .part or final destination.
	lock, err := AcquireFileLock(ctx, LockPathFor(targetBase), true)
	if err != nil {
		return nil, err
	}

	partPath := targetBase + ".part"
	metaPath := targetBase + ".meta.json"

	partInfo, partErr := os.Stat(partPath)
	existingMeta, metaErr := readPartMeta(metaPath)

	var meta PartMeta
	if opts.Offset > 0 {
		// Resuming: both .part and .meta.json MUST exist and match (TransferID, Size, ModTimeUnix).
		if partErr != nil || metaErr != nil {
			_ = lock.Unlock()
			return nil, fmt.Errorf("%w: cannot resume at offset %d without matching .part and .meta.json", ErrResumeMetaMismatch, opts.Offset)
		}
		if err := validatePartMetaMatch(existingMeta, opts.TransferID, opts.Size, opts.ModTimeUnix); err != nil {
			_ = lock.Unlock()
			return nil, err
		}
		if opts.Offset > partInfo.Size() || opts.Offset > existingMeta.BytesWritten {
			_ = lock.Unlock()
			return nil, fmt.Errorf("%w: offset %d exceeds written bytes (file=%d, meta=%d)", ErrInvalidOffset, opts.Offset, partInfo.Size(), existingMeta.BytesWritten)
		}
		meta = existingMeta
		meta.BytesWritten = opts.Offset
	} else {
		// Starting at offset 0: if an unrelated transfer's .part/.meta.json exists, reject mismatch.
		if metaErr == nil && existingMeta.TransferID != "" && existingMeta.TransferID != opts.TransferID {
			_ = lock.Unlock()
			return nil, fmt.Errorf("%w: existing part belongs to transfer %q, not %q", ErrResumeMetaMismatch, existingMeta.TransferID, opts.TransferID)
		}
		meta = PartMeta{
			TransferID:   opts.TransferID,
			Size:         opts.Size,
			ModTimeUnix:  opts.ModTimeUnix,
			BytesWritten: 0,
		}
	}

	openFlags := os.O_CREATE | os.O_RDWR
	if opts.Offset == 0 {
		openFlags |= os.O_TRUNC
	}
	f, err := os.OpenFile(partPath, openFlags, 0o644)
	if err != nil {
		_ = lock.Unlock()
		return nil, fmt.Errorf("open part file %q: %w", partPath, err)
	}
	if _, err := f.Seek(opts.Offset, io.SeekStart); err != nil {
		_ = f.Close()
		_ = lock.Unlock()
		return nil, fmt.Errorf("seek part file to %d: %w", opts.Offset, err)
	}
	if err := writePartMeta(ctx, metaPath, meta); err != nil {
		_ = f.Close()
		_ = lock.Unlock()
		return nil, fmt.Errorf("write initial part meta: %w", err)
	}

	return &PartWriter{
		root:           s.root,
		origName:       safeName,
		targetBase:     targetBase,
		partPath:       partPath,
		metaPath:       metaPath,
		lock:           lock,
		file:           f,
		meta:           meta,
		conflictPolicy: policy,
	}, nil
}

// PartPath returns the active .part staging file path.
func (w *PartWriter) PartPath() string { return w.partPath }

// MetaPath returns the active .meta.json sidecar path.
func (w *PartWriter) MetaPath() string { return w.metaPath }

// LockPath returns the dedicated .lock file path held by this writer.
func (w *PartWriter) LockPath() string { return w.lock.Path() }

// Meta returns a snapshot of the current PartMeta.
func (w *PartWriter) Meta() PartMeta { return w.meta }

// WriteChunk seeks to offset, writes data into the .part file, and persists updated BytesWritten to .meta.json.
func (w *PartWriter) WriteChunk(ctx context.Context, offset int64, data []byte) error {
	if w.closed {
		return errors.New("part writer is closed")
	}
	if offset < 0 || offset+int64(len(data)) > w.meta.Size {
		return fmt.Errorf("%w: chunk [%d..%d] exceeds declared size %d", ErrInvalidOffset, offset, offset+int64(len(data)), w.meta.Size)
	}
	if _, err := w.file.Seek(offset, io.SeekStart); err != nil {
		return fmt.Errorf("seek part to %d: %w", offset, err)
	}
	if len(data) > 0 {
		n, err := w.file.Write(data)
		if err != nil {
			return fmt.Errorf("write part chunk: %w", err)
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
	}
	if end := offset + int64(len(data)); end > w.meta.BytesWritten {
		w.meta.BytesWritten = end
	}
	return writePartMeta(ctx, w.metaPath, w.meta)
}

// VerifySHA256 computes the SHA-256 digest of the entire .part file from offset 0.
func (w *PartWriter) VerifySHA256(expectedSHA256 string) (string, error) {
	if w.closed {
		return "", errors.New("part writer is closed")
	}
	if _, err := w.file.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("seek part for hash: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(h, w.file)
	if err != nil {
		return "", fmt.Errorf("hash part file: %w", err)
	}
	if n != w.meta.Size {
		return "", fmt.Errorf("%w: got %d bytes, expected %d", ErrSizeMismatch, n, w.meta.Size)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if expectedSHA256 != "" {
		want := strings.ToLower(strings.TrimSpace(expectedSHA256))
		if subtle.ConstantTimeCompare([]byte(actual), []byte(want)) != 1 {
			return actual, fmt.Errorf("%w: expected %s, got %s", ErrHashMismatch, want, actual)
		}
	}
	return actual, nil
}

// Commit verifies size and SHA-256, calls f.Sync(), closes the .part handle BEFORE
// os.Rename, retries brief Windows sharing violations on rename/remove, cleans up
// .meta.json, and releases the dedicated .lock file.
func (w *PartWriter) Commit(ctx context.Context, expectedSHA256 string) (finalPath string, actualSHA256 string, err error) {
	if w.closed {
		return "", "", errors.New("part writer already closed")
	}

	actualSHA256, err = w.VerifySHA256(expectedSHA256)
	if err != nil {
		return "", actualSHA256, err
	}

	// Mandatory fsync (FlushFileBuffers on Windows) before closing & renaming.
	if err := w.file.Sync(); err != nil {
		return "", actualSHA256, fmt.Errorf("fsync part file: %w", err)
	}

	// Close the .part file handle strictly BEFORE os.Rename on Windows.
	if err := w.file.Close(); err != nil {
		w.closed = true
		_ = w.lock.Unlock()
		return "", actualSHA256, fmt.Errorf("close part file before rename: %w", err)
	}
	w.closed = true

	defer func() {
		_ = w.lock.Unlock()
	}()

	destPath, err := security.ResolveConflictPath(w.root, w.origName, w.conflictPolicy)
	if err != nil {
		return "", actualSHA256, err
	}

	// On Windows, os.Rename onto an existing file fails unless removed first when policy == overwrite.
	if w.conflictPolicy == security.ConflictOverwrite {
		if _, statErr := os.Stat(destPath); statErr == nil {
			if rmErr := RetrySharingViolation(ctx, func() error {
				return os.Remove(destPath)
			}); rmErr != nil && !os.IsNotExist(rmErr) {
				return "", actualSHA256, fmt.Errorf("remove existing destination for overwrite: %w", rmErr)
			}
		}
	}

	if err := RetrySharingViolation(ctx, func() error {
		return os.Rename(w.partPath, destPath)
	}); err != nil {
		return "", actualSHA256, fmt.Errorf("atomic rename %q -> %q: %w", w.partPath, destPath, err)
	}

	_ = RetrySharingViolation(ctx, func() error {
		rmErr := os.Remove(w.metaPath)
		if os.IsNotExist(rmErr) {
			return nil
		}
		return rmErr
	})

	return destPath, actualSHA256, nil
}

// Abort closes the .part handle and unlocks <file>.lock.
// If removePart is true (e.g. checksum failure or cancel), both .part and .meta.json
// are deleted with brief sharing-violation retries; if false (e.g. transient disconnect),
// .part and .meta.json are preserved on disk for safe resume after f.Sync().
func (w *PartWriter) Abort(ctx context.Context, removePart bool) error {
	if w.closed {
		return nil
	}
	w.closed = true

	if !removePart {
		_ = w.file.Sync()
	}
	closeErr := w.file.Close()

	if removePart {
		_ = RetrySharingViolation(ctx, func() error {
			err := os.Remove(w.partPath)
			if os.IsNotExist(err) {
				return nil
			}
			return err
		})
		_ = RetrySharingViolation(ctx, func() error {
			err := os.Remove(w.metaPath)
			if os.IsNotExist(err) {
				return nil
			}
			return err
		})
	}

	unlockErr := w.lock.Unlock()
	if closeErr != nil {
		return closeErr
	}
	return unlockErr
}

func validatePartMetaMatch(meta PartMeta, transferID string, size, modTimeUnix int64) error {
	if meta.TransferID != transferID {
		return fmt.Errorf("%w: transfer_id %q != %q", ErrResumeMetaMismatch, meta.TransferID, transferID)
	}
	if meta.Size != size {
		return fmt.Errorf("%w: size %d != %d", ErrResumeMetaMismatch, meta.Size, size)
	}
	if meta.ModTimeUnix != modTimeUnix {
		return fmt.Errorf("%w: mod_time_unix %d != %d", ErrResumeMetaMismatch, meta.ModTimeUnix, modTimeUnix)
	}
	return nil
}

func readPartMeta(metaPath string) (PartMeta, error) {
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return PartMeta{}, err
	}
	var m PartMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return PartMeta{}, fmt.Errorf("%w: corrupt meta json: %v", ErrResumeMetaMismatch, err)
	}
	return m, nil
}

func writePartMeta(ctx context.Context, metaPath string, meta PartMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmpPath := metaPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return RetrySharingViolation(ctx, func() error {
		if _, statErr := os.Stat(metaPath); statErr == nil {
			_ = os.Remove(metaPath)
		}
		return os.Rename(tmpPath, metaPath)
	})
}
