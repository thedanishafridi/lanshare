//go:build windows

package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"lanshare/internal/desktop"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/storage"
	"lanshare/internal/transfer"
	"lanshare/internal/web"
)

func (b *nodeWebBackend) StartPushBatch(ctx context.Context, peerID, peerAddr string, files []transfer.BatchSource) (model.TransferJob, model.BatchInfo, error) {
	addr, id, name, err := b.resolvePeerTarget(peerID, peerAddr)
	if err != nil {
		return model.TransferJob{}, model.BatchInfo{}, err
	}
	batchID, err := model.NewUUID()
	if err != nil {
		return model.TransferJob{}, model.BatchInfo{}, err
	}
	job, info, done, err := b.node.Supervisor().StartPushBatch(ctx, addr, id, name, batchID, files)
	if err != nil {
		return model.TransferJob{}, model.BatchInfo{}, err
	}
	outbox := b.OutboxDir()
	go func() {
		<-done
		for _, f := range files {
			path, err := security.ResolveSafeFilePath(outbox, f.SourceRelPath)
			if err != nil {
				continue
			}
			rmCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err = storage.RetrySharingViolation(rmCtx, func() error { return os.Remove(path) })
			cancel()
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				b.node.logger.Warn("remove staged upload", "path", path, "err", err)
			}
		}
	}()
	return job, info, nil
}

func (b *nodeWebBackend) CancelBatch(batchID string) error {
	return b.node.Supervisor().CancelBatch(batchID)
}

// receivedFile returns the on-disk path of a completed incoming transfer. The path
// comes from the stored record, is resolved through links and must stay in downloads.
func (b *nodeWebBackend) receivedFile(ctx context.Context, transferID string) (string, error) {
	records, err := b.node.History().List(ctx)
	if err != nil {
		return "", err
	}
	var found *model.HistoryRecord
	for i := range records {
		r := &records[i]
		if r.TransferID != transferID || r.Direction != model.DirectionRecv || r.State != model.StateCompleted {
			continue
		}
		if found == nil || !r.FinishedAt.Before(found.FinishedAt) {
			found = r
		}
	}
	if found == nil {
		return "", web.ErrNotFound
	}
	if found.FilePath == "" {
		return "", desktop.ErrFileMissing
	}
	path, err := security.ResolveSafeFilePath(b.node.Config().Dirs.Downloads, found.FilePath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", desktop.ErrFileMissing
	}
	return path, nil
}

func (b *nodeWebBackend) OpenReceived(ctx context.Context, transferID string) error {
	path, err := b.receivedFile(ctx, transferID)
	if err != nil {
		return err
	}
	if !desktop.CanOpen(path) {
		return desktop.ErrOpenBlocked
	}
	return b.node.desktop.Open(path)
}

func (b *nodeWebBackend) RevealReceived(ctx context.Context, transferID string) error {
	path, err := b.receivedFile(ctx, transferID)
	if err != nil {
		return err
	}
	return b.node.desktop.Reveal(path)
}

func (b *nodeWebBackend) SharedDir() string {
	return b.node.Config().Dirs.Shared
}

func (b *nodeWebBackend) ListShared() ([]protocol.FileMeta, error) {
	files, err := security.ListSharedFiles(b.SharedDir())
	if err != nil {
		return nil, err
	}
	if files == nil {
		files = []protocol.FileMeta{}
	}
	return files, nil
}

func (b *nodeWebBackend) DeleteShared(relPath string) (bool, error) {
	path, err := security.ResolveSafeFilePath(b.SharedDir(), relPath)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, web.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%w: %q is not a file", security.ErrInvalidPath, relPath)
	}
	return b.node.desktop.Delete(path)
}

func (b *nodeWebBackend) RevealShared() error {
	return b.node.desktop.OpenFolder(b.SharedDir())
}
