package transfer

import (
	"context"
	"net"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/syncstate"
)

func (s *Supervisor) handleIncomingPushOffer(
	ctx context.Context,
	conn net.Conn,
	remoteHello protocol.HelloMsg,
	offer protocol.PushOfferMsg,
) {
	if strings.TrimSpace(offer.TransferID) == "" {
		_ = writeReject(ctx, conn, "", "INVALID_TRANSFER_ID")
		return
	}
	if err := offer.File.Validate(); err != nil {
		_ = writeReject(ctx, conn, offer.TransferID, "INVALID_FILE_META")
		return
	}
	if err := security.ValidateFileSize(offer.File.Size, security.DefaultMaxFileSize); err != nil {
		_ = writeReject(ctx, conn, offer.TransferID, "FILE_TOO_LARGE")
		return
	}

	// Check if this incoming PUSH_OFFER matches an existing resumable .part + .meta.json
	// for the exact same (TransferID, Size, ModTimeUnix). If so, auto-accept with the
	// existing offset instead of re-prompting the human.
	resume := inspectResumePart(ctx, s.cfg.Dirs.Downloads, offer.File.RelPath, offer.TransferID, offer.File.Size, offer.File.ModTimeUnix)

	var acceptOffset int64
	autoAccepted := false

	switch {
	case resume.matched && resume.offset > 0:
		acceptOffset = resume.offset
		autoAccepted = true
		s.cfg.Logger.Info("auto-accepting resumed push offer from existing .part",
			"transfer_id", offer.TransferID,
			"file", offer.File.Name,
			"offset", acceptOffset,
		)
		if err := writeAccept(ctx, conn, offer.TransferID, acceptOffset); err != nil {
			return
		}

	case resume.sameTransferBad:
		// Existing .part belongs to this TransferID, but Size or ModTimeUnix changed -> reject.
		s.cfg.Logger.Warn("rejecting push resume due to metadata mismatch",
			"transfer_id", offer.TransferID,
			"err", resume.err,
		)
		_ = writeReject(ctx, conn, offer.TransferID, "RESUME_META_MISMATCH")
		return

	case s.matchesAcceptedPush(offer.TransferID, offer.File):
		// Previously human-accepted TransferID restarting cleanly from offset 0 (e.g. after hash mismatch).
		acceptOffset = 0
		autoAccepted = true
		s.cfg.Logger.Info("auto-accepting restarted push offer at offset 0",
			"transfer_id", offer.TransferID,
			"file", offer.File.Name,
		)
		if err := writeAccept(ctx, conn, offer.TransferID, 0); err != nil {
			return
		}
	}

	if !autoAccepted {
		dec, err := HandlePushOffer(ctx, conn, offer, s.cfg.OfferTTL, func(inc model.IncomingOffer) (<-chan OfferDecision, func(), error) {
			stateCh, regErr := s.cfg.Store.RegisterOffer(inc)
			if regErr != nil {
				return nil, nil, regErr
			}
			if s.cfg.OnOffer != nil {
				s.cfg.OnOffer(inc)
			}
			outCh := make(chan OfferDecision, 1)
			go func() {
				defer close(outCh)
				if sd, ok := <-stateCh; ok {
					outCh <- OfferDecision{
						Accepted: sd.Status == model.OfferAccepted,
						Offset:   sd.Offset,
						Reason:   sd.Reason,
					}
				}
			}()
			cleanup := func() {
				if s.cfg.Store.CancelOfferOnDisconnect(inc.TransferID) && s.cfg.OnOffer != nil {
					expired := inc
					expired.Status = model.OfferExpired
					s.cfg.OnOffer(expired)
				}
			}
			return outCh, cleanup, nil
		})
		if err != nil || !dec.Accepted {
			return
		}
		acceptOffset = dec.Offset
		s.rememberAcceptedPush(offer.TransferID, offer.File)
	}

	remoteIP := remoteHostFromConn(conn)
	now := time.Now().UTC()
	job, err := model.NewTransferJob(
		offer.TransferID,
		model.DirectionRecv,
		model.KindPush,
		remoteHello.PeerID,
		remoteHello.Name,
		conn.RemoteAddr().String(),
		offer.File.Name,
		offer.File.Size,
		now,
	)
	if err != nil {
		s.sendControlErr(ctx, conn, offer.TransferID, "INTERNAL", err.Error())
		return
	}
	if err := s.prepareServerTransferJob(job); err != nil {
		s.sendControlErr(ctx, conn, offer.TransferID, "DUPLICATE_TRANSFER", err.Error())
		return
	}
	_, _ = s.cfg.Store.UpdateTransferState(offer.TransferID, model.StateHandshaking, "", now)

	token, err := protocol.GenerateToken()
	if err != nil {
		s.failPreSpawnTransfer(ctx, offer.TransferID, err.Error())
		s.sendControlErr(ctx, conn, offer.TransferID, "INTERNAL", err.Error())
		return
	}

	aw, err := s.spawnManagedWorker(ctx, protocol.ParentCommand{
		Type:             protocol.IPCCommandRun,
		Role:             protocol.WorkerRoleListen,
		Direction:        protocol.WorkerDirReceive,
		TransferID:       offer.TransferID,
		Offset:           acceptOffset,
		PeerAddr:         remoteIP,
		Token:            token,
		FileRelPath:      offer.File.RelPath,
		Size:             offer.File.Size,
		ModTimeUnix:      offer.File.ModTimeUnix,
		ExpectedSHA256:   offer.File.SHA256,
		DataDir:          s.cfg.Dirs.Root,
		ConnectTimeoutMS: int(s.cfg.WorkerConnectTimeout.Milliseconds()),
	}, false, false)
	if err != nil {
		s.failPreSpawnTransfer(ctx, offer.TransferID, err.Error())
		s.sendControlErr(ctx, conn, offer.TransferID, "WORKER_SPAWN_FAILED", err.Error())
		return
	}

	port, ok := s.waitForWorkerPort(ctx, aw)
	if !ok {
		s.sendControlErr(ctx, conn, offer.TransferID, "WORKER_FAILED", "receive worker failed before listening")
		return
	}

	_ = setWriteDeadline(ctx, conn, DefaultControlTimeout)
	if err := protocol.WriteJSONFrame(conn, protocol.MsgRedirect, protocol.RedirectMsg{
		TransferID: offer.TransferID,
		Port:       port,
		Token:      token,
		Offset:     acceptOffset,
		File:       offer.File,
	}); err != nil {
		s.cfg.Logger.Warn("failed to write PUSH REDIRECT", "transfer_id", offer.TransferID, "err", err)
		_, _ = s.CancelTransfer(offer.TransferID)
	}
}

// AcceptOffer accepts a pending incoming PUSH_OFFER, choosing the existing validated
// .part offset if one matches (or 0 otherwise).
func (s *Supervisor) AcceptOffer(ctx context.Context, transferID string) (model.IncomingOffer, error) {
	offer, ok := s.cfg.Store.GetOffer(transferID)
	if !ok {
		return model.IncomingOffer{}, syncstate.ErrOfferNotFound
	}
	var offset int64
	if offer.FileName != "" && offer.FileSize > 0 {
		// Check if a matching .part exists for this exact TransferID.
		res := inspectResumePart(ctx, s.cfg.Dirs.Downloads, offer.FileName, offer.TransferID, offer.FileSize, 0)
		if res.matched {
			offset = res.offset
		}
	}
	return s.cfg.Store.ResolveOffer(transferID, syncstate.OfferDecision{
		TransferID: transferID,
		Status:     model.OfferAccepted,
		Offset:     offset,
	})
}

// RejectOffer declines a pending incoming PUSH_OFFER.
func (s *Supervisor) RejectOffer(transferID, reason string) (model.IncomingOffer, error) {
	if reason == "" {
		reason = "USER_REJECTED"
	}
	return s.cfg.Store.ResolveOffer(transferID, syncstate.OfferDecision{
		TransferID: transferID,
		Status:     model.OfferRejected,
		Reason:     reason,
	})
}

func (s *Supervisor) rememberAcceptedPush(transferID string, meta protocol.FileMeta) {
	s.mu.Lock()
	s.acceptedPush[transferID] = meta
	s.mu.Unlock()
}

func (s *Supervisor) forgetAcceptedPush(transferID string) {
	s.mu.Lock()
	delete(s.acceptedPush, transferID)
	s.mu.Unlock()
}

func (s *Supervisor) matchesAcceptedPush(transferID string, meta protocol.FileMeta) bool {
	s.mu.Lock()
	prev, ok := s.acceptedPush[transferID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	return prev.RelPath == meta.RelPath && prev.Size == meta.Size && prev.ModTimeUnix == meta.ModTimeUnix
}
