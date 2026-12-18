package transfer

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/syncstate"
)

func (s *Supervisor) localHello() protocol.HelloMsg {
	s.mu.Lock()
	port := s.tcpPort
	s.mu.Unlock()
	if port <= 0 {
		port = 1
	}
	return protocol.HelloMsg{
		PeerID:  s.cfg.PeerID,
		Name:    s.cfg.Name,
		TCPPort: port,
		Version: protocol.ProtocolVersion,
	}
}

// learnPeerName records the name a peer announced in HELLO on the manual peer
// registered for peerAddr, so manual peers stop showing their address as a name.
func (s *Supervisor) learnPeerName(peerAddr string, hello protocol.HelloMsg) {
	rec, ok := s.cfg.Store.RenameManualPeer(peerAddr, hello.Name)
	if ok && s.cfg.OnPeerNamed != nil {
		s.cfg.OnPeerNamed(rec)
	}
}

// helloPeer exchanges HELLO on an outbound conn to peerAddr, learning the peer's name.
func (s *Supervisor) helloPeer(ctx context.Context, conn net.Conn, peerAddr string) error {
	remote, err := ExchangeHello(ctx, conn, s.localHello())
	if err != nil {
		return err
	}
	s.learnPeerName(peerAddr, remote)
	return nil
}

// ProbePeer dials peerAddr and completes a HELLO exchange so a manual peer learns its name.
func (s *Supervisor) ProbePeer(ctx context.Context, peerAddr string) error {
	conn, err := (&net.Dialer{Timeout: DefaultControlTimeout}).DialContext(ctx, "tcp", peerAddr)
	if err != nil {
		return fmt.Errorf("dial peer %q: %w", peerAddr, err)
	}
	defer conn.Close()
	return s.helloPeer(ctx, conn, peerAddr)
}

func (s *Supervisor) handleControlConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	remoteHello, err := ExchangeHello(ctx, conn, s.localHello())
	if err != nil {
		s.cfg.Logger.Debug("control HELLO failed", "remote", conn.RemoteAddr().String(), "err", err)
		return
	}
	s.learnPeerName(net.JoinHostPort(remoteHostFromConn(conn), strconv.Itoa(remoteHello.TCPPort)), remoteHello)

	if err := setReadDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return
	}
	frame, err := protocol.ReadFrame(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		s.cfg.Logger.Debug("control read initial request failed", "peer_id", remoteHello.PeerID, "err", err)
		return
	}

	switch frame.Type {
	case protocol.MsgListReq:
		if err := ServeListResponse(ctx, conn, s.cfg.PeerID, s.cfg.Name, s.cfg.Indexer); err != nil {
			s.cfg.Logger.Debug("ServeListResponse failed", "peer_id", remoteHello.PeerID, "err", err)
		}

	case protocol.MsgPullReq:
		var req protocol.PullReqMsg
		if err := protocol.DecodeJSONPayload(frame, &req); err != nil {
			s.sendControlErr(ctx, conn, "", "BAD_REQUEST", err.Error())
			return
		}
		s.handleIncomingPull(ctx, conn, remoteHello, req)

	case protocol.MsgPushOffer:
		var offer protocol.PushOfferMsg
		if err := protocol.DecodeJSONPayload(frame, &offer); err != nil {
			s.sendControlErr(ctx, conn, "", "BAD_REQUEST", err.Error())
			return
		}
		s.handleIncomingPushOffer(ctx, conn, remoteHello, offer)

	default:
		s.sendControlErr(ctx, conn, "", "UNEXPECTED_FRAME", fmt.Sprintf("unsupported request %s", frame.Type))
	}
}

func (s *Supervisor) handleIncomingPull(
	ctx context.Context,
	conn net.Conn,
	remoteHello protocol.HelloMsg,
	req protocol.PullReqMsg,
) {
	if strings.TrimSpace(req.TransferID) == "" {
		req.TransferID = model.MustNewUUID()
	}
	meta, _, err := s.cfg.Indexer.StatFile(req.RelPath)
	if err != nil {
		s.sendControlErr(ctx, conn, req.TransferID, "NOT_FOUND", err.Error())
		return
	}
	if req.Offset < 0 || req.Offset > meta.Size {
		s.sendControlErr(ctx, conn, req.TransferID, "INVALID_OFFSET", "offset out of range")
		return
	}

	remoteIP := remoteHostFromConn(conn)
	now := time.Now().UTC()
	job, err := model.NewTransferJob(
		req.TransferID,
		model.DirectionSend,
		model.KindPull,
		remoteHello.PeerID,
		remoteHello.Name,
		conn.RemoteAddr().String(),
		meta.Name,
		meta.Size,
		now,
	)
	if err != nil {
		s.sendControlErr(ctx, conn, req.TransferID, "INTERNAL", err.Error())
		return
	}
	if err := s.prepareServerTransferJob(job); err != nil {
		s.sendControlErr(ctx, conn, req.TransferID, "DUPLICATE_TRANSFER", err.Error())
		return
	}

	// Gate EVERY send-direction worker with the upload semaphore.
	if err := s.cfg.Store.SendSemaphore().Acquire(ctx); err != nil {
		s.failPreSpawnTransfer(ctx, req.TransferID, "upload semaphore wait cancelled: "+err.Error())
		s.sendControlErr(ctx, conn, req.TransferID, "BUSY", err.Error())
		return
	}

	token, err := protocol.GenerateToken()
	if err != nil {
		_ = s.cfg.Store.SendSemaphore().Release()
		s.failPreSpawnTransfer(ctx, req.TransferID, err.Error())
		s.sendControlErr(ctx, conn, req.TransferID, "INTERNAL", err.Error())
		return
	}

	_, _ = s.cfg.Store.UpdateTransferState(req.TransferID, model.StateHandshaking, "", time.Now().UTC())

	aw, err := s.spawnManagedWorker(ctx, protocol.ParentCommand{
		Type:             protocol.IPCCommandRun,
		Role:             protocol.WorkerRoleListen,
		Direction:        protocol.WorkerDirSend,
		TransferID:       req.TransferID,
		Offset:           req.Offset,
		PeerAddr:         remoteIP,
		Token:            token,
		FileRelPath:      meta.RelPath,
		Size:             meta.Size,
		ModTimeUnix:      meta.ModTimeUnix,
		DataDir:          s.cfg.Dirs.Root,
		ConnectTimeoutMS: int(s.cfg.WorkerConnectTimeout.Milliseconds()),
	}, true, false)
	if err != nil {
		_ = s.cfg.Store.SendSemaphore().Release()
		s.failPreSpawnTransfer(ctx, req.TransferID, err.Error())
		s.sendControlErr(ctx, conn, req.TransferID, "WORKER_SPAWN_FAILED", err.Error())
		return
	}

	port, ok := s.waitForWorkerPort(ctx, aw)
	if !ok {
		s.sendControlErr(ctx, conn, req.TransferID, "WORKER_FAILED", "worker failed before listening")
		return
	}

	_ = setWriteDeadline(ctx, conn, DefaultControlTimeout)
	if err := protocol.WriteJSONFrame(conn, protocol.MsgRedirect, protocol.RedirectMsg{
		TransferID: req.TransferID,
		Port:       port,
		Token:      token,
		Offset:     req.Offset,
		File:       meta,
	}); err != nil {
		s.cfg.Logger.Warn("failed to write PULL REDIRECT", "transfer_id", req.TransferID, "err", err)
		_, _ = s.CancelTransfer(req.TransferID)
	}
}

// ListPeerFiles dials peerAddr, exchanges HELLO, and requests its validated relative file list.
func (s *Supervisor) ListPeerFiles(ctx context.Context, peerAddr string) (protocol.ListRespMsg, error) {
	conn, err := (&net.Dialer{Timeout: DefaultControlTimeout}).DialContext(ctx, "tcp", peerAddr)
	if err != nil {
		return protocol.ListRespMsg{}, fmt.Errorf("dial peer %q: %w", peerAddr, err)
	}
	defer conn.Close()

	if err := s.helloPeer(ctx, conn, peerAddr); err != nil {
		return protocol.ListRespMsg{}, err
	}
	return RequestFileList(ctx, conn)
}

func (s *Supervisor) prepareServerTransferJob(job model.TransferJob) error {
	s.mu.Lock()
	_, workerRunning := s.active[job.TransferID]
	s.mu.Unlock()
	if workerRunning {
		return syncstate.ErrTransferExists
	}

	if existing, ok := s.cfg.Store.GetTransfer(job.TransferID); ok {
		// Allow reusing the same TransferID when the peer retries after a prior failed attempt.
		if !existing.CreatedAt.IsZero() {
			job.CreatedAt = existing.CreatedAt
		}
		s.cfg.Store.RemoveTransfer(job.TransferID)
	}
	return s.cfg.Store.AddTransfer(job)
}

func (s *Supervisor) sendControlErr(ctx context.Context, conn net.Conn, transferID, code, msg string) {
	_ = setWriteDeadline(ctx, conn, DefaultControlTimeout)
	_ = protocol.WriteJSONFrame(conn, protocol.MsgErr, protocol.ErrMsg{
		TransferID: transferID,
		Code:       code,
		Message:    msg,
	})
}

func remoteHostFromConn(conn net.Conn) string {
	if conn == nil || conn.RemoteAddr() == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(conn.RemoteAddr().String())
	if err != nil {
		return conn.RemoteAddr().String()
	}
	return host
}
