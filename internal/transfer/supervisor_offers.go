package transfer

import (
	"context"
	"net"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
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

	if offer.Batch != nil {
		s.handleBatchOffer(ctx, conn, remoteHello, offer)
		return
	}

	// Check if this incoming PUSH_OFFER matches an existing resumable .part + .meta.json
	// for the exact same (TransferID, Size, ModTimeUnix). If so, auto-accept with the
	// existing offset instead of re-prompting the human.
	resume := inspectResumePart(ctx, s.cfg.Dirs.Downloads, offer.File.RelPath, offer.TransferID, offer.File.Size, offer.File.ModTimeUnix)

	// Anyone could learn a transfer ID; only the device that began it skips the prompt.
	peer := secure.PeerFingerprint(conn)

	var acceptOffset int64
	autoAccepted := false

	switch {
	case resume.matched && resume.offset > 0 && partOwner(resume.metaPath) == peer:
		acceptOffset = resume.offset
		autoAccepted = true
		s.cfg.Logger.Info("auto-accepting resumed push offer from existing .part",
			"transfer_id", offer.TransferID,
			"file", offer.File.Name,
			"offset", acceptOffset,
		)
		if err := writeAccept(ctx, conn, offer.TransferID, acceptOffset, ""); err != nil {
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

	case s.matchesAcceptedPush(offer.TransferID, peer, offer.File):
		// Previously human-accepted TransferID restarting cleanly from offset 0 (e.g. after hash mismatch).
		acceptOffset = 0
		autoAccepted = true
		s.cfg.Logger.Info("auto-accepting restarted push offer at offset 0",
			"transfer_id", offer.TransferID,
			"file", offer.File.Name,
		)
		if err := writeAccept(ctx, conn, offer.TransferID, 0, ""); err != nil {
			return
		}
	}

	if !autoAccepted {
		dec, err := HandlePushOffer(ctx, conn, offer, s.cfg.OfferTTL, s.offerRegistrar(peer, nil, nil))
		if err != nil || !dec.Accepted {
			return
		}
		acceptOffset = dec.Offset
		s.rememberAcceptedPush(offer.TransferID, peer, offer.File)
	}

	s.startReceive(ctx, conn, remoteHello, offer, acceptOffset, "", model.BatchInfo{})
}

// offerRegistrar publishes a pending offer and relays the user's decision.
// decorate may change the offer before it is shown; onAccept runs after the user
// accepts and before the sender is told. Both may be nil. peer is the fingerprint the
// sender proved; a paired device set to auto-accept is answered without a prompt.
func (s *Supervisor) offerRegistrar(
	peer string,
	decorate func(*model.IncomingOffer),
	onAccept func(*OfferDecision),
) OfferRegistrar {
	return func(inc model.IncomingOffer) (<-chan OfferDecision, func(), error) {
		device, trusted := s.cfg.Trust.Get(peer)
		if trusted && device.AutoAccept {
			dec := OfferDecision{Accepted: true}
			if onAccept != nil {
				onAccept(&dec)
			}
			ch := make(chan OfferDecision, 1)
			ch <- dec
			close(ch)
			return ch, func() {}, nil
		}
		inc.Trusted, inc.NameBorrowed = trusted, s.cfg.Trust.Borrowed(peer, inc.SenderName)
		if decorate != nil {
			decorate(&inc)
		}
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
				dec := OfferDecision{
					Accepted: sd.Status == model.OfferAccepted,
					Offset:   sd.Offset,
					Reason:   sd.Reason,
				}
				if dec.Accepted && onAccept != nil {
					onAccept(&dec)
				}
				outCh <- dec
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
	}
}

// startReceive creates the job for an accepted offer, spawns the receive worker
// and sends REDIRECT. dest is the batch destination relative to downloads.
func (s *Supervisor) startReceive(
	ctx context.Context,
	conn net.Conn,
	remoteHello protocol.HelloMsg,
	offer protocol.PushOfferMsg,
	acceptOffset int64,
	dest string,
	batch model.BatchInfo,
) {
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
	job.BatchInfo = batch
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
		PeerFingerprint:  secure.PeerFingerprint(conn),
		Token:            token,
		FileRelPath:      offer.File.RelPath,
		Size:             offer.File.Size,
		ModTimeUnix:      offer.File.ModTimeUnix,
		ExpectedSHA256:   offer.File.SHA256,
		DataDir:          s.cfg.Dirs.Root,
		ConnectTimeoutMS: int(s.cfg.WorkerConnectTimeout.Milliseconds()),
		DestRelPath:      dest,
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
		// Not CancelTransfer: the sender may retry this batch file.
		_, _ = s.stopTransfer(offer.TransferID)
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
	// A batch offer is named for the whole batch; its parts are matched per file.
	if offer.BatchID == "" && offer.FileName != "" && offer.FileSize > 0 {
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

// acceptedPush is a file the user said yes to, and the device they said it to.
type acceptedPush struct {
	meta protocol.FileMeta
	peer string
}

func (s *Supervisor) rememberAcceptedPush(transferID, peer string, meta protocol.FileMeta) {
	s.mu.Lock()
	s.acceptedPush[transferID] = acceptedPush{meta: meta, peer: peer}
	s.mu.Unlock()
}

func (s *Supervisor) forgetAcceptedPush(transferID string) {
	s.mu.Lock()
	delete(s.acceptedPush, transferID)
	s.mu.Unlock()
}

func (s *Supervisor) matchesAcceptedPush(transferID, peer string, meta protocol.FileMeta) bool {
	s.mu.Lock()
	accepted, ok := s.acceptedPush[transferID]
	s.mu.Unlock()
	if !ok || accepted.peer != peer {
		return false
	}
	prev := accepted.meta
	return prev.RelPath == meta.RelPath && prev.Size == meta.Size && prev.ModTimeUnix == meta.ModTimeUnix
}
