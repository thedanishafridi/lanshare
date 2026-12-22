package transfer

import (
	"context"
	"time"

	"lanshare/internal/model"
)

func (s *Supervisor) finalizeCompleted(transferID string, out attemptOutcome) model.TransferJob {
	now := time.Now().UTC()
	job, ok := s.cfg.Store.GetTransfer(transferID)
	if !ok {
		return model.TransferJob{TransferID: transferID, State: model.StateCompleted, SHA256: out.sha256, Verified: true}
	}
	if job.State == model.StateQueued || job.State == model.StateAwaitingAccept {
		_, _ = s.cfg.Store.UpdateTransferState(transferID, model.StateHandshaking, "", now)
		job.State = model.StateHandshaking
	}
	if job.State == model.StateHandshaking || job.State == model.StateRetrying {
		_, _ = s.cfg.Store.UpdateTransferState(transferID, model.StateTransferring, "", now)
		job.State = model.StateTransferring
	}
	if job.State == model.StateTransferring {
		_, _ = s.cfg.Store.UpdateTransferState(transferID, model.StateVerifying, "", now)
	}
	finalJob, err := s.cfg.Store.ApplyProgress(model.ProgressEvent{
		TransferID:       transferID,
		WorkerPID:        out.workerPID,
		State:            model.StateCompleted,
		BytesTransferred: out.bytesDone,
		TotalBytes:       out.totalBytes,
		SHA256:           out.sha256,
		Verified:         !out.unverified,
		Timestamp:        now,
	})
	if err != nil {
		if cur, ok := s.cfg.Store.GetTransfer(transferID); ok {
			finalJob = cur
		}
	}
	if finalJob.Direction == model.DirectionRecv {
		finalJob.FilePath = out.finalRel
	}
	rec := finalJob.ToHistoryRecord()
	s.appendHistoryBestEffort(rec)
	if s.cfg.OnTransferDone != nil {
		s.cfg.OnTransferDone(finalJob, rec)
	}
	return finalJob
}

func (s *Supervisor) finalizeTransfer(transferID string, termState model.TransferState, reason string) model.TransferJob {
	now := time.Now().UTC()
	finalJob, err := s.cfg.Store.UpdateTransferState(transferID, termState, reason, now)
	if err != nil {
		if cur, ok := s.cfg.Store.GetTransfer(transferID); ok {
			finalJob = cur
		}
	}
	if finalJob.State.IsTerminal() {
		rec := finalJob.ToHistoryRecord()
		s.appendHistoryBestEffort(rec)
		if s.cfg.OnTransferDone != nil {
			s.cfg.OnTransferDone(finalJob, rec)
		}
	}
	return finalJob
}

func (s *Supervisor) failPreSpawnTransfer(ctx context.Context, transferID, reason string) {
	s.finalizeTransfer(transferID, model.StateFailed, reason)
}

func (s *Supervisor) appendHistoryBestEffort(rec model.HistoryRecord) {
	if s.cfg.History == nil || !rec.State.IsTerminal() {
		return
	}
	histCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.cfg.History.Append(histCtx, rec); err != nil {
		s.cfg.Logger.Warn("failed to append transfer history", "transfer_id", rec.TransferID, "err", err)
	}
}
