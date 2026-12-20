package transfer

import (
	"context"
	"time"

	"lanshare/internal/model"
)

func (s *Supervisor) transitionToHandshaking(transferID string) {
	job, ok := s.cfg.Store.GetTransfer(transferID)
	if !ok {
		return
	}
	now := time.Now().UTC()
	if job.State == model.StateQueued || job.State == model.StateAwaitingAccept || job.State == model.StateRetrying {
		_, _ = s.cfg.Store.UpdateTransferState(transferID, model.StateHandshaking, "", now)
	}
}

func (s *Supervisor) waitRetryBackoff(ctx context.Context, transferID string, retryNum int, reason string) bool {
	delay := s.policy.BackoffDuration(retryNum)
	now := time.Now().UTC()
	if job, ok := s.cfg.Store.GetTransfer(transferID); ok {
		if job.State == model.StateHandshaking || job.State == model.StateTransferring {
			if updated, err := s.cfg.Store.UpdateTransferState(transferID, model.StateRetrying, reason, now); err == nil && s.cfg.OnProgress != nil {
				s.cfg.OnProgress(model.ProgressEvent{
					TransferID:       transferID,
					WorkerPID:        updated.WorkerPID,
					State:            model.StateRetrying,
					BytesTransferred: updated.BytesTransferred,
					TotalBytes:       updated.FileSize,
					Timestamp:        now,
				})
			}
		}
	}
	s.cfg.Logger.Info("scheduling parent-owned transfer retry",
		"transfer_id", transferID,
		"retry", retryNum,
		"backoff", delay.String(),
		"reason", reason,
	)
	if s.cfg.OnRetry != nil {
		s.cfg.OnRetry(transferID, retryNum, delay, reason)
	}
	return sleepWithContext(ctx, delay) == nil
}
