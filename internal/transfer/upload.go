package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/storage"
)

// Uploads come from a phone's browser over HTTP, so there is no peer process and no
// worker: this process writes the file. The offer dialog, the staged .part file, the
// history and cancelling work as they do for a device.

const (
	uploadChunk         = 4 << 20
	uploadProgressEvery = 150 * time.Millisecond
)

var (
	// ErrUploadRefused reports that nobody accepted the files.
	ErrUploadRefused = errors.New("the files were not accepted")
	// ErrUploadCancelled reports that the user stopped the files on this device.
	ErrUploadCancelled = errors.New("cancelled")
)

// UploadSender says which phone the files come from.
type UploadSender struct {
	ID, Name, Addr string
}

// Upload is a set of files the user agreed to receive.
type Upload struct {
	s     *Supervisor
	from  UploadSender
	batch *recvBatch
	files []protocol.BatchFile
}

// OfferUpload shows the offer dialog for files and waits for the answer.
func (s *Supervisor) OfferUpload(ctx context.Context, from UploadSender, files []protocol.BatchFile) (*Upload, error) {
	if s.ghosted() {
		return nil, ErrUploadRefused
	}
	files, err := uploadNames(files)
	if err != nil {
		return nil, err
	}
	total, err := ValidateBatchFiles(files)
	if err != nil {
		return nil, err
	}
	id, err := model.NewUUID()
	if err != nil {
		return nil, err
	}
	// The token is never handed out, so no device can claim a file of this batch.
	token, err := protocol.GenerateToken()
	if err != nil {
		return nil, err
	}
	b := &recvBatch{id: id, token: token, files: make(map[string]*recvBatchFile, len(files)), lastActive: time.Now()}
	list := make([]model.BatchFile, 0, min(len(files), maxOfferFileList))
	for i, f := range files {
		b.files[f.RelPath] = &recvBatchFile{size: f.Size, index: i + 1}
		if i < maxOfferFileList {
			list = append(list, model.BatchFile{Name: f.RelPath, Size: f.Size})
		}
	}
	now := time.Now().UTC()
	offer := model.IncomingOffer{
		TransferID: id, SenderID: from.ID, SenderName: from.Name, SenderAddr: from.Addr,
		FileName: files[0].RelPath, FileSize: total,
		CreatedAt: now, ExpiresAt: now.Add(s.cfg.OfferTTL), Status: model.OfferPending,
	}
	if len(files) > 1 {
		b.info = model.BatchInfo{BatchID: id, BatchCount: len(files), BatchName: batchName(files), BatchBytes: total}
		offer.FileName, offer.BatchInfo, offer.BatchFiles = b.info.BatchName, b.info, list
	}

	answer, cleanup, err := s.offerRegistrar("", nil, nil)(offer)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	timeout := time.NewTimer(s.cfg.OfferTTL)
	defer timeout.Stop()
	select {
	case dec, ok := <-answer:
		if !ok || !dec.Accepted {
			return nil, ErrUploadRefused
		}
	case <-timeout.C:
		return nil, ErrUploadRefused
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.supervisorDoneCh():
		return nil, ErrUploadRefused
	}

	s.mu.Lock()
	s.recvBatches[id] = b
	s.mu.Unlock()
	return &Upload{s: s, from: from, batch: b, files: files}, nil
}

// uploadNames makes the names a phone sends safe and different from each other: phones
// often call every photo "image.jpg".
func uploadNames(files []protocol.BatchFile) ([]protocol.BatchFile, error) {
	out := make([]protocol.BatchFile, 0, len(files))
	used := make(map[string]bool, len(files))
	for _, f := range files {
		name, err := security.SanitizeFilename(f.RelPath)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBatchInvalid, err)
		}
		stem, ext := security.SplitStemAndExt(name)
		for n := 2; used[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s (%d)%s", stem, n, ext)
		}
		used[strings.ToLower(name)] = true
		out = append(out, protocol.BatchFile{RelPath: name, Size: f.Size})
	}
	return out, nil
}

// Close ends the approval, so files that were not sent can no longer be.
func (u *Upload) Close() {
	u.s.mu.Lock()
	delete(u.s.recvBatches, u.batch.id)
	u.s.mu.Unlock()
}

// Receive stores file number index (from 0) from body. interrupt must make a blocked
// read of body return; it is called when the user cancels.
func (u *Upload) Receive(ctx context.Context, index int, body io.Reader, interrupt func()) error {
	if index < 0 || index >= len(u.files) {
		return ErrBatchNotFound
	}
	s, name := u.s, u.files[index].RelPath
	id, err := model.NewUUID()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(ctx, interrupt)()

	s.mu.Lock()
	f := u.batch.files[name]
	switch {
	case u.batch.cancelled:
		err = ErrUploadCancelled
	case f.done || f.transferID != "" || s.recvBatches[u.batch.id] != u.batch:
		err = ErrBatchNotFound
	default:
		f.transferID, u.batch.lastActive = id, time.Now()
		s.retryCancels[id] = cancel
	}
	size, info := f.size, u.batch.info
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if info.BatchID != "" {
		info.BatchIndex = f.index
	}
	defer func() {
		s.mu.Lock()
		delete(s.retryCancels, id)
		s.mu.Unlock()
		s.closeBatchFile(id)
	}()

	job, err := model.NewTransferJob(id, model.DirectionRecv, model.KindPush, u.from.ID, u.from.Name, u.from.Addr, name, size, time.Now().UTC())
	if err != nil {
		return err
	}
	job.BatchInfo = info
	if err := s.cfg.Store.AddTransfer(job); err != nil {
		return err
	}
	for _, state := range []model.TransferState{model.StateHandshaking, model.StateTransferring} {
		_, _ = s.cfg.Store.UpdateTransferState(id, state, "", time.Now().UTC())
	}

	rel, sum, err := u.store(ctx, id, name, size, body)
	switch {
	case err == nil:
		s.finalizeCompleted(id, attemptOutcome{
			workerPID: os.Getpid(), bytesDone: size, totalBytes: size, sha256: sum, finalRel: rel, unverified: true,
		})
		return nil
	case ctx.Err() != nil && u.cancelledHere(f):
		s.finalizeTransfer(id, model.StateCancelled, "cancelled")
		return ErrUploadCancelled
	default:
		s.finalizeTransfer(id, model.StateFailed, err.Error())
		return err
	}
}

// cancelledHere tells the user's cancel from the phone going away.
func (u *Upload) cancelledHere(f *recvBatchFile) bool {
	u.s.mu.Lock()
	defer u.s.mu.Unlock()
	return f.done || u.batch.cancelled
}

func (u *Upload) store(ctx context.Context, id, name string, size int64, body io.Reader) (rel, sum string, err error) {
	s := u.s
	// The file must still be closed and removed after ctx is cancelled.
	diskCtx := context.WithoutCancel(ctx)
	part, err := storage.NewPartStore(s.cfg.Dirs.Downloads).OpenPart(diskCtx, storage.PartOpenOptions{
		FileName: name, TransferID: id, Size: size, MaxFileSize: security.DefaultMaxFileSize,
	})
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			_ = part.Abort(diskCtx, true)
		}
	}()

	buf := make([]byte, min(uploadChunk, size+1))
	var written, got int64
	filled := 0
	started, shown := time.Now(), time.Time{}
	for {
		n, readErr := body.Read(buf[filled:])
		filled += n
		got += int64(n)
		if got > size {
			return "", "", errors.New("the phone sent more than it announced")
		}
		done := errors.Is(readErr, io.EOF)
		if filled == len(buf) || (done && filled > 0) {
			if err := part.WriteChunk(diskCtx, written, buf[:filled]); err != nil {
				return "", "", err
			}
			written += int64(filled)
			filled = 0
		}
		if now := time.Now(); now.Sub(shown) >= uploadProgressEvery {
			shown = now
			u.progress(id, got, size, now.Sub(started))
		}
		if done {
			break
		}
		if ctx.Err() != nil {
			return "", "", ErrUploadCancelled
		}
		if readErr != nil {
			return "", "", errors.New("the phone disconnected")
		}
	}
	if got != size {
		return "", "", errors.New("the phone disconnected")
	}
	final, sum, err := part.Commit(diskCtx, "")
	if err != nil {
		return "", "", err
	}
	return filepath.Base(final), sum, nil
}

func (u *Upload) progress(id string, got, size int64, elapsed time.Duration) {
	ev := model.ProgressEvent{
		TransferID: id, WorkerPID: os.Getpid(), State: model.StateTransferring,
		BytesTransferred: got, TotalBytes: size, Timestamp: time.Now().UTC(), BatchInfo: u.batch.info,
	}
	if secs := elapsed.Seconds(); secs > 0 && got > 0 {
		ev.SpeedBPS = float64(got) / secs
		ev.ETASeconds = float64(size-got) / ev.SpeedBPS
	}
	u.s.mu.Lock()
	u.batch.lastActive = time.Now()
	u.s.mu.Unlock()
	_, _ = u.s.cfg.Store.ApplyProgress(ev)
	if u.s.cfg.OnProgress != nil {
		u.s.cfg.OnProgress(ev)
	}
}
