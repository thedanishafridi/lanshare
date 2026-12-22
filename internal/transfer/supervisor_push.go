package transfer

import (
	"context"
	"fmt"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
)

// StartPush sends a PUSH_OFFER for a local file in outbox/ (or shared/), with parent-owned
// retry and upload SendSemaphore gating.
func (s *Supervisor) StartPush(
	ctx context.Context,
	peerAddr, peerID, peerName, fileRelPath string,
) (model.TransferJob, <-chan model.TransferJob, error) {
	return s.StartPushWithOptions(ctx, PushOptions{
		PeerAddr:    peerAddr,
		PeerID:      peerID,
		PeerName:    peerName,
		FileRelPath: fileRelPath,
	})
}

// StartPushWithOptions initiates or resumes a PUSH transfer using a stable TransferID
// across all parent-owned retry attempts.
func (s *Supervisor) StartPushWithOptions(
	ctx context.Context,
	opts PushOptions,
) (model.TransferJob, <-chan model.TransferJob, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	meta, err := s.statPushSource(opts.FileRelPath)
	if err != nil {
		return model.TransferJob{}, nil, err
	}

	transferID := strings.TrimSpace(opts.TransferID)
	if transferID == "" {
		transferID, err = model.NewUUID()
		if err != nil {
			return model.TransferJob{}, nil, err
		}
	}

	// The send worker reads localPath; the peer is told meta.RelPath.
	localPath := meta.RelPath
	var batchInfo model.BatchInfo
	if opts.batch != nil {
		meta.RelPath = opts.batch.batch.manifest[opts.batch.index].RelPath
		meta.Name = path.Base(meta.RelPath)
		batchInfo = opts.batch.batch.info
		batchInfo.BatchIndex = opts.batch.index + 1
	}

	now := time.Now().UTC()
	job, err := model.NewTransferJob(
		transferID,
		model.DirectionSend,
		model.KindPush,
		opts.PeerID,
		opts.PeerName,
		opts.PeerAddr,
		meta.Name,
		meta.Size,
		now,
	)
	if err != nil {
		return model.TransferJob{}, nil, err
	}
	job.BatchInfo = batchInfo
	if err := s.cfg.Store.AddTransfer(job); err != nil {
		return model.TransferJob{}, nil, err
	}
	job, _ = s.cfg.Store.UpdateTransferState(transferID, model.StateAwaitingAccept, "", now)

	opts.pin = &peerPin{fingerprint: s.pinFor(opts.PeerID, opts.PeerAddr)}
	if opts.batch != nil {
		opts.pin = &opts.batch.batch.pin
	}

	loopCtx, cancelLoop := context.WithCancel(s.baseContext(ctx))
	s.mu.Lock()
	s.retryCancels[transferID] = cancelLoop
	s.mu.Unlock()

	finalDoneCh := make(chan model.TransferJob, 1)
	firstReadyCh := make(chan error, 1)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			cancelLoop()
			s.mu.Lock()
			delete(s.retryCancels, transferID)
			s.mu.Unlock()
		}()
		s.runPushRetryLoop(loopCtx, transferID, localPath, meta, opts, firstReadyCh, finalDoneCh)
	}()

	var firstErr error
	select {
	case firstErr = <-firstReadyCh:
	case <-ctx.Done():
		cancelLoop()
		firstErr = ctx.Err()
	}
	if firstErr != nil {
		return model.TransferJob{}, nil, firstErr
	}
	if updated, ok := s.cfg.Store.GetTransfer(transferID); ok {
		job = updated
	}
	return job, finalDoneCh, nil
}

func (s *Supervisor) runPushRetryLoop(
	ctx context.Context,
	transferID, localPath string,
	meta protocol.FileMeta,
	opts PushOptions,
	firstReadyCh chan<- error,
	finalDoneCh chan<- model.TransferJob,
) {
	var firstSignalled bool
	signalFirst := func(err error) {
		if !firstSignalled {
			firstSignalled = true
			firstReadyCh <- err
		}
	}

	hashRestartsUsed := 0
	maxTotalAttempts := s.policy.MaxAttempts
	if maxTotalAttempts < s.policy.MaxHashRestarts+1 {
		maxTotalAttempts = s.policy.MaxHashRestarts + 1
	}

	var retryCount int
	for attempt := 1; attempt <= maxTotalAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			finalJob := s.finalizeTransfer(transferID, model.StateCancelled, "cancelled")
			signalFirst(err)
			finalDoneCh <- finalJob
			close(finalDoneCh)
			return
		}

		dec, redir, nonRetryable, reqErr := s.negotiatePushOffer(ctx, opts.PeerAddr, transferID, meta, opts.batch, opts.pin)
		s.noteBatchAnswer(opts.batch, dec)
		if reqErr != nil {
			if nonRetryable || ctx.Err() != nil || attempt >= maxTotalAttempts {
				termState := model.StateFailed
				if !dec.Accepted && (dec.Reason == "USER_REJECTED" || dec.Reason == reasonBatchCancelled) {
					termState = model.StateCancelled
				} else if ctx.Err() != nil {
					termState = model.StateCancelled
				}
				finalJob := s.finalizeTransfer(transferID, termState, reqErr.Error())
				if attempt == 1 && nonRetryable {
					signalFirst(reqErr)
				} else {
					signalFirst(nil)
				}
				finalDoneCh <- finalJob
				close(finalDoneCh)
				return
			}
			signalFirst(nil)
			retryCount++
			if !s.waitRetryBackoff(ctx, transferID, retryCount, reqErr.Error()) {
				finalJob := s.finalizeTransfer(transferID, model.StateCancelled, "cancelled during backoff")
				finalDoneCh <- finalJob
				close(finalDoneCh)
				return
			}
			continue
		}

		s.transitionToHandshaking(transferID)

		// Gate EVERY send-direction worker with the upload semaphore.
		if err := s.cfg.Store.SendSemaphore().Acquire(ctx); err != nil {
			finalJob := s.finalizeTransfer(transferID, model.StateCancelled, "upload semaphore wait cancelled: "+err.Error())
			signalFirst(err)
			finalDoneCh <- finalJob
			close(finalDoneCh)
			return
		}

		peerHost, _, err := net.SplitHostPort(opts.PeerAddr)
		if err != nil {
			_ = s.cfg.Store.SendSemaphore().Release()
			finalJob := s.finalizeTransfer(transferID, model.StateFailed, err.Error())
			signalFirst(err)
			finalDoneCh <- finalJob
			close(finalDoneCh)
			return
		}
		dataAddr := net.JoinHostPort(peerHost, strconv.Itoa(redir.Port))

		aw, spawnErr := s.spawnManagedWorker(ctx, protocol.ParentCommand{
			Type:             protocol.IPCCommandRun,
			Role:             protocol.WorkerRoleDial,
			Direction:        protocol.WorkerDirSend,
			TransferID:       transferID,
			Offset:           dec.Offset,
			PeerAddr:         dataAddr,
			PeerFingerprint:  opts.pin.get(),
			Token:            redir.Token,
			FileRelPath:      localPath,
			Size:             meta.Size,
			ModTimeUnix:      meta.ModTimeUnix,
			DataDir:          s.cfg.Dirs.Root,
			ConnectTimeoutMS: int(s.cfg.WorkerConnectTimeout.Milliseconds()),
		}, true, true)
		if spawnErr != nil {
			_ = s.cfg.Store.SendSemaphore().Release()
			if attempt >= maxTotalAttempts || ctx.Err() != nil {
				finalJob := s.finalizeTransfer(transferID, model.StateFailed, spawnErr.Error())
				signalFirst(spawnErr)
				finalDoneCh <- finalJob
				close(finalDoneCh)
				return
			}
			signalFirst(nil)
			retryCount++
			if !s.waitRetryBackoff(ctx, transferID, retryCount, spawnErr.Error()) {
				finalJob := s.finalizeTransfer(transferID, model.StateCancelled, "cancelled during backoff")
				finalDoneCh <- finalJob
				close(finalDoneCh)
				return
			}
			continue
		}

		signalFirst(nil)

		var outcome attemptOutcome
		select {
		case outcome = <-aw.attemptDoneCh:
		case <-ctx.Done():
			outcome = attemptOutcome{cancelled: true, errMsg: "cancelled"}
		}
		switch {
		case outcome.completed:
			finalJob := s.finalizeCompleted(transferID, outcome)
			finalDoneCh <- finalJob
			close(finalDoneCh)
			return

		case outcome.cancelled || ctx.Err() != nil:
			finalJob := s.finalizeTransfer(transferID, model.StateCancelled, "cancelled")
			finalDoneCh <- finalJob
			close(finalDoneCh)
			return

		case outcome.hashMismatch:
			if hashRestartsUsed < s.policy.MaxHashRestarts {
				hashRestartsUsed++
				if attempt == maxTotalAttempts {
					maxTotalAttempts++
				}
				retryCount++
				if !s.waitRetryBackoff(ctx, transferID, retryCount, "hash_mismatch_restart_from_zero") {
					finalJob := s.finalizeTransfer(transferID, model.StateCancelled, "cancelled during hash restart backoff")
					finalDoneCh <- finalJob
					close(finalDoneCh)
					return
				}
				continue
			}
			finalJob := s.finalizeTransfer(transferID, model.StateFailed, "sha256 checksum mismatch after restart: "+outcome.errMsg)
			finalDoneCh <- finalJob
			close(finalDoneCh)
			return

		default:
			if attempt < maxTotalAttempts {
				retryCount++
				if !s.waitRetryBackoff(ctx, transferID, retryCount, outcome.errMsg) {
					finalJob := s.finalizeTransfer(transferID, model.StateCancelled, "cancelled during retry backoff")
					finalDoneCh <- finalJob
					close(finalDoneCh)
					return
				}
				continue
			}
			finalJob := s.finalizeTransfer(transferID, model.StateFailed, outcome.errMsg)
			finalDoneCh <- finalJob
			close(finalDoneCh)
			return
		}
	}
}

func (s *Supervisor) negotiatePushOffer(
	ctx context.Context,
	peerAddr, transferID string,
	meta protocol.FileMeta,
	batch *pushBatchFile,
	pin *peerPin,
) (OfferDecision, protocol.RedirectMsg, bool, error) {
	conn, err := s.dialControl(ctx, peerAddr, pin)
	if err != nil {
		return OfferDecision{}, protocol.RedirectMsg{}, false, err
	}
	defer conn.Close()

	if _, err := s.helloPeer(ctx, conn, peerAddr); err != nil {
		return OfferDecision{}, protocol.RedirectMsg{}, false, err
	}

	dec, err := SendPushOffer(ctx, conn, protocol.PushOfferMsg{
		TransferID: transferID,
		SenderID:   s.cfg.PeerID,
		SenderName: s.localName(),
		File:       meta,
		TTLSeconds: int(s.cfg.OfferTTL.Seconds()),
		Batch:      s.offerFor(batch),
	}, s.cfg.OfferTTL+5*time.Second)
	if err != nil {
		return OfferDecision{}, protocol.RedirectMsg{}, false, err
	}
	if !dec.Accepted {
		return dec, protocol.RedirectMsg{}, true, fmt.Errorf("push offer rejected: %s", dec.Reason)
	}

	if err := setReadDeadline(ctx, conn, DefaultControlTimeout+s.cfg.WorkerConnectTimeout); err != nil {
		return dec, protocol.RedirectMsg{}, false, err
	}
	frame, err := protocol.ReadFrame(conn)
	if err != nil {
		return dec, protocol.RedirectMsg{}, false, fmt.Errorf("read PUSH REDIRECT: %w", err)
	}
	if frame.Type != protocol.MsgRedirect {
		return dec, protocol.RedirectMsg{}, false, fmt.Errorf("%w: expected REDIRECT, got %s", ErrUnexpectedFrame, frame.Type)
	}
	var redir protocol.RedirectMsg
	if err := protocol.DecodeJSONPayload(frame, &redir); err != nil {
		return dec, protocol.RedirectMsg{}, false, err
	}
	return dec, redir, false, nil
}

func (s *Supervisor) statPushSource(relPath string) (protocol.FileMeta, error) {
	normRel, err := security.ValidateListingRelPath(relPath)
	if err != nil {
		return protocol.FileMeta{}, err
	}
	for _, root := range []string{s.cfg.Dirs.Outbox, s.cfg.Dirs.Shared} {
		fullPath, resErr := security.ResolveSafeFilePath(root, normRel)
		if resErr != nil {
			continue
		}
		fi, statErr := os.Stat(fullPath)
		if statErr == nil && !fi.IsDir() {
			return protocol.FileMeta{
				Name:        path.Base(normRel),
				RelPath:     normRel,
				Size:        fi.Size(),
				ModTimeUnix: fi.ModTime().Unix(),
			}, nil
		}
	}
	return protocol.FileMeta{}, fmt.Errorf("push source file %q not found in outbox or shared", normRel)
}
