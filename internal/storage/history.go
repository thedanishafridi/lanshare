package storage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"lanshare/internal/model"
)

// maxHistoryLineBytes is the longest history line that is parsed; longer lines are skipped.
const maxHistoryLineBytes = 1 << 20

// HistoryStore provides multi-process-safe append and read access to history/history.jsonl,
// guarded by a dedicated history/history.lock file via LockFileEx.
type HistoryStore struct {
	historyFile string
	lockFile    string
}

// NewHistoryStore initializes a HistoryStore rooted at historyDir (creating history.jsonl
// and dedicated history.lock inside historyDir).
func NewHistoryStore(historyDir string) *HistoryStore {
	cleanDir := filepath.Clean(historyDir)
	return &HistoryStore{
		historyFile: filepath.Join(cleanDir, "history.jsonl"),
		lockFile:    filepath.Join(cleanDir, "history.lock"),
	}
}

// FilePath returns the path to history.jsonl.
func (h *HistoryStore) FilePath() string { return h.historyFile }

// LockPath returns the path to the dedicated history.lock file.
func (h *HistoryStore) LockPath() string { return h.lockFile }

// Append records a terminal transfer record (completed, failed, or cancelled) to
// history.jsonl while holding an exclusive LockFileEx lock on history.lock.
func (h *HistoryStore) Append(ctx context.Context, rec model.HistoryRecord) error {
	if strings.TrimSpace(rec.TransferID) == "" {
		return errors.New("history record transfer_id must not be empty")
	}
	if !rec.State.IsTerminal() {
		return fmt.Errorf("history record state %q must be terminal (completed, failed, or cancelled)", rec.State)
	}
	if err := os.MkdirAll(filepath.Dir(h.historyFile), 0o755); err != nil {
		return fmt.Errorf("create history directory: %w", err)
	}

	lock, err := AcquireFileLock(ctx, h.lockFile, true)
	if err != nil {
		return err
	}
	defer lock.Unlock()

	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal history record: %w", err)
	}
	line = append(line, '\n')

	f, err := os.OpenFile(h.historyFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open history file: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("write history record: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("fsync history file: %w", err)
	}
	return f.Close()
}

// List reads all persisted transfer records from history.jsonl while holding a shared
// LockFileEx lock on history.lock. Returns an empty slice if history.jsonl does not exist yet.
func (h *HistoryStore) List(ctx context.Context) ([]model.HistoryRecord, error) {
	if _, err := os.Stat(h.historyFile); os.IsNotExist(err) {
		return []model.HistoryRecord{}, nil
	}

	lock, err := AcquireFileLock(ctx, h.lockFile, false)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()

	f, err := os.Open(h.historyFile)
	if err != nil {
		if os.IsNotExist(err) {
			return []model.HistoryRecord{}, nil
		}
		return nil, fmt.Errorf("open history file: %w", err)
	}
	defer f.Close()

	records := []model.HistoryRecord{}
	br := bufio.NewReaderSize(f, 64*1024)
	var line []byte
	overflow := false
	for {
		chunk, readErr := br.ReadSlice('\n')
		if !overflow {
			if len(line)+len(chunk) > maxHistoryLineBytes {
				// Skip the rest of this line instead of failing the whole read: a bufio.Scanner
				// would stop at the first long line and hide every record after it.
				overflow = true
				line = line[:0]
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(readErr, bufio.ErrBufferFull) {
			continue
		}
		if !overflow {
			if raw := strings.TrimSpace(string(line)); raw != "" {
				var rec model.HistoryRecord
				// A crash mid-append can leave a torn last line. Skip unreadable lines so one
				// bad record does not hide the rest of the history.
				if json.Unmarshal([]byte(raw), &rec) == nil {
					records = append(records, rec)
				}
			}
		}
		line = line[:0]
		overflow = false
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return records, nil
			}
			return nil, fmt.Errorf("read history.jsonl: %w", readErr)
		}
	}
}
