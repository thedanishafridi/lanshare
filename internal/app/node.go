package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/desktop"
	"lanshare/internal/discovery"
	"lanshare/internal/ipc"
	"lanshare/internal/lifecycle"
	"lanshare/internal/model"
	"lanshare/internal/phone"
	"lanshare/internal/progress"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
	"lanshare/internal/storage"
	"lanshare/internal/syncstate"
	"lanshare/internal/transfer"
	"lanshare/internal/web"
)

// RuntimeInfo is written to <data-dir>/runtime.json at Node startup so tests and
// local tools can inspect actual bound ports (especially when :0 is used) and PeerID.
type RuntimeInfo struct {
	PeerID    string    `json:"peer_id"`
	Name      string    `json:"name"`
	PID       int       `json:"pid"`
	PPID      int       `json:"ppid"`
	TCPPort   int       `json:"tcp_port"`
	UDPPort   int       `json:"udp_port"`
	UIAddr    string    `json:"ui_addr,omitempty"`
	DataDir   string    `json:"data_dir"`
	StartedAt time.Time `json:"started_at"`
}

// NodeOptions provides optional configuration and test hooks for Node.
type NodeOptions struct {
	PeerID                    string
	Logger                    *slog.Logger
	MaxConcurrentSends        int
	TCPListenHost             string
	DiscoveryListenAddr       string
	DiscoveryExtraTargets     []string
	DisableInterfaceBroadcast bool
	BroadcastInterval         time.Duration
	PeerTTL                   time.Duration
	ExpiryInterval            time.Duration
	OfferTTL                  time.Duration
	WorkerConnectTimeout      time.Duration
	RetryPolicy               transfer.RetryPolicy
	ProgressConfig            progress.Config
	WorkerExec                transfer.WorkerExec
	DisableWebUI              bool
	MaxUploadBytes            int64
	OnPeerDiscovered          func(rec syncstate.PeerRecord)
	OnOffer                   func(model.IncomingOffer)
	OnNode                    func(protocol.NodeResponse) // renamed, or ghost mode changed
	OnProgress                func(model.ProgressEvent)
	OnRetry                   func(transferID string, attempt int, delay time.Duration, reason string)
	OnTransferDone            func(model.TransferJob, model.HistoryRecord)
	OnPairing                 func(model.Pairing)
	OnPhones                  func(model.PhoneState)
	// Desktop opens, reveals and deletes files; nil means the real Windows shell.
	Desktop desktop.Shell
}

// Node is the top-level LANShare orchestrator wired incrementally across subsystems.
type Node struct {
	cfg     config.Config
	opts    NodeOptions
	peerID  string
	logger  *slog.Logger
	store   *syncstate.Store
	indexer *storage.SharedIndexer
	history *storage.HistoryStore
	broker  *progress.Broker
	desktop desktop.Shell

	mu          sync.Mutex
	coord       *lifecycle.Coordinator
	device      *secure.Identity
	trust       *secure.Book
	tcpListener net.Listener
	tcpPort     int
	udpPort     int
	uiAddr      string
	webServer   *web.Server
	stopHTTPFn  func(ctx context.Context) error
	disc        *discovery.Service
	supervisor  *transfer.Supervisor
	phones      *phone.Gate
	startedAt   time.Time
	started     bool
	stopped     bool
	// cfg.Name, nameIsDefault and ghost change at run time and are guarded by mu.
	nameIsDefault bool
	ghost         bool

	// settingsMu makes each change persist then apply in order, and keeps changes
	// out while Start builds the services.
	settingsMu sync.Mutex
	saved      config.Settings

	rtMu       sync.Mutex // runtime.json writers share one temp file
	probeSlots chan struct{}
}

// NewNode constructs a Node for cfg without starting network listeners yet.
func NewNode(cfg config.Config, opts NodeOptions) (*Node, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Dirs.Root == "" {
		dirs, err := config.NewDataDirs(cfg.DataDir)
		if err != nil {
			return nil, err
		}
		cfg.Dirs = dirs
	}

	saved, peerID, nameIsDefault, err := loadIdentity(&cfg, opts.PeerID)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(cfg.Dirs.Root, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	identity, err := secure.LoadOrCreate(cfg.Dirs.IdentityFile)
	if err != nil {
		return nil, err
	}

	trust, err := secure.OpenBook(cfg.Dirs.TrustedFile)
	if err != nil {
		return nil, err
	}

	logger := opts.Logger
	if logger == nil {
		logger = config.NewLogger(slog.LevelInfo)
	}

	store, err := syncstate.NewNamedStore(syncstate.SendSemaphoreName(peerID), opts.MaxConcurrentSends)
	if err != nil {
		return nil, fmt.Errorf("create send semaphore: %w", err)
	}

	shell := opts.Desktop
	if shell == nil {
		shell = desktop.Windows{}
	}

	return &Node{
		desktop: shell,
		cfg:     cfg,
		opts:    opts,
		peerID:  peerID,
		device:  identity,
		trust:   trust,
		logger:  logger,
		store:   store,
		indexer: storage.NewSharedIndexer(cfg.Dirs.Shared),
		history: storage.NewHistoryStore(cfg.Dirs.History),
		broker:  progress.NewBroker(opts.ProgressConfig),

		nameIsDefault: nameIsDefault,
		ghost:         saved.Ghost,
		saved:         saved,
		probeSlots:    make(chan struct{}, maxConcurrentProbes),
	}, nil
}

// PeerID returns this node's stable UUID v4 PeerID.
func (n *Node) PeerID() string { return n.peerID }

// Config returns a copy of the node's resolved Config.
func (n *Node) Config() config.Config {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cfg
}

// Store returns the node's thread-safe syncstate.Store.
func (n *Node) Store() *syncstate.Store { return n.store }

// Indexer returns the node's SharedIndexer for shared/.
func (n *Node) Indexer() *storage.SharedIndexer { return n.indexer }

// History returns the node's HistoryStore for history/history.jsonl.
func (n *Node) History() *storage.HistoryStore { return n.history }

// Broker returns the node's SSE fan-out progress.Broker.
func (n *Node) Broker() *progress.Broker { return n.broker }

// Lifecycle returns the node's graceful shutdown lifecycle.Coordinator (nil until Start).
func (n *Node) Lifecycle() *lifecycle.Coordinator {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.coord
}

// Discovery returns the active discovery.Service (nil until Start succeeds).
func (n *Node) Discovery() *discovery.Service {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.disc
}

// Supervisor returns the active transfer.Supervisor (nil until Start succeeds).
func (n *Node) Supervisor() *transfer.Supervisor {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.supervisor
}

// TCPPort returns the actual bound TCP control port.
func (n *Node) TCPPort() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.tcpPort
}

// UDPPort returns the actual bound UDP discovery port.
func (n *Node) UDPPort() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.udpPort
}

// UIAddr returns the actual bound local HTTP Web UI address (empty if UI not started).
func (n *Node) UIAddr() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.uiAddr
}

// WebServer returns the active embedded web.Server (nil if DisableWebUI or before Start).
func (n *Node) WebServer() *web.Server {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.webServer
}

// AttachHTTP registers an HTTP server's actual bound UI address and shutdown callback
// with the lifecycle coordinator and updates runtime.json.
func (n *Node) AttachHTTP(uiAddr string, stopFn func(ctx context.Context) error) error {
	n.mu.Lock()
	n.uiAddr = uiAddr
	n.stopHTTPFn = stopFn
	started := n.started
	n.mu.Unlock()

	if started {
		return n.writeRuntimeFile()
	}
	return nil
}

// RuntimeInfo returns a snapshot of the current RuntimeInfo written to runtime.json.
func (n *Node) RuntimeInfo() RuntimeInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	return RuntimeInfo{
		PeerID:    n.peerID,
		Name:      n.cfg.Name,
		PID:       os.Getpid(),
		PPID:      os.Getppid(),
		TCPPort:   n.tcpPort,
		UDPPort:   n.udpPort,
		UIAddr:    n.uiAddr,
		DataDir:   n.cfg.Dirs.Root,
		StartedAt: n.startedAt,
	}
}

// Start bootstraps data directories, initializes the lifecycle coordinator, binds
// the TCP control listener, starts the transfer supervisor loop + worker Job Object,
// starts UDP discovery + manual peers, wires SSE fan-out, and writes runtime.json.
func (n *Node) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	n.settingsMu.Lock()
	defer n.settingsMu.Unlock()

	n.mu.Lock()
	if n.started {
		n.mu.Unlock()
		return errors.New("node already started")
	}
	n.started = true
	n.startedAt = time.Now().UTC()
	coord := lifecycle.NewCoordinator(ctx, n.logger)
	n.coord = coord
	n.mu.Unlock()

	// Register deterministic ordered shutdown hooks before allocating listeners/workers
	// so any partial startup failure cleans up every resource created so far.
	coord.SetHooks(lifecycle.ShutdownHooks{
		StopHTTP: func(sCtx context.Context) error {
			n.mu.Lock()
			ws := n.webServer
			stopHTTP := n.stopHTTPFn
			phones := n.phones
			n.mu.Unlock()
			var errs []error
			if phones != nil {
				phones.Close()
			}
			if stopHTTP != nil {
				if err := stopHTTP(sCtx); err != nil {
					errs = append(errs, err)
				}
			}
			// Close SSE streams before Server.Shutdown so open /api/events requests finish cleanly.
			n.broker.Close()
			if ws != nil {
				if err := ws.Stop(sCtx); err != nil {
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		},
		StopUDP: func(sCtx context.Context) error {
			n.mu.Lock()
			d := n.disc
			n.mu.Unlock()
			if d != nil {
				return d.Stop()
			}
			return nil
		},
		StopTCP: func(sCtx context.Context) error {
			n.mu.Lock()
			l := n.tcpListener
			n.mu.Unlock()
			if l != nil {
				return l.Close()
			}
			return nil
		},
		StopWorkers: func(sCtx context.Context) error {
			n.mu.Lock()
			s := n.supervisor
			n.mu.Unlock()
			if s != nil {
				return s.Stop()
			}
			return nil
		},
		Cleanup: func(sCtx context.Context) error {
			if n.cfg.Dirs.RuntimeFile != "" {
				if rmErr := os.Remove(n.cfg.Dirs.RuntimeFile); rmErr != nil && !os.IsNotExist(rmErr) {
					return rmErr
				}
			}
			return nil
		},
	})

	if err := n.cfg.Dirs.Ensure(); err != nil {
		return err
	}
	if n.saved.PeerID == "" && n.opts.PeerID == "" {
		next := n.saved
		next.PeerID = n.peerID
		if err := config.SaveSettings(n.cfg.Dirs.SettingsFile, next); err != nil {
			_ = n.Stop()
			return err
		}
		n.saved = next
	}

	runCtx := coord.Context()

	// Bind TCP control listener (supports :0 so actual bound port is advertised & persisted).
	tcpAddr := fmt.Sprintf("%s:%d", n.opts.TCPListenHost, n.cfg.Port)
	ln, err := net.Listen("tcp", tcpAddr)
	if err != nil {
		_ = n.Stop()
		return fmt.Errorf("listen tcp %q: %w", tcpAddr, err)
	}
	boundTCPAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		_ = n.Stop()
		return fmt.Errorf("unexpected tcp listener addr type: %T", ln.Addr())
	}

	n.mu.Lock()
	n.tcpListener = ln
	n.tcpPort = boundTCPAddr.Port
	n.mu.Unlock()

	// Start parent transfer supervisor loop wired into progress.Broker.
	sup, err := transfer.NewSupervisor(transfer.SupervisorConfig{
		PeerID:               n.peerID,
		Name:                 n.cfg.Name,
		Ghost:                n.ghost,
		Identity:             n.device,
		Trust:                n.trust,
		TCPPort:              boundTCPAddr.Port,
		Dirs:                 n.cfg.Dirs,
		Store:                n.store,
		Indexer:              n.indexer,
		History:              n.history,
		WorkerExec:           n.opts.WorkerExec,
		OfferTTL:             n.opts.OfferTTL,
		WorkerConnectTimeout: n.opts.WorkerConnectTimeout,
		RetryPolicy:          n.opts.RetryPolicy,
		Logger:               n.logger,
		OnOffer: func(o model.IncomingOffer) {
			n.broker.PublishOffer(o)
			if n.opts.OnOffer != nil {
				n.opts.OnOffer(o)
			}
		},
		OnProgress: func(ev model.ProgressEvent) {
			enriched, _ := n.broker.PublishProgress(ev)
			if n.opts.OnProgress != nil {
				n.opts.OnProgress(enriched)
			}
		},
		OnRetry: n.opts.OnRetry,
		OnPeerNamed: func(rec syncstate.PeerRecord) {
			n.logger.Info("peer named", "peer_id", rec.Peer.ID, "name", rec.Peer.Name, "addr", rec.Peer.Addr())
			n.publishPeers()
		},
		OnDevice: n.publishTrust,
		OnPairing: func(p model.Pairing) {
			if p.State == model.PairingPaired {
				n.publishTrust()
			}
			n.broker.PublishPairing(p)
			if n.opts.OnPairing != nil {
				n.opts.OnPairing(p)
			}
		},
		OnTransferDone: func(job model.TransferJob, rec model.HistoryRecord) {
			n.broker.PublishTransferDone(job)
			if recs, listErr := n.history.List(context.Background()); listErr == nil {
				n.broker.PublishHistory(recs)
			}
			if n.opts.OnTransferDone != nil {
				n.opts.OnTransferDone(job, rec)
			}
		},
	})
	if err != nil {
		_ = n.Stop()
		return err
	}
	if err := sup.Start(runCtx, ln); err != nil {
		_ = sup.Stop()
		_ = n.Stop()
		return err
	}

	n.mu.Lock()
	n.supervisor = sup
	n.phones = n.newPhoneGate(sup)
	n.mu.Unlock()

	// Wire discovery service into syncstate & progress.Broker with "peer discovered" slog output.
	discSvc, err := discovery.NewService(discovery.Config{
		PeerID:                    n.peerID,
		Name:                      n.cfg.Name,
		Ghost:                     n.ghost,
		TCPPort:                   boundTCPAddr.Port,
		DiscoveryPort:             n.cfg.DiscoveryPort,
		ListenAddr:                n.opts.DiscoveryListenAddr,
		ManualPeers:               n.cfg.Peers,
		ExtraTargets:              n.opts.DiscoveryExtraTargets,
		DisableInterfaceBroadcast: n.opts.DisableInterfaceBroadcast,
		BroadcastInterval:         n.opts.BroadcastInterval,
		PeerTTL:                   n.opts.PeerTTL,
		ExpiryInterval:            n.opts.ExpiryInterval,
		Logger:                    n.logger,
		OnPeerUpdate: func(rec syncstate.PeerRecord, changed bool) {
			if !changed {
				return
			}
			n.logger.Info("peer discovered",
				"peer_id", rec.Peer.ID,
				"name", rec.Peer.Name,
				"addr", rec.Peer.Addr(),
				"manual", rec.Peer.Manual,
			)
			n.publishPeers()
			if rec.Peer.Manual && rec.Peer.Name == rec.Peer.Addr() {
				go n.probeManualPeer(runCtx, sup, rec.Peer.Addr())
			} else {
				go n.checkPairedPeer(runCtx, sup, rec)
			}
			if n.opts.OnPeerDiscovered != nil {
				n.opts.OnPeerDiscovered(rec)
			}
		},
		OnPeerExpired: func(rec syncstate.PeerRecord) {
			n.publishPeers()
		},
	}, n.store)
	if err != nil {
		_ = n.Stop()
		return err
	}

	if err := discSvc.Start(runCtx); err != nil {
		_ = n.Stop()
		return fmt.Errorf("start discovery: %w", err)
	}

	n.mu.Lock()
	n.disc = discSvc
	n.udpPort = discSvc.BoundPort()
	n.mu.Unlock()

	// Start embedded local Web UI & SSE server bound to --ui-addr (default 127.0.0.1:8080).
	if !n.opts.DisableWebUI && n.cfg.UIAddr != "" {
		ws, wsErr := web.NewServer(web.Config{
			Addr:           n.cfg.UIAddr,
			MaxUploadBytes: n.opts.MaxUploadBytes,
			Logger:         n.logger,
		}, &nodeWebBackend{node: n})
		if wsErr != nil {
			_ = n.Stop()
			return fmt.Errorf("create web server: %w", wsErr)
		}
		if wsErr := ws.Start(); wsErr != nil {
			_ = n.Stop()
			return fmt.Errorf("start web server: %w", wsErr)
		}
		n.mu.Lock()
		n.webServer = ws
		n.uiAddr = ws.Addr()
		n.mu.Unlock()
	}

	if err := n.writeRuntimeFile(); err != nil {
		_ = n.Stop()
		return err
	}

	n.logger.Info("lanshare node started",
		"peer_id", n.peerID,
		"name", n.cfg.Name,
		"tcp_port", boundTCPAddr.Port,
		"udp_port", discSvc.BoundPort(),
		"data_dir", n.cfg.Dirs.Root,
		"runtime_file", n.cfg.Dirs.RuntimeFile,
	)

	return nil
}

// manualProbeAttempts bounds how often a manual peer is dialled to learn its name.
const manualProbeAttempts = 8

// probeManualPeer dials a manual peer until a HELLO succeeds, so the peer list shows its
// real name instead of the address it was added with. It gives up after a few tries; any
// later list, send or pull learns the name the same way.
func (n *Node) probeManualPeer(ctx context.Context, sup *transfer.Supervisor, addr string) {
	delay := time.Second
	for attempt := 0; attempt < manualProbeAttempts; attempt++ {
		// A probe sends our HELLO, so none are made while ghosted.
		if n.NodeInfo().Ghost {
			return
		}
		err := sup.ProbePeer(ctx, addr)
		if err == nil {
			return
		}
		n.logger.Debug("manual peer probe failed", "addr", addr, "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay < 15*time.Second {
			delay *= 2
		}
	}
}

// ListPeerFiles fetches the remote peer's validated relative shared/ file listing.
func (n *Node) ListPeerFiles(ctx context.Context, peerAddr string) (protocol.ListRespMsg, error) {
	sup := n.Supervisor()
	if sup == nil {
		return protocol.ListRespMsg{}, errors.New("node not started")
	}
	return sup.ListPeerFiles(ctx, peerAddr)
}

// StartPull initiates a PULL download from peerAddr over a spawned worker process.
func (n *Node) StartPull(ctx context.Context, peerAddr, peerID, peerName, relPath string) (model.TransferJob, <-chan model.TransferJob, error) {
	sup := n.Supervisor()
	if sup == nil {
		return model.TransferJob{}, nil, errors.New("node not started")
	}
	return sup.StartPull(ctx, peerAddr, peerID, peerName, relPath)
}

// StartPullWithOptions initiates or resumes a PULL download with explicit resume options.
func (n *Node) StartPullWithOptions(ctx context.Context, opts transfer.PullOptions) (model.TransferJob, <-chan model.TransferJob, error) {
	sup := n.Supervisor()
	if sup == nil {
		return model.TransferJob{}, nil, errors.New("node not started")
	}
	return sup.StartPullWithOptions(ctx, opts)
}

// StartPush sends a PUSH_OFFER to peerAddr and streams via a spawned worker process on accept.
func (n *Node) StartPush(ctx context.Context, peerAddr, peerID, peerName, fileRelPath string) (model.TransferJob, <-chan model.TransferJob, error) {
	sup := n.Supervisor()
	if sup == nil {
		return model.TransferJob{}, nil, errors.New("node not started")
	}
	return sup.StartPush(ctx, peerAddr, peerID, peerName, fileRelPath)
}

// StartPushWithOptions initiates or resumes a PUSH transfer with an explicit stable TransferID.
func (n *Node) StartPushWithOptions(ctx context.Context, opts transfer.PushOptions) (model.TransferJob, <-chan model.TransferJob, error) {
	sup := n.Supervisor()
	if sup == nil {
		return model.TransferJob{}, nil, errors.New("node not started")
	}
	return sup.StartPushWithOptions(ctx, opts)
}

// AcceptOffer accepts a pending incoming PUSH_OFFER by TransferID.
func (n *Node) AcceptOffer(ctx context.Context, transferID string) (model.IncomingOffer, error) {
	sup := n.Supervisor()
	if sup == nil {
		return model.IncomingOffer{}, errors.New("node not started")
	}
	return sup.AcceptOffer(ctx, transferID)
}

// RejectOffer rejects a pending incoming PUSH_OFFER by TransferID.
func (n *Node) RejectOffer(transferID, reason string) (model.IncomingOffer, error) {
	sup := n.Supervisor()
	if sup == nil {
		return model.IncomingOffer{}, errors.New("node not started")
	}
	return sup.RejectOffer(transferID, reason)
}

// CancelTransfer cancels an active transfer and its child worker process.
func (n *Node) CancelTransfer(transferID string) (ipc.ExitResult, bool) {
	sup := n.Supervisor()
	if sup == nil {
		return ipc.ExitResult{}, false
	}
	return sup.CancelTransfer(transferID)
}

// Stop executes deterministic graceful shutdown through lifecycle.Coordinator.
func (n *Node) Stop() error {
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return nil
	}
	n.stopped = true
	coord := n.coord
	n.mu.Unlock()

	if coord != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), lifecycle.DefaultShutdownTimeout)
		defer cancel()
		shutdownErr := coord.Shutdown(shutdownCtx)
		return errors.Join(shutdownErr, n.store.Close())
	}
	n.broker.Close()
	return n.store.Close()
}

func (n *Node) writeRuntimeFile() error {
	n.rtMu.Lock()
	defer n.rtMu.Unlock()
	info := n.RuntimeInfo()
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal runtime.json: %w", err)
	}
	data = append(data, '\n')

	target := n.cfg.Dirs.RuntimeFile
	tmp := target + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("open %q: %w", tmp, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %q: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync %q: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %q: %w", tmp, err)
	}
	if _, err := os.Stat(target); err == nil {
		_ = os.Remove(target)
	}
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("rename %q -> %q: %w", tmp, target, err)
	}
	return nil
}
