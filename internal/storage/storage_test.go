package storage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"lanshare/internal/model"
	"lanshare/internal/security"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestSharedIndexerLazyHashCachingAndInvalidation(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(filepath.Join(shared, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir shared/docs: %v", err)
	}

	filePath := filepath.Join(shared, "docs", "sample.bin")
	payloadV1 := bytes.Repeat([]byte("lanshare-v1-"), 1024)
	if err := os.WriteFile(filePath, payloadV1, 0o644); err != nil {
		t.Fatalf("write sample.bin: %v", err)
	}

	idx := NewSharedIndexer(shared)

	// 1. Directory scan must be lazy: zero hash computations and empty SHA256.
	list1, err := idx.List()
	if err != nil {
		t.Fatalf("List() error: %v", err)
	}
	if len(list1) != 1 || list1[0].RelPath != "docs/sample.bin" {
		t.Fatalf("unexpected list1: %+v", list1)
	}
	if list1[0].SHA256 != "" {
		t.Fatalf("expected lazy List() to leave SHA256 empty, got %q", list1[0].SHA256)
	}
	if got := idx.HashComputations(); got != 0 {
		t.Fatalf("expected 0 hash computations on List(), got %d", got)
	}

	// 2. First HashFile computes SHA-256 and caches by (relPath, size, modTimeUnix).
	h1, err := idx.HashFile("docs/sample.bin")
	if err != nil {
		t.Fatalf("HashFile() error: %v", err)
	}
	if want := sha256Hex(payloadV1); h1 != want {
		t.Fatalf("HashFile() = %q, want %q", h1, want)
	}
	if got := idx.HashComputations(); got != 1 {
		t.Fatalf("expected 1 hash computation, got %d", got)
	}

	// 3. Second HashFile and List() reuse cache without recomputing.
	h2, err := idx.HashFile("docs/sample.bin")
	if err != nil || h2 != h1 {
		t.Fatalf("cached HashFile() = %q (err=%v), want %q", h2, err, h1)
	}
	list2, err := idx.List()
	if err != nil || list2[0].SHA256 != h1 {
		t.Fatalf("List() after cache = %+v (err=%v), want SHA256=%q", list2, err, h1)
	}
	if got := idx.HashComputations(); got != 1 {
		t.Fatalf("expected cache hit (still 1 computation), got %d", got)
	}

	// 4. Changing mtime invalidates cache.
	newTime := time.Now().Add(5 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(filePath, newTime, newTime); err != nil {
		t.Fatalf("Chtimes() error: %v", err)
	}
	listAfterMtime, err := idx.List()
	if err != nil {
		t.Fatalf("List() after mtime change error: %v", err)
	}
	if listAfterMtime[0].SHA256 != "" {
		t.Fatalf("expected stale cache miss after mtime change, got %q", listAfterMtime[0].SHA256)
	}
	if _, err := idx.HashFile("docs/sample.bin"); err != nil {
		t.Fatalf("HashFile() after mtime change error: %v", err)
	}
	if got := idx.HashComputations(); got != 2 {
		t.Fatalf("expected 2 hash computations after mtime invalidation, got %d", got)
	}

	// 5. Changing size invalidates cache and produces updated digest.
	payloadV2 := append(payloadV1, []byte("-extended")...)
	if err := os.WriteFile(filePath, payloadV2, 0o644); err != nil {
		t.Fatalf("overwrite sample.bin: %v", err)
	}
	h3, err := idx.HashFile("docs/sample.bin")
	if err != nil {
		t.Fatalf("HashFile() after size change error: %v", err)
	}
	if want := sha256Hex(payloadV2); h3 != want {
		t.Fatalf("HashFile(v2) = %q, want %q", h3, want)
	}
	if got := idx.HashComputations(); got != 3 {
		t.Fatalf("expected 3 hash computations after size change, got %d", got)
	}
}

func TestPartStoreResumeAndMetadataMismatchRejection(t *testing.T) {
	ctx := context.Background()
	downloads := filepath.Join(t.TempDir(), "downloads")
	store := NewPartStore(downloads)

	fullData := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ!!")
	expectedHash := sha256Hex(fullData)
	tid := model.MustNewUUID()
	const modTimeUnix int64 = 1765981234

	// Start fresh at offset 0 and write first 20 bytes, then Abort(removePart=false) to simulate disconnect.
	w1, err := store.OpenPart(ctx, PartOpenOptions{
		FileName:    "report.bin",
		TransferID:  tid,
		Size:        int64(len(fullData)),
		ModTimeUnix: modTimeUnix,
		Offset:      0,
	})
	if err != nil {
		t.Fatalf("OpenPart(initial) error: %v", err)
	}
	if !strings.HasSuffix(w1.LockPath(), ".lock") || w1.LockPath() == w1.PartPath() {
		t.Fatalf("expected dedicated .lock file distinct from .part: lock=%q part=%q", w1.LockPath(), w1.PartPath())
	}
	if err := w1.WriteChunk(ctx, 0, fullData[:20]); err != nil {
		t.Fatalf("WriteChunk(0..20) error: %v", err)
	}
	if err := w1.Abort(ctx, false); err != nil {
		t.Fatalf("Abort(keepPart) error: %v", err)
	}

	// InspectResume succeeds with exact matching metadata.
	resumeOff, err := store.InspectResume(ctx, "report.bin", tid, int64(len(fullData)), modTimeUnix)
	if err != nil {
		t.Fatalf("InspectResume(match) error: %v", err)
	}
	if resumeOff != 20 {
		t.Fatalf("InspectResume() offset = %d, want 20", resumeOff)
	}

	// Mismatched TransferID, Size, or ModTimeUnix must be rejected on both InspectResume and OpenPart.
	mismatchCases := []struct {
		name    string
		tid     string
		size    int64
		modTime int64
	}{
		{"wrong_transfer_id", model.MustNewUUID(), int64(len(fullData)), modTimeUnix},
		{"wrong_size", tid, int64(len(fullData)) + 1, modTimeUnix},
		{"wrong_mod_time", tid, int64(len(fullData)), modTimeUnix + 10},
	}
	for _, tc := range mismatchCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.InspectResume(ctx, "report.bin", tc.tid, tc.size, tc.modTime); !errors.Is(err, ErrResumeMetaMismatch) {
				t.Fatalf("InspectResume(%s) err = %v, want ErrResumeMetaMismatch", tc.name, err)
			}
			if _, err := store.OpenPart(ctx, PartOpenOptions{
				FileName:    "report.bin",
				TransferID:  tc.tid,
				Size:        tc.size,
				ModTimeUnix: tc.modTime,
				Offset:      20,
			}); !errors.Is(err, ErrResumeMetaMismatch) {
				t.Fatalf("OpenPart(%s) err = %v, want ErrResumeMetaMismatch", tc.name, err)
			}
		})
	}

	// Resume from offset 20 with matching metadata, write remaining bytes, sync & atomically rename.
	w2, err := store.OpenPart(ctx, PartOpenOptions{
		FileName:    "report.bin",
		TransferID:  tid,
		Size:        int64(len(fullData)),
		ModTimeUnix: modTimeUnix,
		Offset:      20,
	})
	if err != nil {
		t.Fatalf("OpenPart(resume) error: %v", err)
	}
	if err := w2.WriteChunk(ctx, 20, fullData[20:]); err != nil {
		t.Fatalf("WriteChunk(20..end) error: %v", err)
	}
	finalPath, gotHash, err := w2.Commit(ctx, expectedHash)
	if err != nil {
		t.Fatalf("Commit() error: %v", err)
	}
	if gotHash != expectedHash {
		t.Fatalf("Commit() sha256 = %q, want %q", gotHash, expectedHash)
	}

	gotBytes, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("read final file %q: %v", finalPath, err)
	}
	if !bytes.Equal(gotBytes, fullData) {
		t.Fatalf("final file bytes mismatch")
	}
	if _, err := os.Stat(w2.PartPath()); !os.IsNotExist(err) {
		t.Fatalf("expected .part to be renamed away, stat err = %v", err)
	}
	if _, err := os.Stat(w2.MetaPath()); !os.IsNotExist(err) {
		t.Fatalf("expected .meta.json to be removed after commit, stat err = %v", err)
	}
}

// Lock files must live in <data-dir>/.locks, never next to the user's downloaded files.
func TestPartStoreLockFilesStayOutOfDownloads(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	downloads := filepath.Join(root, "downloads")
	payload := []byte("lecture notes")
	w, err := NewPartStore(downloads).OpenPart(ctx, PartOpenOptions{
		FileName:    "lecture-notes.pdf",
		TransferID:  model.MustNewUUID(),
		Size:        int64(len(payload)),
		ModTimeUnix: 1765981234,
	})
	if err != nil {
		t.Fatalf("OpenPart: %v", err)
	}
	if err := w.WriteChunk(ctx, 0, payload); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	lockPath := w.LockPath()
	if _, _, err := w.Commit(ctx, sha256Hex(payload)); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Compare by identity, not string: CI temp dirs can be 8.3 short paths (RUNNER~1).
	want := filepath.Join(root, LocksDirName)
	gotInfo, gotErr := os.Stat(filepath.Dir(lockPath))
	wantInfo, wantErr := os.Stat(want)
	if gotErr != nil || wantErr != nil || !os.SameFile(gotInfo, wantInfo) {
		t.Fatalf("lock file dir = %q, want %q (stat errors: %v, %v)", filepath.Dir(lockPath), want, gotErr, wantErr)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected lock file at %q: %v", lockPath, err)
	}
	entries, err := os.ReadDir(downloads)
	if err != nil {
		t.Fatalf("read downloads: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".lock") {
			t.Fatalf("lock file %q landed in downloads/", e.Name())
		}
	}
	if len(entries) != 1 || entries[0].Name() != "lecture-notes.pdf" {
		t.Fatalf("downloads/ should hold only the final file, got %v", entries)
	}
}

func TestLockPathForIsStableCaseInsensitiveAndIdempotent(t *testing.T) {
	a := LockPathFor(filepath.Join("data", "downloads", "Report.PDF"))
	b := LockPathFor(filepath.Join("data", "downloads", "report.pdf"))
	c := LockPathFor(filepath.Join("data", "downloads", "other.pdf"))
	if a != b {
		t.Fatalf("lock path must ignore case (NTFS is case-insensitive): %q vs %q", a, b)
	}
	if a == c {
		t.Fatal("different files must get different lock files")
	}
	if want := filepath.Join("data", LocksDirName); filepath.Dir(a) != want {
		t.Fatalf("lock dir = %q, want %q", filepath.Dir(a), want)
	}
	if LockPathFor(a) != a {
		t.Fatalf("LockPathFor must leave an existing .lock path unchanged: %q", LockPathFor(a))
	}
}

func TestPartStoreHashMismatchAndConflictRename(t *testing.T) {
	ctx := context.Background()
	downloads := filepath.Join(t.TempDir(), "downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatalf("mkdir downloads: %v", err)
	}
	store := NewPartStore(downloads)

	// 1. Corrupted SHA-256 fails Commit and never creates the final destination file.
	data := []byte("integrity matters in lanshare")
	wBad, err := store.OpenPart(ctx, PartOpenOptions{
		FileName:    "corrupt.bin",
		TransferID:  model.MustNewUUID(),
		Size:        int64(len(data)),
		ModTimeUnix: 1765982000,
		Offset:      0,
	})
	if err != nil {
		t.Fatalf("OpenPart(corrupt) error: %v", err)
	}
	if err := wBad.WriteChunk(ctx, 0, data); err != nil {
		t.Fatalf("WriteChunk(corrupt) error: %v", err)
	}
	if _, _, err := wBad.Commit(ctx, strings.Repeat("0", 64)); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("Commit(wrong hash) err = %v, want ErrHashMismatch", err)
	}
	if err := wBad.Abort(ctx, true); err != nil {
		t.Fatalf("Abort(removePart=true) error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(downloads, "corrupt.bin")); !os.IsNotExist(err) {
		t.Fatalf("corrupted file must not exist at final destination")
	}
	if _, err := os.Stat(wBad.PartPath()); !os.IsNotExist(err) {
		t.Fatalf("corrupted .part must be removed on Abort(true)")
	}

	// 2. Existing case-insensitive destination triggers ConflictRename on Commit.
	if err := os.WriteFile(filepath.Join(downloads, "notes.txt"), []byte("existing"), 0o644); err != nil {
		t.Fatalf("write existing notes.txt: %v", err)
	}
	wRename, err := store.OpenPart(ctx, PartOpenOptions{
		FileName:       "Notes.TXT",
		TransferID:     model.MustNewUUID(),
		Size:           int64(len(data)),
		ModTimeUnix:    1765982001,
		Offset:         0,
		ConflictPolicy: security.ConflictRename,
	})
	if err != nil {
		t.Fatalf("OpenPart(rename) error: %v", err)
	}
	if err := wRename.WriteChunk(ctx, 0, data); err != nil {
		t.Fatalf("WriteChunk(rename) error: %v", err)
	}
	finalPath, _, err := wRename.Commit(ctx, sha256Hex(data))
	if err != nil {
		t.Fatalf("Commit(rename) error: %v", err)
	}
	if filepath.Base(finalPath) != "Notes (1).TXT" {
		t.Fatalf("expected renamed destination 'Notes (1).TXT', got %q", filepath.Base(finalPath))
	}
}

func TestHistoryStorePersistenceAndValidation(t *testing.T) {
	ctx := context.Background()
	histDir := filepath.Join(t.TempDir(), "history")
	hs := NewHistoryStore(histDir)

	// Empty store returns empty slice without error.
	empty, err := hs.List(ctx)
	if err != nil {
		t.Fatalf("List(empty) error: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("expected 0 records, got %d", len(empty))
	}

	// Non-terminal state must be rejected.
	if err := hs.Append(ctx, model.HistoryRecord{
		TransferID: model.MustNewUUID(),
		State:      model.StateTransferring,
	}); err == nil {
		t.Fatal("expected Append to reject non-terminal transfer state")
	}

	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	want := []model.HistoryRecord{
		{
			TransferID:       model.MustNewUUID(),
			Direction:        model.DirectionRecv,
			Kind:             model.KindPull,
			PeerID:           "p1",
			PeerName:         "Alice",
			PeerAddr:         "192.168.1.10:9000",
			FileName:         "a.pdf",
			FileSize:         1024,
			BytesTransferred: 1024,
			SHA256:           strings.Repeat("a", 64),
			Verified:         true,
			State:            model.StateCompleted,
			WorkerPID:        3001,
			StartedAt:        now,
			FinishedAt:       now.Add(2 * time.Second),
		},
		{
			TransferID:       model.MustNewUUID(),
			Direction:        model.DirectionSend,
			Kind:             model.KindPush,
			PeerID:           "p2",
			PeerName:         "Bob",
			PeerAddr:         "192.168.1.20:9000",
			FileName:         "b.zip",
			FileSize:         2048,
			BytesTransferred: 512,
			State:            model.StateFailed,
			WorkerPID:        3002,
			Error:            "connection reset",
			StartedAt:        now.Add(5 * time.Second),
			FinishedAt:       now.Add(6 * time.Second),
		},
		{
			TransferID:       model.MustNewUUID(),
			Direction:        model.DirectionRecv,
			Kind:             model.KindPush,
			PeerID:           "p3",
			PeerName:         "Charlie",
			PeerAddr:         "192.168.1.30:9000",
			FileName:         "c.iso",
			FileSize:         4096,
			BytesTransferred: 0,
			State:            model.StateCancelled,
			WorkerPID:        3003,
			Error:            "user cancelled",
			StartedAt:        now.Add(10 * time.Second),
			FinishedAt:       now.Add(11 * time.Second),
		},
	}

	for _, rec := range want {
		if err := hs.Append(ctx, rec); err != nil {
			t.Fatalf("Append(%s) error: %v", rec.State, err)
		}
	}

	// Verify dedicated history.lock was created.
	if _, err := os.Stat(hs.LockPath()); err != nil {
		t.Fatalf("expected history.lock to exist at %q: %v", hs.LockPath(), err)
	}

	got, err := hs.List(ctx)
	if err != nil {
		t.Fatalf("List() error: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("List() count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].TransferID != want[i].TransferID ||
			got[i].State != want[i].State ||
			got[i].WorkerPID != want[i].WorkerPID ||
			got[i].SHA256 != want[i].SHA256 ||
			got[i].Verified != want[i].Verified ||
			got[i].Error != want[i].Error {
			t.Fatalf("record[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestHistorySkipsCorruptLines checks that a torn or invalid line (for example from a
// crash mid-append) does not hide the valid records around it.
func TestHistorySkipsCorruptLines(t *testing.T) {
	ctx := context.Background()
	hs := NewHistoryStore(filepath.Join(t.TempDir(), "history"))
	first := model.HistoryRecord{TransferID: model.MustNewUUID(), State: model.StateCompleted, FileName: "a.bin"}
	if err := hs.Append(ctx, first); err != nil {
		t.Fatalf("Append(first) error: %v", err)
	}
	f, err := os.OpenFile(hs.FilePath(), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open history for corruption: %v", err)
	}
	if _, err := f.WriteString("{\"transfer_id\":\"torn\n"); err != nil {
		t.Fatalf("write torn line: %v", err)
	}
	_ = f.Close()
	second := model.HistoryRecord{TransferID: model.MustNewUUID(), State: model.StateFailed, FileName: "b.bin"}
	if err := hs.Append(ctx, second); err != nil {
		t.Fatalf("Append(second) error: %v", err)
	}

	got, err := hs.List(ctx)
	if err != nil {
		t.Fatalf("List() error: %v", err)
	}
	if len(got) != 2 || got[0].TransferID != first.TransferID || got[1].TransferID != second.TransferID {
		t.Fatalf("List() = %+v, want the two valid records", got)
	}
}

// TestPartStoreOverwriteReplacesExisting checks that ConflictOverwrite replaces an
// existing destination through the rename itself.
func TestPartStoreOverwriteReplacesExisting(t *testing.T) {
	ctx := context.Background()
	downloads := filepath.Join(t.TempDir(), "downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatalf("mkdir downloads: %v", err)
	}
	dest := filepath.Join(downloads, "report.pdf")
	if err := os.WriteFile(dest, []byte("old contents"), 0o644); err != nil {
		t.Fatalf("write existing file: %v", err)
	}
	data := []byte("new contents from peer")
	w, err := NewPartStore(downloads).OpenPart(ctx, PartOpenOptions{
		FileName:       "report.pdf",
		TransferID:     model.MustNewUUID(),
		Size:           int64(len(data)),
		ModTimeUnix:    1765982002,
		ConflictPolicy: security.ConflictOverwrite,
	})
	if err != nil {
		t.Fatalf("OpenPart(overwrite) error: %v", err)
	}
	if err := w.WriteChunk(ctx, 0, data); err != nil {
		t.Fatalf("WriteChunk(overwrite) error: %v", err)
	}
	finalPath, _, err := w.Commit(ctx, sha256Hex(data))
	if err != nil {
		t.Fatalf("Commit(overwrite) error: %v", err)
	}
	got, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if filepath.Base(finalPath) != "report.pdf" || string(got) != string(data) {
		t.Fatalf("final = %q with %q, want report.pdf with new contents", filepath.Base(finalPath), got)
	}
}

// TestTwoProcessLockContention proves genuine OS-level LockFileEx mutual exclusion
// across two independent OS processes against a dedicated .lock file.
func TestTwoProcessLockContention(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "sample.bin.lock")

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(),
		"GO_WANT_STORAGE_LOCK_HELPER=1",
		"STORAGE_LOCK_PATH="+lockPath,
	)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper process: %v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	// Wait for helper child process to signal that it holds the LockFileEx exclusive lock.
	reader := bufio.NewReader(stdout)
	readyLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read helper READY line: %v (stderr=%s)", err, stderr.String())
	}
	if strings.TrimSpace(readyLine) != "LOCKED" {
		t.Fatalf("unexpected helper signal %q (stderr=%s)", readyLine, stderr.String())
	}

	// While child holds the exclusive lock, parent's AcquireFileLock MUST fail with ErrLockContended.
	shortCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if lock, err := AcquireFileLock(shortCtx, lockPath, true); !errors.Is(err, ErrLockContended) {
		if lock != nil {
			_ = lock.Unlock()
		}
		t.Fatalf("expected ErrLockContended while child process holds lock, got err=%v", err)
	}

	// Tell helper child to release the lock and exit by closing its stdin.
	if err := stdin.Close(); err != nil {
		t.Fatalf("close helper stdin: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper process exited with error: %v (stderr=%s)", err, stderr.String())
	}

	// Once child releases the lock, parent must acquire it cleanly.
	afterCtx, cancelAfter := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelAfter()
	lock, err := AcquireFileLock(afterCtx, lockPath, true)
	if err != nil {
		t.Fatalf("expected AcquireFileLock to succeed after child unlocked, got: %v", err)
	}
	if err := lock.Unlock(); err != nil {
		t.Fatalf("Unlock() error: %v", err)
	}
}

// TestHelperProcess is invoked as a subprocess by TestTwoProcessLockContention.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_STORAGE_LOCK_HELPER") != "1" {
		return
	}
	lockPath := os.Getenv("STORAGE_LOCK_PATH")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	lock, err := AcquireFileLock(ctx, lockPath, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper AcquireFileLock failed: %v\n", err)
		os.Exit(2)
	}

	// Notify parent that the OS lock is held.
	fmt.Fprintln(os.Stdout, "LOCKED")

	// Hold lock until parent closes stdin.
	_, _ = bufio.NewReader(os.Stdin).ReadBytes('\n')

	if err := lock.Unlock(); err != nil {
		fmt.Fprintf(os.Stderr, "helper Unlock failed: %v\n", err)
		os.Exit(3)
	}
	os.Exit(0)
}

// TestHistorySkipsOverlongLineButKeepsLaterRecords: a bufio.Scanner would fail the whole
// read at the first line over its cap and hide every record after it.
func TestHistorySkipsOverlongLineButKeepsLaterRecords(t *testing.T) {
	ctx := context.Background()
	hs := NewHistoryStore(filepath.Join(t.TempDir(), "history"))
	first := model.HistoryRecord{TransferID: model.MustNewUUID(), State: model.StateCompleted, FileName: "a.bin"}
	if err := hs.Append(ctx, first); err != nil {
		t.Fatalf("Append(first) error: %v", err)
	}
	f, err := os.OpenFile(hs.FilePath(), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	huge := "{\"error\":\"" + strings.Repeat("x", maxHistoryLineBytes+4096) + "\"}\n"
	if _, err := f.WriteString(huge); err != nil {
		t.Fatalf("write long line: %v", err)
	}
	_ = f.Close()
	second := model.HistoryRecord{TransferID: model.MustNewUUID(), State: model.StateFailed, FileName: "b.bin"}
	if err := hs.Append(ctx, second); err != nil {
		t.Fatalf("Append(second) error: %v", err)
	}

	got, err := hs.List(ctx)
	if err != nil {
		t.Fatalf("List() must not fail on an overlong line: %v", err)
	}
	if len(got) != 2 || got[0].TransferID != first.TransferID || got[1].TransferID != second.TransferID {
		t.Fatalf("List() = %+v, want the two valid records around the long line", got)
	}
}

func TestRetrySharingViolationGivesUpOnAccessDeniedQuickly(t *testing.T) {
	calls := 0
	err := RetrySharingViolation(context.Background(), func() error {
		calls++
		return windows.ERROR_ACCESS_DENIED
	})
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("err = %v, want ACCESS_DENIED", err)
	}
	if calls != maxAccessDeniedAttempts {
		t.Fatalf("ACCESS_DENIED attempts = %d, want %d", calls, maxAccessDeniedAttempts)
	}

	calls = 0
	_ = RetrySharingViolation(context.Background(), func() error {
		calls++
		return windows.ERROR_SHARING_VIOLATION
	})
	if calls != defaultSharingRetries {
		t.Fatalf("SHARING_VIOLATION attempts = %d, want the full %d", calls, defaultSharingRetries)
	}
}
