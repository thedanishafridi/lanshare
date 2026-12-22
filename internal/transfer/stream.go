package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lanshare/internal/protocol"
	"lanshare/internal/secure"
	"lanshare/internal/storage"
)

const (
	// DefaultIODeadline is the per-frame read/write deadline applied when ctx has no closer deadline.
	DefaultIODeadline = 30 * time.Second
	// partMetaFlushBytes and partMetaFlushInterval bound how often ReceiveFile fsyncs .meta.json
	// mid-stream; exact progress is always flushed on clean/error exit and before verification.
	// One flush costs tens of milliseconds on a hard disk, so a flush per MiB capped the whole
	// transfer near 10 MB/s. A killed worker loses at most this much progress.
	partMetaFlushBytes    int64 = 64 << 20
	partMetaFlushInterval       = time.Second
)

var (
	// ErrRemoteVerificationFailed is returned to the sender when the receiver rejects HASH_REPORT.
	ErrRemoteVerificationFailed = errors.New("remote peer rejected transfer verification")
	// ErrUnexpectedFrame indicates an out-of-sequence wire frame during streaming or control exchange.
	ErrUnexpectedFrame = errors.New("unexpected protocol frame")
)

type ctxKeyTransferID struct{}

// WithTransferID attaches a TransferID to ctx so pure stream helpers tag wire frames and .meta.json.
func WithTransferID(ctx context.Context, transferID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxKeyTransferID{}, transferID)
}

// TransferIDFromContext extracts a TransferID previously attached with WithTransferID.
func TransferIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxKeyTransferID{}).(string)
	return v
}

// ProgressUpdate reports live byte progress during ReceiveFile streaming.
type ProgressUpdate struct {
	BytesDone  int64
	TotalBytes int64
	SpeedBPS   float64
	ETASeconds float64
}

// ProgressCallback receives streaming progress updates.
type ProgressCallback func(ProgressUpdate)

// SendResult summarizes a completed SendFile operation.
type SendResult struct {
	SHA256     string
	TotalBytes int64
	BytesSent  int64
}

// ReceiveResult summarizes a verified ReceiveFile operation (synced and closed .part ready for atomic rename).
type ReceiveResult struct {
	SHA256        string
	TotalBytes    int64
	BytesReceived int64
	PartPath      string
	MetaPath      string
}

// SendFile streams filePath starting at startOffset over conn as CHUNK frames while
// computing SHA-256 via io.TeeReader, sends HASH_REPORT, and waits for receiver ACK/ERR.
// If hashSeed is non-nil, it is assumed to already contain the SHA-256 state for [0..startOffset);
// otherwise SendFile hashes [0..startOffset) automatically before streaming.
func SendFile(
	ctx context.Context,
	conn net.Conn,
	filePath string,
	startOffset int64,
	hashSeed hash.Hash,
) (SendResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil {
		return SendResult{}, errors.New("nil connection")
	}
	if startOffset < 0 {
		return SendResult{}, fmt.Errorf("%w: negative start offset %d", storage.ErrInvalidOffset, startOffset)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return SendResult{}, fmt.Errorf("open source file %q: %w", filePath, err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return SendResult{}, fmt.Errorf("stat source file %q: %w", filePath, err)
	}
	totalSize := fi.Size()
	if startOffset > totalSize {
		return SendResult{}, fmt.Errorf("%w: start offset %d > file size %d", storage.ErrInvalidOffset, startOffset, totalSize)
	}

	h := hashSeed
	if h == nil {
		h = sha256.New()
		if startOffset > 0 {
			if _, err := io.CopyN(h, f, startOffset); err != nil {
				return SendResult{}, fmt.Errorf("hash resume prefix [0..%d]: %w", startOffset, err)
			}
		}
	}
	if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
		return SendResult{}, fmt.Errorf("seek source file to %d: %w", startOffset, err)
	}

	stopCancel := watchContextDeadline(ctx, conn)
	defer stopCancel()

	transferID := TransferIDFromContext(ctx)
	tee := io.TeeReader(f, h)
	buf := make([]byte, protocol.DefaultChunkSize)
	offset := startOffset

	for {
		if err := ctx.Err(); err != nil {
			return SendResult{}, err
		}
		n, readErr := tee.Read(buf)
		if n > 0 {
			if err := setWriteDeadline(ctx, conn, DefaultIODeadline); err != nil {
				return SendResult{}, err
			}
			if err := protocol.WriteChunkFrame(conn, offset, buf[:n]); err != nil {
				return SendResult{}, fmt.Errorf("write chunk at offset %d: %w", offset, err)
			}
			offset += int64(n)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return SendResult{}, fmt.Errorf("read source file: %w", readErr)
		}
	}

	digest := hex.EncodeToString(h.Sum(nil))
	if err := setWriteDeadline(ctx, conn, DefaultIODeadline); err != nil {
		return SendResult{}, err
	}
	if err := protocol.WriteJSONFrame(conn, protocol.MsgHashReport, protocol.HashReportMsg{
		TransferID: transferID,
		SHA256:     digest,
		TotalBytes: totalSize,
	}); err != nil {
		return SendResult{}, fmt.Errorf("write HASH_REPORT: %w", err)
	}

	if err := setReadDeadline(ctx, conn, DefaultIODeadline); err != nil {
		return SendResult{}, err
	}
	reply, err := protocol.ReadFrame(conn)
	if err != nil {
		return SendResult{}, fmt.Errorf("read verification reply: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})

	switch reply.Type {
	case protocol.MsgAck:
		var ack protocol.AckMsg
		if err := protocol.DecodeJSONPayload(reply, &ack); err != nil {
			return SendResult{}, err
		}
		if !ack.OK {
			return SendResult{}, fmt.Errorf("%w: %s", ErrRemoteVerificationFailed, ack.Message)
		}
		return SendResult{
			SHA256:     digest,
			TotalBytes: totalSize,
			BytesSent:  offset - startOffset,
		}, nil
	case protocol.MsgErr:
		var errMsg protocol.ErrMsg
		if err := protocol.DecodeJSONPayload(reply, &errMsg); err != nil {
			return SendResult{}, err
		}
		return SendResult{}, fmt.Errorf("%w: [%s] %s", ErrRemoteVerificationFailed, errMsg.Code, errMsg.Message)
	default:
		return SendResult{}, fmt.Errorf("%w: expected ACK/ERR after HASH_REPORT, got %s", ErrUnexpectedFrame, reply.Type)
	}
}

// ReceiveFile acquires lockPath (dedicated .lock file via LockFileEx), receives CHUNK
// frames starting at startOffset into partPath while computing SHA-256 via io.TeeReader,
// updates metaPath (.meta.json), verifies HASH_REPORT and expectedSHA256, calls f.Sync()
// and closes the .part handle before replying ACK, or deletes corrupted .part/.meta.json
// and replies ERR on checksum mismatch.
func ReceiveFile(
	ctx context.Context,
	conn net.Conn,
	partPath string,
	metaPath string,
	lockPath string,
	startOffset int64,
	totalSize int64,
	modTimeUnix int64,
	expectedSHA256 string,
	hashSeed hash.Hash,
	onProgress ProgressCallback,
) (ReceiveResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil {
		return ReceiveResult{}, errors.New("nil connection")
	}
	if startOffset < 0 || totalSize < 0 || startOffset > totalSize {
		return ReceiveResult{}, fmt.Errorf("%w: start=%d total=%d", storage.ErrInvalidOffset, startOffset, totalSize)
	}
	if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
		return ReceiveResult{}, fmt.Errorf("create part dir: %w", err)
	}

	// ALWAYS lock the dedicated .lock file, never partPath itself.
	if lockPath == "" {
		lockPath = storage.LockPathFor(strings.TrimSuffix(partPath, ".part"))
	}
	fileLock, err := storage.AcquireFileLock(ctx, lockPath, true)
	if err != nil {
		return ReceiveResult{}, err
	}
	defer fileLock.Unlock()

	transferID := TransferIDFromContext(ctx)

	if startOffset > 0 && metaPath != "" {
		existingMeta, metaErr := loadPartMeta(metaPath)
		if metaErr != nil {
			return ReceiveResult{}, fmt.Errorf("%w: %v", storage.ErrResumeMetaMismatch, metaErr)
		}
		if existingMeta.Size != totalSize || existingMeta.ModTimeUnix != modTimeUnix ||
			(transferID != "" && existingMeta.TransferID != "" && existingMeta.TransferID != transferID) {
			return ReceiveResult{}, fmt.Errorf("%w: existing meta %+v does not match incoming (tid=%q size=%d mtime=%d)",
				storage.ErrResumeMetaMismatch, existingMeta, transferID, totalSize, modTimeUnix)
		}
	}

	openFlags := os.O_CREATE | os.O_RDWR
	if startOffset == 0 {
		openFlags |= os.O_TRUNC
	}
	partFile, err := os.OpenFile(partPath, openFlags, 0o644)
	if err != nil {
		return ReceiveResult{}, fmt.Errorf("open part file %q: %w", partPath, err)
	}
	fileClosed := false
	closePart := func(syncFirst bool) error {
		if fileClosed {
			return nil
		}
		fileClosed = true
		var syncErr error
		if syncFirst {
			syncErr = partFile.Sync()
		}
		closeErr := partFile.Close()
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	defer func() {
		if !fileClosed {
			_ = closePart(true)
		}
	}()

	h := hashSeed
	if h == nil {
		h = sha256.New()
		if startOffset > 0 {
			if _, err := partFile.Seek(0, io.SeekStart); err != nil {
				return ReceiveResult{}, fmt.Errorf("seek part to 0 for prefix hash: %w", err)
			}
			if _, err := io.CopyN(h, partFile, startOffset); err != nil {
				return ReceiveResult{}, fmt.Errorf("hash existing part prefix [0..%d]: %w", startOffset, err)
			}
		}
	}
	if _, err := partFile.Seek(startOffset, io.SeekStart); err != nil {
		return ReceiveResult{}, fmt.Errorf("seek part to %d: %w", startOffset, err)
	}

	meta := storage.PartMeta{
		TransferID:   transferID,
		Size:         totalSize,
		ModTimeUnix:  modTimeUnix,
		BytesWritten: startOffset,
		Peer:         secure.PeerFingerprint(conn),
	}
	if metaPath != "" {
		if err := savePartMeta(ctx, metaPath, meta); err != nil {
			return ReceiveResult{}, fmt.Errorf("write initial part meta: %w", err)
		}
	}

	stopCancel := watchContextDeadline(ctx, conn)
	defer stopCancel()

	currentOffset := startOffset
	lastMetaOffset := startOffset
	lastMetaSavedAt := time.Now()
	partCleanedUp := false
	verifiedCommit := false
	defer func() {
		if !fileClosed {
			_ = closePart(true)
		}
		if metaPath != "" && !partCleanedUp && !verifiedCommit && currentOffset > lastMetaOffset {
			meta.BytesWritten = currentOffset
			_ = savePartMeta(context.Background(), metaPath, meta)
		}
	}()

	startedAt := time.Now()

	for {
		if err := ctx.Err(); err != nil {
			return ReceiveResult{}, err
		}
		if err := setReadDeadline(ctx, conn, DefaultIODeadline); err != nil {
			return ReceiveResult{}, err
		}
		frame, err := protocol.ReadFrame(conn)
		if err != nil {
			return ReceiveResult{}, fmt.Errorf("read transfer frame: %w", err)
		}

		switch frame.Type {
		case protocol.MsgChunk:
			ch, err := protocol.DecodeChunkPayload(frame)
			if err != nil {
				return ReceiveResult{}, err
			}
			if ch.Offset != currentOffset {
				return ReceiveResult{}, fmt.Errorf("%w: chunk offset %d != expected %d", storage.ErrInvalidOffset, ch.Offset, currentOffset)
			}
			if currentOffset+int64(len(ch.Data)) > totalSize {
				return ReceiveResult{}, fmt.Errorf("%w: chunk exceeds total size %d", storage.ErrSizeMismatch, totalSize)
			}

			// Stream chunk bytes simultaneously to partFile and SHA-256 hasher via io.TeeReader.
			tee := io.TeeReader(bytes.NewReader(ch.Data), h)
			n, err := io.Copy(partFile, tee)
			if err != nil {
				return ReceiveResult{}, fmt.Errorf("write chunk to part file: %w", err)
			}
			currentOffset += n
			meta.BytesWritten = currentOffset

			if metaPath != "" && (currentOffset-lastMetaOffset >= partMetaFlushBytes || time.Since(lastMetaSavedAt) >= partMetaFlushInterval) {
				if err := savePartMeta(ctx, metaPath, meta); err != nil {
					return ReceiveResult{}, fmt.Errorf("update part meta: %w", err)
				}
				lastMetaOffset = currentOffset
				lastMetaSavedAt = time.Now()
			}

			if onProgress != nil {
				elapsed := time.Since(startedAt).Seconds()
				var speed, eta float64
				if elapsed > 0 {
					speed = float64(currentOffset-startOffset) / elapsed
					if speed > 0 && totalSize > currentOffset {
						eta = float64(totalSize-currentOffset) / speed
					}
				}
				onProgress(ProgressUpdate{
					BytesDone:  currentOffset,
					TotalBytes: totalSize,
					SpeedBPS:   speed,
					ETASeconds: eta,
				})
			}

		case protocol.MsgHashReport:
			var report protocol.HashReportMsg
			if err := protocol.DecodeJSONPayload(frame, &report); err != nil {
				return ReceiveResult{}, err
			}

			actualSHA256 := hex.EncodeToString(h.Sum(nil))
			reportSHA := strings.ToLower(strings.TrimSpace(report.SHA256))
			expSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))

			sizeBad := currentOffset != totalSize || report.TotalBytes != totalSize
			reportMismatch := reportSHA == "" || subtle.ConstantTimeCompare([]byte(actualSHA256), []byte(reportSHA)) != 1
			expectedMismatch := expSHA != "" && subtle.ConstantTimeCompare([]byte(actualSHA256), []byte(expSHA)) != 1

			if sizeBad || reportMismatch || expectedMismatch {
				partCleanedUp = true
				_ = closePart(false)
				cleanupCorruptPart(ctx, partPath, metaPath)

				code := "HASH_MISMATCH"
				msg := fmt.Sprintf("checksum mismatch: actual=%s report=%s", actualSHA256, reportSHA)
				retErr := fmt.Errorf("%w: %s", storage.ErrHashMismatch, msg)
				if sizeBad {
					code = "SIZE_MISMATCH"
					msg = fmt.Sprintf("size mismatch: got=%d report=%d expected=%d", currentOffset, report.TotalBytes, totalSize)
					retErr = fmt.Errorf("%w: %s", storage.ErrSizeMismatch, msg)
				}
				_ = setWriteDeadline(ctx, conn, DefaultIODeadline)
				_ = protocol.WriteJSONFrame(conn, protocol.MsgErr, protocol.ErrMsg{
					TransferID: transferID,
					Code:       code,
					Message:    msg,
				})
				_ = conn.SetDeadline(time.Time{})
				return ReceiveResult{}, retErr
			}

			// Verified: fsync and close .part handle strictly BEFORE acknowledging.
			verifiedCommit = true
			if err := closePart(true); err != nil {
				return ReceiveResult{}, fmt.Errorf("fsync/close verified part file: %w", err)
			}

			if err := setWriteDeadline(ctx, conn, DefaultIODeadline); err != nil {
				return ReceiveResult{}, err
			}
			if err := protocol.WriteJSONFrame(conn, protocol.MsgAck, protocol.AckMsg{
				TransferID: transferID,
				OK:         true,
				Message:    "verified",
			}); err != nil {
				return ReceiveResult{}, fmt.Errorf("write verification ACK: %w", err)
			}
			_ = conn.SetDeadline(time.Time{})

			return ReceiveResult{
				SHA256:        actualSHA256,
				TotalBytes:    totalSize,
				BytesReceived: currentOffset - startOffset,
				PartPath:      partPath,
				MetaPath:      metaPath,
			}, nil

		case protocol.MsgErr:
			var errMsg protocol.ErrMsg
			if err := protocol.DecodeJSONPayload(frame, &errMsg); err != nil {
				return ReceiveResult{}, err
			}
			return ReceiveResult{}, fmt.Errorf("sender error [%s]: %s", errMsg.Code, errMsg.Message)

		default:
			return ReceiveResult{}, fmt.Errorf("%w: got %s during ReceiveFile", ErrUnexpectedFrame, frame.Type)
		}
	}
}

func cleanupCorruptPart(ctx context.Context, partPath, metaPath string) {
	_ = storage.RetrySharingViolation(ctx, func() error {
		err := os.Remove(partPath)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	})
	if metaPath != "" {
		_ = storage.RetrySharingViolation(ctx, func() error {
			err := os.Remove(metaPath)
			if os.IsNotExist(err) {
				return nil
			}
			return err
		})
	}
}

func loadPartMeta(metaPath string) (storage.PartMeta, error) {
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return storage.PartMeta{}, err
	}
	var m storage.PartMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return storage.PartMeta{}, err
	}
	return m, nil
}

func savePartMeta(ctx context.Context, metaPath string, meta storage.PartMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmp := metaPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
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
	return storage.RetrySharingViolation(ctx, func() error {
		return os.Rename(tmp, metaPath)
	})
}

func effectiveDeadline(ctx context.Context, fallback time.Duration) time.Time {
	d := time.Now().Add(fallback)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(d) {
		return ctxDeadline
	}
	return d
}

func setReadDeadline(ctx context.Context, conn net.Conn, fallback time.Duration) error {
	return conn.SetReadDeadline(effectiveDeadline(ctx, fallback))
}

func setWriteDeadline(ctx context.Context, conn net.Conn, fallback time.Duration) error {
	return conn.SetWriteDeadline(effectiveDeadline(ctx, fallback))
}

// watchContextDeadline interrupts blocked conn I/O immediately when ctx is cancelled.
func watchContextDeadline(ctx context.Context, conn net.Conn) func() {
	if ctx.Done() == nil {
		return func() {}
	}
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-done:
		}
	}()
	return func() {
		close(done)
		<-exited
	}
}
