package transfer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/ipc"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/storage"
	"lanshare/internal/syncstate"
)

const (
	defaultWorkerConnectTimeout = 15 * time.Second
	defaultListeningWaitTimeout = 10 * time.Second
	supervisorTickerInterval    = 1 * time.Second
)

// WorkerExec configures the executable, arguments, and environment used to spawn
// child workers. Leaving Executable empty defaults to os.Executable() with "--worker".
type WorkerExec struct {
	Executable string
	Args       []string
	Env        []string
}

// PullOptions configures an outbound PULL transfer with optional resume metadata.
type PullOptions struct {
	TransferID       string
	PeerAddr         string
	PeerID           string
	PeerName         string
	RelPath          string
	KnownSize        int64
	KnownModTimeUnix int64
	StrictResume     bool
}

// PushOptions configures an outbound PUSH transfer with optional stable TransferID.
type PushOptions struct {
	TransferID  string
	PeerAddr    string
	PeerID      string
	PeerName    string
	FileRelPath string
}

// SupervisorConfig configures the parent transfer Supervisor.
type SupervisorConfig struct {
	PeerID               string
	Name                 string
	TCPPort              int
	Dirs                 config.DataDirs
	Store                *syncstate.Store
	Indexer              *storage.SharedIndexer
	History              *storage.HistoryStore
	WorkerExec           WorkerExec
	OfferTTL             time.Duration
	WorkerConnectTimeout time.Duration
	RetryPolicy          RetryPolicy
	Logger               *slog.Logger
	OnOffer              func(model.IncomingOffer)
	OnProgress           func(model.ProgressEvent)
	OnRetry              func(transferID string, attempt int, delay time.Duration, reason string)
	OnTransferDone       func(model.TransferJob, model.HistoryRecord)
	// OnPeerNamed fires when a HELLO reveals the real name of a manually added peer
	// that is still labelled with its address.
	OnPeerNamed func(syncstate.PeerRecord)
}

type workerPipeMsgKind uint8

const (
	workerMsgEvent workerPipeMsgKind = iota + 1
	workerMsgExited
)

type workerPipeMsg struct {
	transferID string
	worker     *activeWorker
	kind       workerPipeMsgKind
	event      protocol.WorkerEvent
	exit       ipc.ExitResult
}

type attemptOutcome struct {
	completed    bool
	cancelled    bool
	hashMismatch bool
	sha256       string
	bytesDone    int64
	totalBytes   int64
	workerPID    int
	errMsg       string
}

type activeWorker struct {
	transferID         string
	proc               *ipc.WorkerProcess
	hasSendPermit      bool
	parentManagedRetry bool
	releasePermitOnce  sync.Once
	listeningCh        chan int
	listeningOnce      sync.Once
	attemptDoneCh      chan attemptOutcome
	attemptDoneOnce    sync.Once
	doneCh             chan model.TransferJob
	doneOnce           sync.Once
	cancelRequested    bool
	terminalRecorded   bool

	// Last reported terminal signal from stdout before process exit.
	completedSeen bool
	completedSHA  string
	completedDone int64
	completedTot  int64
	failedSeen    bool
	failedErr     string
}

func (a *activeWorker) notifyListening(port int) {
	a.listeningOnce.Do(func() {
		a.listeningCh <- port
		close(a.listeningCh)
	})
}

func (a *activeWorker) failListening() {
	a.listeningOnce.Do(func() {
		close(a.listeningCh)
	})
}

func (a *activeWorker) notifyAttemptDone(out attemptOutcome) {
	a.attemptDoneOnce.Do(func() {
		a.attemptDoneCh <- out
		close(a.attemptDoneCh)
	})
}

func (a *activeWorker) notifyDone(job model.TransferJob) {
	a.doneOnce.Do(func() {
		a.doneCh <- job
		close(a.doneCh)
	})
}

// Supervisor runs the parent control-plane router and single-select event loop
// multiplexing incoming TCP control accepts, child worker IPC pipe events,
// periodic offer-expiry ticks, and context cancellation.
type Supervisor struct {
	cfg    SupervisorConfig
	policy RetryPolicy
	ipcSup *ipc.Supervisor

	acceptCh    chan net.Conn
	workerMsgCh chan workerPipeMsg

	mu           sync.Mutex
	active       map[string]*activeWorker
	retryCancels map[string]context.CancelFunc
	acceptedPush map[string]protocol.FileMeta
	tcpPort      int
	started      bool
	stopped      bool
	runCtx       context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup
}

// NewSupervisor creates a transfer Supervisor backed by a Windows Job Object IPC supervisor.
func NewSupervisor(cfg SupervisorConfig) (*Supervisor, error) {
	if cfg.Store == nil {
		return nil, errors.New("supervisor requires non-nil syncstate.Store")
	}
	if cfg.Indexer == nil {
		cfg.Indexer = storage.NewSharedIndexer(cfg.Dirs.Shared)
	}
	if cfg.History == nil {
		cfg.History = storage.NewHistoryStore(cfg.Dirs.History)
	}
	if cfg.OfferTTL <= 0 {
		cfg.OfferTTL = model.DefaultOfferTTL
	}
	if cfg.WorkerConnectTimeout <= 0 {
		cfg.WorkerConnectTimeout = defaultWorkerConnectTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	ipcSup, err := ipc.NewSupervisor()
	if err != nil {
		return nil, fmt.Errorf("create ipc supervisor: %w", err)
	}

	return &Supervisor{
		cfg:          cfg,
		policy:       cfg.RetryPolicy.Normalized(),
		ipcSup:       ipcSup,
		acceptCh:     make(chan net.Conn, 32),
		workerMsgCh:  make(chan workerPipeMsg, 128),
		active:       make(map[string]*activeWorker),
		retryCancels: make(map[string]context.CancelFunc),
		acceptedPush: make(map[string]protocol.FileMeta),
		tcpPort:      cfg.TCPPort,
	}, nil
}

// Start launches the TCP accept pump (if ln != nil) and the single-select supervisor loop.
func (s *Supervisor) Start(ctx context.Context, ln net.Listener) error {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("transfer supervisor already started")
	}
	s.started = true
	if ln != nil {
		if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
			s.tcpPort = tcpAddr.Port
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.runCtx = runCtx
	s.cancel = cancel
	s.mu.Unlock()

	if ln != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for {
				conn, err := ln.Accept()
				if err != nil {
					if runCtx.Err() != nil || errors.Is(err, net.ErrClosed) {
						return
					}
					s.cfg.Logger.Debug("control listener accept error", "err", err)
					continue
				}
				select {
				case s.acceptCh <- conn:
				case <-runCtx.Done():
					_ = conn.Close()
					return
				}
			}
		}()
	}

	// Single-select parent supervisor loop (poll() analogue alongside Go's IOCP netpoller).
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runLoop(runCtx)
	}()

	return nil
}

// Stop stops the supervisor loop, cancels any in-flight retry loops, gracefully
// terminates all child workers (closing the Windows Job Object), and waits for goroutines.
func (s *Supervisor) Stop() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	cancel := s.cancel
	retryCancels := make([]context.CancelFunc, 0, len(s.retryCancels))
	for _, fn := range s.retryCancels {
		retryCancels = append(retryCancels, fn)
	}
	s.mu.Unlock()

	for _, fn := range retryCancels {
		fn()
	}
	if cancel != nil {
		cancel()
	}
	err := s.ipcSup.Close(ipc.DefaultGraceTimeout)
	s.wg.Wait()
	return err
}

func (s *Supervisor) runLoop(ctx context.Context) {
	ticker := time.NewTicker(supervisorTickerInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case conn := <-s.acceptCh:
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				s.handleControlConn(ctx, c)
			}(conn)
		case msg := <-s.workerMsgCh:
			s.processWorkerMsg(ctx, msg)
		case now := <-ticker.C:
			s.cfg.Store.ExpireOffers(now.UTC())
		}
	}
}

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
				s.cfg.Store.CancelOfferOnDisconnect(inc.TransferID)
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

	if firstErr := <-firstReadyCh; firstErr != nil {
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

		redir, nonRetryable, reqErr := s.sendPullRequest(ctx, opts.PeerAddr, transferID, normRel, offset)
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

		// Learn file metadata from REDIRECT for subsequent resume attempts.
		if redir.File.Size > 0 {
			knownSize = redir.File.Size
			knownModTime = redir.File.ModTimeUnix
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

		outcome := <-aw.attemptDoneCh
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
) (protocol.RedirectMsg, bool, error) {
	conn, err := (&net.Dialer{Timeout: DefaultControlTimeout}).DialContext(ctx, "tcp", peerAddr)
	if err != nil {
		return protocol.RedirectMsg{}, false, fmt.Errorf("dial peer %q: %w", peerAddr, err)
	}
	defer conn.Close()

	if err := s.helloPeer(ctx, conn, peerAddr); err != nil {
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
	if err := s.cfg.Store.AddTransfer(job); err != nil {
		return model.TransferJob{}, nil, err
	}
	job, _ = s.cfg.Store.UpdateTransferState(transferID, model.StateAwaitingAccept, "", now)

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
		s.runPushRetryLoop(loopCtx, transferID, meta, opts, firstReadyCh, finalDoneCh)
	}()

	if firstErr := <-firstReadyCh; firstErr != nil {
		return model.TransferJob{}, nil, firstErr
	}
	if updated, ok := s.cfg.Store.GetTransfer(transferID); ok {
		job = updated
	}
	return job, finalDoneCh, nil
}

func (s *Supervisor) runPushRetryLoop(
	ctx context.Context,
	transferID string,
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

		dec, redir, nonRetryable, reqErr := s.negotiatePushOffer(ctx, opts.PeerAddr, transferID, meta)
		if reqErr != nil {
			if nonRetryable || ctx.Err() != nil || attempt >= maxTotalAttempts {
				termState := model.StateFailed
				if !dec.Accepted && dec.Reason == "USER_REJECTED" {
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
			Token:            redir.Token,
			FileRelPath:      meta.RelPath,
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

		outcome := <-aw.attemptDoneCh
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
) (OfferDecision, protocol.RedirectMsg, bool, error) {
	conn, err := (&net.Dialer{Timeout: DefaultControlTimeout}).DialContext(ctx, "tcp", peerAddr)
	if err != nil {
		return OfferDecision{}, protocol.RedirectMsg{}, false, fmt.Errorf("dial peer %q: %w", peerAddr, err)
	}
	defer conn.Close()

	if err := s.helloPeer(ctx, conn, peerAddr); err != nil {
		return OfferDecision{}, protocol.RedirectMsg{}, false, err
	}

	dec, err := SendPushOffer(ctx, conn, protocol.PushOfferMsg{
		TransferID: transferID,
		SenderID:   s.cfg.PeerID,
		SenderName: s.cfg.Name,
		File:       meta,
		TTLSeconds: int(s.cfg.OfferTTL.Seconds()),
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

// CancelTransfer cancels any in-flight retry loop AND active worker process for transferID.
func (s *Supervisor) CancelTransfer(transferID string) (ipc.ExitResult, bool) {
	s.mu.Lock()
	if cancelFn, ok := s.retryCancels[transferID]; ok {
		cancelFn()
	}
	aw, ok := s.active[transferID]
	if ok {
		aw.cancelRequested = true
	}
	s.mu.Unlock()
	return s.ipcSup.Cancel(transferID, ipc.DefaultGraceTimeout)
}

func (s *Supervisor) spawnManagedWorker(
	ctx context.Context,
	cmd protocol.ParentCommand,
	hasSendPermit bool,
	parentManagedRetry bool,
) (*activeWorker, error) {
	spawnCfg := ipc.SpawnConfig{
		Executable: s.cfg.WorkerExec.Executable,
		Args:       s.cfg.WorkerExec.Args,
		Env:        s.cfg.WorkerExec.Env,
		Logger:     s.cfg.Logger,
	}

	proc, err := s.ipcSup.Spawn(cmd.TransferID, spawnCfg)
	if err != nil {
		return nil, err
	}

	aw := &activeWorker{
		transferID:         cmd.TransferID,
		proc:               proc,
		hasSendPermit:      hasSendPermit,
		parentManagedRetry: parentManagedRetry,
		listeningCh:        make(chan int, 1),
		attemptDoneCh:      make(chan attemptOutcome, 1),
		doneCh:             make(chan model.TransferJob, 1),
	}

	s.mu.Lock()
	s.active[cmd.TransferID] = aw
	s.mu.Unlock()

	_, _ = s.cfg.Store.SetWorkerPID(cmd.TransferID, proc.PID(), time.Now().UTC())

	if err := proc.SendCommand(cmd); err != nil {
		proc.Cancel(cmd.TransferID, ipc.DefaultGraceTimeout)
		s.mu.Lock()
		if cur, ok := s.active[cmd.TransferID]; ok && cur == aw {
			delete(s.active, cmd.TransferID)
		}
		s.mu.Unlock()
		return nil, fmt.Errorf("send run command to worker: %w", err)
	}

	// Pump worker stdout events and reaper exit into the central single-select loop.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for ev := range proc.Events() {
			select {
			case s.workerMsgCh <- workerPipeMsg{
				transferID: cmd.TransferID,
				worker:     aw,
				kind:       workerMsgEvent,
				event:      ev,
			}:
			case <-s.supervisorDoneCh():
			}
		}
		exitRes := proc.Wait()
		select {
		case s.workerMsgCh <- workerPipeMsg{
			transferID: cmd.TransferID,
			worker:     aw,
			kind:       workerMsgExited,
			exit:       exitRes,
		}:
		case <-s.supervisorDoneCh():
			s.releaseWorkerPermit(aw)
			aw.failListening()
			aw.notifyAttemptDone(attemptOutcome{cancelled: true, workerPID: proc.PID(), errMsg: "supervisor stopped"})
		}
	}()

	return aw, nil
}

func (s *Supervisor) processWorkerMsg(ctx context.Context, msg workerPipeMsg) {
	aw := msg.worker
	if aw == nil {
		s.mu.Lock()
		aw = s.active[msg.transferID]
		s.mu.Unlock()
	}
	if aw == nil {
		return
	}

	now := time.Now().UTC()

	switch msg.kind {
	case workerMsgEvent:
		ev := msg.event
		if ev.WorkerPID > 0 {
			_, _ = s.cfg.Store.SetWorkerPID(msg.transferID, ev.WorkerPID, now)
		}

		switch ev.Type {
		case protocol.IPCEventListening:
			aw.notifyListening(ev.Port)

		case protocol.IPCEventProgress:
			job, ok := s.cfg.Store.GetTransfer(msg.transferID)
			if !ok {
				return
			}
			nextState := model.TransferState("")
			if job.State == model.StateHandshaking || job.State == model.StateRetrying {
				nextState = model.StateTransferring
			}
			pe := model.ProgressEvent{
				TransferID:       msg.transferID,
				WorkerPID:        ev.WorkerPID,
				State:            nextState,
				BytesTransferred: ev.BytesDone,
				TotalBytes:       ev.TotalBytes,
				SpeedBPS:         ev.SpeedBPS,
				ETASeconds:       ev.ETASeconds,
				Timestamp:        now,
			}
			_, _ = s.cfg.Store.ApplyProgress(pe)
			if s.cfg.OnProgress != nil {
				s.cfg.OnProgress(pe)
			}

		case protocol.IPCEventCompleted:
			aw.completedSeen = true
			aw.completedSHA = ev.SHA256
			aw.completedDone = ev.BytesDone
			aw.completedTot = ev.TotalBytes
			if !aw.parentManagedRetry {
				s.forgetAcceptedPush(msg.transferID)
				if !aw.terminalRecorded {
					aw.terminalRecorded = true
					s.finalizeCompleted(msg.transferID, attemptOutcome{
						completed:  true,
						sha256:     ev.SHA256,
						bytesDone:  ev.BytesDone,
						totalBytes: ev.TotalBytes,
						workerPID:  ev.WorkerPID,
					})
				}
			}

		case protocol.IPCEventFailed:
			aw.failedSeen = true
			aw.failedErr = ev.Error
			if !aw.parentManagedRetry {
				termState := model.StateFailed
				if aw.cancelRequested {
					termState = model.StateCancelled
				}
				if !aw.terminalRecorded {
					aw.terminalRecorded = true
					s.finalizeTransfer(msg.transferID, termState, ev.Error)
				}
			}
		}

	case workerMsgExited:
		s.releaseWorkerPermit(aw)
		aw.failListening()

		s.mu.Lock()
		if cur, ok := s.active[msg.transferID]; ok && cur == aw {
			delete(s.active, msg.transferID)
		}
		s.mu.Unlock()

		outcome := attemptOutcome{
			completed:  aw.completedSeen,
			cancelled:  aw.cancelRequested,
			sha256:     aw.completedSHA,
			bytesDone:  aw.completedDone,
			totalBytes: aw.completedTot,
			workerPID:  msg.exit.PID,
			errMsg:     aw.failedErr,
		}
		if !outcome.completed && outcome.errMsg == "" {
			if msg.exit.Err != nil {
				outcome.errMsg = msg.exit.Err.Error()
			} else if msg.exit.ExitCode != 0 {
				outcome.errMsg = fmt.Sprintf("worker exited with code %d", msg.exit.ExitCode)
			} else {
				outcome.errMsg = "worker exited without completing transfer"
			}
		}
		outcome.hashMismatch = !outcome.completed && isHashMismatchError(outcome.errMsg)
		aw.notifyAttemptDone(outcome)

		finalJob, ok := s.cfg.Store.GetTransfer(msg.transferID)
		if !aw.parentManagedRetry {
			if ok && !aw.terminalRecorded && !finalJob.State.IsTerminal() {
				termState := model.StateFailed
				if aw.cancelRequested {
					termState = model.StateCancelled
				}
				aw.terminalRecorded = true
				finalJob = s.finalizeTransfer(msg.transferID, termState, outcome.errMsg)
			}
			aw.notifyDone(finalJob)
		}
	}
}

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
			_, _ = s.cfg.Store.UpdateTransferState(transferID, model.StateRetrying, reason, now)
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
		Verified:         true,
		Timestamp:        now,
	})
	if err != nil {
		if cur, ok := s.cfg.Store.GetTransfer(transferID); ok {
			finalJob = cur
		}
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

func (s *Supervisor) baseContext(callerCtx context.Context) context.Context {
	s.mu.Lock()
	runCtx := s.runCtx
	s.mu.Unlock()
	if runCtx == nil {
		return callerCtx
	}
	return runCtx
}

func (s *Supervisor) supervisorDoneCh() <-chan struct{} {
	s.mu.Lock()
	runCtx := s.runCtx
	s.mu.Unlock()
	if runCtx == nil {
		return nil
	}
	return runCtx.Done()
}

func (s *Supervisor) releaseWorkerPermit(aw *activeWorker) {
	if aw == nil || !aw.hasSendPermit {
		return
	}
	aw.releasePermitOnce.Do(func() {
		if err := s.cfg.Store.SendSemaphore().Release(); err != nil {
			s.cfg.Logger.Warn("send semaphore release error", "transfer_id", aw.transferID, "err", err)
		}
	})
}

func (s *Supervisor) waitForWorkerPort(ctx context.Context, aw *activeWorker) (int, bool) {
	timer := time.NewTimer(defaultListeningWaitTimeout)
	defer timer.Stop()
	select {
	case port, ok := <-aw.listeningCh:
		return port, ok && port > 0
	case <-timer.C:
		_, _ = s.CancelTransfer(aw.transferID)
		return 0, false
	case <-ctx.Done():
		_, _ = s.CancelTransfer(aw.transferID)
		return 0, false
	}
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
