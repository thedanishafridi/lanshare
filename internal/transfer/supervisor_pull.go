package transfer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path"
	"strconv"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
)

// StartPull initiates a PULL download from peerAddr for relPath with parent-owned retry,
// resume offset detection, and one-time restart on SHA-256 verification failure.
func (s *Supervisor) StartPull(
	ctx context.Context,
	peerAddr, peerID, peerName, relPath string,
) (model.TransferJob, <-chan model.TransferJob, error) {
	return s.StartPullWithOptions(ctx, PullOptions{
		PeerAddr: peerAddr,
		PeerID:   peerID,
		PeerName: peerName,
		RelPath:  relPath,
	})
}

// StartPullWithOptions initiates or resumes a PULL download using a stable TransferID
// across all parent-owned retry attempts.
func (s *Supervisor) StartPullWithOptions(
	ctx context.Context,
	opts PullOptions,
) (model.TransferJob, <-chan model.TransferJob, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normRel, err := security.ValidateListingRelPath(opts.RelPath)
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

	// If explicit resume metadata was provided, pre-validate .part + .meta.json before queuing.
	if opts.KnownSize > 0 && opts.StrictResume {
		res := inspectResumePart(ctx, s.cfg.Dirs.Downloads, normRel, transferID, opts.KnownSize, opts.KnownModTimeUnix)
		if res.mismatch {
			return model.TransferJob{}, nil, res.err
		}
	}

	now := time.Now().UTC()
	job, err := model.NewTransferJob(
		transferID,
		model.DirectionRecv,
		model.KindPull,
		opts.PeerID,
		opts.PeerName,
		opts.PeerAddr,
		path.Base(normRel),
		opts.KnownSize,
		now,
	)
	if err != nil {
		return model.TransferJob{}, nil, err
	}
	if err := s.cfg.Store.AddTransfer(job); err != nil {
		return model.TransferJob{}, nil, err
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
		s.runPullRetryLoop(loopCtx, transferID, normRel, opts, firstReadyCh, finalDoneCh)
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

func (s *Supervisor) runPullRetryLoop(
	ctx context.Context,
	transferID, normRel string,
	opts PullOptions,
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

	opts.pin = &peerPin{fingerprint: s.pinFor(opts.PeerID, opts.PeerAddr)}
	knownSize := opts.KnownSize
	knownModTime := opts.KnownModTimeUnix
	hashRestartsUsed := 0
	forceRestartFromZero := false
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

		// Determine safe resume offset from local .part + .meta.json before sending PULL_REQ.
		var offset int64
		if forceRestartFromZero {
			res := inspectResumePart(ctx, s.cfg.Dirs.Downloads, normRel, transferID, knownSize, knownModTime)
			if res.partPath != "" {
				cleanupCorruptPart(ctx, res.partPath, res.metaPath)
			}
			offset = 0
			forceRestartFromZero = false
		} else if knownSize > 0 {
			res := inspectResumePart(ctx, s.cfg.Dirs.Downloads, normRel, transferID, knownSize, knownModTime)
			if res.matched {
				offset = res.offset
			} else if res.mismatch {
				if opts.StrictResume {
					finalJob := s.finalizeTransfer(transferID, model.StateFailed, res.err.Error())
					signalFirst(res.err)
					finalDoneCh <- finalJob
					close(finalDoneCh)
					return
				}
				if res.partPath != "" {
					cleanupCorruptPart(ctx, res.partPath, res.metaPath)
				}
				offset = 0
			}
		}

		s.transitionToHandshaking(transferID)

		redir, nonRetryable, reqErr := s.sendPullRequest(ctx, opts.PeerAddr, transferID, normRel, offset, opts.pin)
		if reqErr != nil {
			if nonRetryable || ctx.Err() != nil || attempt >= maxTotalAttempts {
				termState := model.StateFailed
				if ctx.Err() != nil {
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

		// Learn file metadata from REDIRECT for subsequent resume attempts and Store snapshot.
		if redir.File.Size > 0 {
			knownSize = redir.File.Size
			knownModTime = redir.File.ModTimeUnix
			_, _ = s.cfg.Store.ApplyProgress(model.ProgressEvent{
				TransferID:       transferID,
				TotalBytes:       redir.File.Size,
				BytesTransferred: redir.Offset,
				Timestamp:        time.Now().UTC(),
			})
		}

		peerHost, _, err := net.SplitHostPort(opts.PeerAddr)
		if err != nil {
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
			Direction:        protocol.WorkerDirReceive,
			TransferID:       transferID,
			Offset:           redir.Offset,
			PeerAddr:         dataAddr,
			PeerFingerprint:  opts.pin.get(),
			Token:            redir.Token,
			FileRelPath:      normRel,
			Size:             redir.File.Size,
			ModTimeUnix:      redir.File.ModTimeUnix,
			ExpectedSHA256:   redir.File.SHA256,
			DataDir:          s.cfg.Dirs.Root,
			ConnectTimeoutMS: int(s.cfg.WorkerConnectTimeout.Milliseconds()),
		}, false, true)
		if spawnErr != nil {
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

		// First worker spawned cleanly -> unblock StartPull caller with WorkerPID populated.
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
			// Delete .part + .meta.json and restart ONCE from offset 0; fail on 2nd mismatch.
			res := inspectResumePart(ctx, s.cfg.Dirs.Downloads, normRel, transferID, knownSize, knownModTime)
			if res.partPath != "" {
				cleanupCorruptPart(ctx, res.partPath, res.metaPath)
			}
			if hashRestartsUsed < s.policy.MaxHashRestarts {
				hashRestartsUsed++
				forceRestartFromZero = true
				// Ensure the one-time hash restart gets an attempt even if near MaxAttempts.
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
			// Transient disconnect or non-zero worker exit: retry with backoff & resume from .part.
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

func (s *Supervisor) sendPullRequest(
	ctx context.Context,
	peerAddr, transferID, normRel string,
	offset int64,
	pin *peerPin,
) (protocol.RedirectMsg, bool, error) {
	conn, err := s.dialControl(ctx, peerAddr, pin)
	if err != nil {
		return protocol.RedirectMsg{}, false, err
	}
	defer conn.Close()

	if _, err := s.helloPeer(ctx, conn, peerAddr); err != nil {
		return protocol.RedirectMsg{}, false, err
	}

	if err := setWriteDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return protocol.RedirectMsg{}, false, err
	}
	if err := protocol.WriteJSONFrame(conn, protocol.MsgPullReq, protocol.PullReqMsg{
		TransferID: transferID,
		RelPath:    normRel,
		Offset:     offset,
	}); err != nil {
		return protocol.RedirectMsg{}, false, fmt.Errorf("write PULL_REQ: %w", err)
	}

	if err := setReadDeadline(ctx, conn, DefaultControlTimeout+s.cfg.WorkerConnectTimeout); err != nil {
		return protocol.RedirectMsg{}, false, err
	}
	frame, err := protocol.ReadFrame(conn)
	if err != nil {
		return protocol.RedirectMsg{}, false, fmt.Errorf("read PULL REDIRECT: %w", err)
	}
	if frame.Type == protocol.MsgErr {
		var errMsg protocol.ErrMsg
		if decErr := protocol.DecodeJSONPayload(frame, &errMsg); decErr == nil {
			nonRetry := errMsg.Code == "NOT_FOUND" || errMsg.Code == "INVALID_OFFSET" || errMsg.Code == "RESUME_META_MISMATCH"
			return protocol.RedirectMsg{}, nonRetry, fmt.Errorf("pull rejected [%s]: %s", errMsg.Code, errMsg.Message)
		}
		return protocol.RedirectMsg{}, false, errors.New("pull rejected by peer")
	}
	if frame.Type != protocol.MsgRedirect {
		return protocol.RedirectMsg{}, false, fmt.Errorf("%w: expected REDIRECT, got %s", ErrUnexpectedFrame, frame.Type)
	}

	var redir protocol.RedirectMsg
	if err := protocol.DecodeJSONPayload(frame, &redir); err != nil {
		return protocol.RedirectMsg{}, false, err
	}
	if redir.TransferID != transferID {
		return protocol.RedirectMsg{}, false, fmt.Errorf("redirect transfer_id mismatch: %q != %q", redir.TransferID, transferID)
	}
	return redir, false, nil
}
