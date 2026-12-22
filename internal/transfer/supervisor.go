package transfer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/ipc"
	"lanshare/internal/model"
	"lanshare/internal/secure"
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
	pin              *peerPin
}

// PushOptions configures an outbound PUSH transfer with optional stable TransferID.
type PushOptions struct {
	TransferID  string
	PeerAddr    string
	PeerID      string
	PeerName    string
	FileRelPath string
	batch       *pushBatchFile // set by StartPushBatch
	pin         *peerPin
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
	// Ghost starts the supervisor closing every inbound control connection.
	Ghost bool
	// Identity is this device's key. Left nil, one is made for this run only.
	Identity *secure.Identity
	// Trust lists the paired devices. Left nil, the list lives in memory.
	Trust *secure.Book
	// OnPairing fires at every step of a pairing, on both devices.
	OnPairing func(model.Pairing)
	// OnDevice fires when a connection proves which device is behind an address, or a
	// paired device turns out to have a new name.
	OnDevice func()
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
	acceptedPush map[string]acceptedPush
	identityPEM  string                // sent to workers on stdin; never logged
	pairing      *pairing              // at most one at a time
	devices      map[string]string     // control address -> key fingerprint proved there
	recvBatches  map[string]*recvBatch // approved incoming multi-file sends
	sendBatches  map[string]*sendBatch // outgoing multi-file sends in progress
	tcpPort      int
	name         string // announced in HELLO, list and push offers
	ghost        bool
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

	if cfg.Identity == nil {
		id, err := secure.New()
		if err != nil {
			return nil, err
		}
		cfg.Identity = id
	}
	if cfg.Trust == nil {
		cfg.Trust, _ = secure.OpenBook("")
	}
	identityPEM, err := cfg.Identity.Export()
	if err != nil {
		return nil, err
	}

	ipcSup, err := ipc.NewSupervisor()
	if err != nil {
		return nil, fmt.Errorf("create ipc supervisor: %w", err)
	}

	// Progress events carry the job's batch tags; filled here for every emitter.
	if onProgress, store := cfg.OnProgress, cfg.Store; onProgress != nil {
		cfg.OnProgress = func(ev model.ProgressEvent) {
			if job, ok := store.GetTransfer(ev.TransferID); ok {
				ev.BatchInfo = job.BatchInfo
			}
			onProgress(ev)
		}
	}

	return &Supervisor{
		recvBatches:  make(map[string]*recvBatch),
		sendBatches:  make(map[string]*sendBatch),
		cfg:          cfg,
		policy:       cfg.RetryPolicy.Normalized(),
		ipcSup:       ipcSup,
		acceptCh:     make(chan net.Conn, 32),
		workerMsgCh:  make(chan workerPipeMsg, 128),
		active:       make(map[string]*activeWorker),
		retryCancels: make(map[string]context.CancelFunc),
		acceptedPush: make(map[string]acceptedPush),
		identityPEM:  identityPEM,
		devices:      make(map[string]string),
		tcpPort:      cfg.TCPPort,
		name:         cfg.Name,
		ghost:        cfg.Ghost,
	}, nil
}

// SetName changes the name sent to peers from now on.
func (s *Supervisor) SetName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.name = name
}

// SetGhost refuses (or accepts again) inbound control connections. Transfers already
// agreed run on their own data ports and are not touched.
func (s *Supervisor) SetGhost(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ghost = on
}

func (s *Supervisor) localName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.name
}

func (s *Supervisor) ghosted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ghost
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
			for {
				select {
				case msg := <-s.workerMsgCh:
					s.processWorkerMsg(ctx, msg)
				default:
					return
				}
			}
		case conn := <-s.acceptCh:
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				s.handleControlConn(ctx, c)
			}(conn)
		case msg := <-s.workerMsgCh:
			s.processWorkerMsg(ctx, msg)
		case now := <-ticker.C:
			s.expireBatches(time.Now())
			expired := s.cfg.Store.ExpireOffers(now.UTC())
			if s.cfg.OnOffer != nil {
				for _, o := range expired {
					s.cfg.OnOffer(o)
				}
			}
		}
	}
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
