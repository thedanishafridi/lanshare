package discovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/syncstate"
)

const (
	DefaultBroadcastInterval = 2 * time.Second
	DefaultPeerTTL           = 10 * time.Second
	DefaultExpiryInterval    = 2 * time.Second
)

// Config configures the UDP discovery and manual peer service.
type Config struct {
	PeerID                    string
	Name                      string
	TCPPort                   int
	DiscoveryPort             int
	ListenAddr                string
	ManualPeers               []string
	ExtraTargets              []string
	DisableInterfaceBroadcast bool
	BroadcastInterval         time.Duration
	PeerTTL                   time.Duration
	ExpiryInterval            time.Duration
	// BeaconRatePerSource and BeaconBurstPerSource bound how many beacons per second one
	// source IP may deliver; zero values use the defaults.
	BeaconRatePerSource  float64
	BeaconBurstPerSource int
	// MaxDiscoveredPeers caps non-manual peers; beacons from new IDs beyond it are dropped.
	// Zero uses DefaultMaxDiscoveredPeers.
	MaxDiscoveredPeers int
	Logger             *slog.Logger
	// Ghost starts the service silent: it listens but sends no beacons.
	Ghost         bool
	OnPeerUpdate  func(rec syncstate.PeerRecord, changed bool)
	OnPeerExpired func(rec syncstate.PeerRecord)
}

// Service runs UDP broadcast peer discovery, manual peer registration, and stale peer expiry.
type Service struct {
	cfg     Config
	store   *syncstate.Store
	limiter *sourceLimiter
	now     func() time.Time

	mu        sync.Mutex
	conn      net.PacketConn
	boundPort int
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	started   bool
	stopped   bool
	name      string // announced name; guarded by mu
	ghost     bool   // guarded by mu

	// sendMu is held for a whole beacon send, so none is in flight once SetGhost returns.
	sendMu sync.Mutex
}

// NewService constructs a discovery Service bound to store.
func NewService(cfg Config, store *syncstate.Store) (*Service, error) {
	if store == nil {
		return nil, errors.New("syncstate store must not be nil")
	}
	if strings.TrimSpace(cfg.PeerID) == "" {
		return nil, errors.New("discovery PeerID must not be empty")
	}
	if strings.TrimSpace(cfg.Name) == "" {
		return nil, errors.New("discovery Name must not be empty")
	}
	if cfg.BroadcastInterval <= 0 {
		cfg.BroadcastInterval = DefaultBroadcastInterval
	}
	if cfg.PeerTTL <= 0 {
		cfg.PeerTTL = DefaultPeerTTL
	}
	if cfg.ExpiryInterval <= 0 {
		cfg.ExpiryInterval = DefaultExpiryInterval
	}
	if cfg.BeaconRatePerSource <= 0 {
		cfg.BeaconRatePerSource = DefaultBeaconRatePerSource
	}
	if cfg.BeaconBurstPerSource <= 0 {
		cfg.BeaconBurstPerSource = DefaultBeaconBurstPerSource
	}
	if cfg.MaxDiscoveredPeers <= 0 {
		cfg.MaxDiscoveredPeers = DefaultMaxDiscoveredPeers
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Service{
		cfg:     cfg,
		store:   store,
		limiter: newSourceLimiter(cfg.BeaconRatePerSource, cfg.BeaconBurstPerSource),
		now:     time.Now,
		name:    cfg.Name,
		ghost:   cfg.Ghost,
	}, nil
}

// SetName changes the announced name and announces it at once.
func (s *Service) SetName(name string) {
	s.mu.Lock()
	s.name = name
	s.mu.Unlock()
	s.announce()
}

// SetGhost stops or resumes beacons. Resuming announces at once.
func (s *Service) SetGhost(on bool) {
	s.sendMu.Lock()
	s.mu.Lock()
	s.ghost = on
	s.mu.Unlock()
	s.sendMu.Unlock()
	if !on {
		s.announce()
	}
}

func (s *Service) announce() {
	if err := s.SendBeaconNow(); err != nil {
		// Not started yet or no healthy interface; the broadcast loop retries.
		s.cfg.Logger.Debug("immediate beacon not sent", "err", err)
	}
}

// BoundPort returns the actual bound UDP discovery port (useful when binding :0).
func (s *Service) BoundPort() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.boundPort
}

// RegisterManualPeer validates host:port and registers a persistent manual peer in syncstate.
func (s *Service) RegisterManualPeer(addr, name string) (syncstate.PeerRecord, error) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return syncstate.PeerRecord{}, fmt.Errorf("invalid manual peer addr %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return syncstate.PeerRecord{}, fmt.Errorf("invalid manual peer port in %q", addr)
	}
	if strings.TrimSpace(host) == "" {
		return syncstate.PeerRecord{}, fmt.Errorf("empty manual peer host in %q", addr)
	}
	if strings.TrimSpace(name) == "" {
		name = addr
	}

	peer := model.Peer{
		ID:       syncstate.ManualPeerID(net.JoinHostPort(host, strconv.Itoa(port))),
		Name:     name,
		IP:       host,
		Port:     port,
		LastSeen: time.Now().UTC(),
		Manual:   true,
	}
	rec, changed := s.store.UpsertPeer(peer)
	if s.cfg.OnPeerUpdate != nil {
		s.cfg.OnPeerUpdate(rec, changed)
	}
	return rec, nil
}

// Start registers manual peers, binds the UDP discovery socket (when enabled), and
// launches the receiver, periodic beacon broadcaster, and stale-peer expiry loops.
func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("discovery service already started")
	}
	s.started = true
	s.mu.Unlock()

	for _, rawAddr := range s.cfg.ManualPeers {
		if _, err := s.RegisterManualPeer(rawAddr, ""); err != nil {
			return err
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()

	listenAddr := strings.TrimSpace(s.cfg.ListenAddr)
	if listenAddr == "" && s.cfg.DiscoveryPort > 0 {
		listenAddr = fmt.Sprintf(":%d", s.cfg.DiscoveryPort)
	}

	if listenAddr != "" {
		conn, err := ListenUDPReuse(runCtx, listenAddr)
		if err != nil {
			cancel()
			return err
		}
		udpAddr, ok := conn.LocalAddr().(*net.UDPAddr)
		if !ok {
			_ = conn.Close()
			cancel()
			return fmt.Errorf("unexpected discovery local addr type: %T", conn.LocalAddr())
		}

		s.mu.Lock()
		s.conn = conn
		s.boundPort = udpAddr.Port
		s.mu.Unlock()

		// Close the UDP socket immediately when runCtx is cancelled so ReadFrom unblocks cleanly.
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			<-runCtx.Done()
			_ = conn.Close()
		}()

		// Receive loop.
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.recvLoop(runCtx, conn)
		}()

		// Broadcast loop (only if we have a valid TCPPort to advertise).
		if s.cfg.TCPPort > 0 {
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.broadcastLoop(runCtx)
			}()
		}
	}

	// Stale peer expiry loop.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.expiryLoop(runCtx)
	}()

	return nil
}

// Stop cancels all discovery loops, closes the UDP socket, and waits for goroutines to exit.
func (s *Service) Stop() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	cancel := s.cancel
	conn := s.conn
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	s.wg.Wait()
	return nil
}

// SendBeaconNow encodes and transmits one discovery beacon across all active broadcast
// targets and explicit ExtraTargets, isolating per-interface/per-target send errors.
// It sends nothing while ghosted.
func (s *Service) SendBeaconNow() error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	s.mu.Lock()
	conn := s.conn
	port := s.cfg.DiscoveryPort
	if port <= 0 {
		port = s.boundPort
	}
	name, ghost := s.name, s.ghost
	s.mu.Unlock()

	if ghost {
		return nil
	}
	if conn == nil {
		return errors.New("discovery UDP socket not started")
	}
	if s.cfg.TCPPort <= 0 {
		return errors.New("cannot send discovery beacon with tcp_port <= 0")
	}

	payload, err := protocol.EncodeBeacon(protocol.DiscoveryBeacon{
		PeerID:        s.cfg.PeerID,
		Name:          name,
		TCPPort:       s.cfg.TCPPort,
		Version:       protocol.ProtocolVersion,
		TimestampUnix: time.Now().UTC().Unix(),
	})
	if err != nil {
		return err
	}

	var destinations []*net.UDPAddr
	seen := make(map[string]struct{})
	addDest := func(addr *net.UDPAddr) {
		if addr == nil {
			return
		}
		key := addr.String()
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		destinations = append(destinations, addr)
	}

	if !s.cfg.DisableInterfaceBroadcast && port > 0 {
		targets, enumErrs := EnumerateBroadcastTargets()
		for _, enumErr := range enumErrs {
			s.cfg.Logger.Debug("ignoring unhealthy network interface during discovery", "err", enumErr)
		}
		for _, t := range targets {
			addDest(&net.UDPAddr{IP: t.BroadcastIP, Port: port})
		}
		if len(targets) == 0 {
			addDest(&net.UDPAddr{IP: net.IPv4bcast, Port: port})
		}
	}

	for _, raw := range s.cfg.ExtraTargets {
		addr, resolveErr := net.ResolveUDPAddr("udp4", raw)
		if resolveErr != nil {
			s.cfg.Logger.Debug("invalid discovery extra target", "target", raw, "err", resolveErr)
			continue
		}
		addDest(addr)
	}

	var sentCount int
	var lastErr error
	for _, dst := range destinations {
		if _, writeErr := conn.WriteTo(payload, dst); writeErr != nil {
			// Isolate per-interface/per-target send errors so virtual/VPN adapters do not break healthy ones.
			s.cfg.Logger.Debug("discovery beacon send failed for target", "target", dst.String(), "err", writeErr)
			lastErr = writeErr
			continue
		}
		sentCount++
	}
	if sentCount == 0 && lastErr != nil {
		return lastErr
	}
	return nil
}

func (s *Service) broadcastLoop(ctx context.Context) {
	// Send an immediate beacon on startup so peers discover each other promptly.
	_ = s.SendBeaconNow()

	ticker := time.NewTicker(s.cfg.BroadcastInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.SendBeaconNow()
		}
	}
}

func (s *Service) recvLoop(ctx context.Context, conn net.PacketConn) {
	buf := make([]byte, protocol.MaxBeaconSize)
	for {
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			s.cfg.Logger.Debug("discovery udp read error", "err", err)
			continue
		}
		s.handleDatagram(buf[:n], remoteAddr)
	}
}

func (s *Service) handleDatagram(data []byte, remoteAddr net.Addr) {
	// Throttle per source before spending any work on decoding.
	if srcHost, _, err := net.SplitHostPort(remoteAddr.String()); err == nil {
		if !s.limiter.allow(srcHost, s.now()) {
			s.cfg.Logger.Debug("dropping discovery beacon over per-source rate limit", "remote", srcHost)
			return
		}
	}

	beacon, err := protocol.DecodeBeacon(data)
	if err != nil {
		s.cfg.Logger.Debug("ignoring invalid discovery beacon", "remote", remoteAddr.String(), "err", err)
		return
	}
	// Always ignore our own beacons and reject reserved manual-peer ID prefixes.
	if beacon.PeerID == s.cfg.PeerID || strings.HasPrefix(beacon.PeerID, "manual-") {
		return
	}

	host, _, err := net.SplitHostPort(remoteAddr.String())
	if err != nil || strings.TrimSpace(host) == "" {
		return
	}

	if _, known := s.store.GetPeer(beacon.PeerID); !known && s.discoveredPeerCount() >= s.cfg.MaxDiscoveredPeers {
		s.cfg.Logger.Debug("dropping beacon from new peer: discovered peer table is full",
			"peer_id", beacon.PeerID, "cap", s.cfg.MaxDiscoveredPeers)
		return
	}

	rec, changed := s.store.UpsertPeer(model.Peer{
		ID:       beacon.PeerID,
		Name:     beacon.Name,
		IP:       host,
		Port:     beacon.TCPPort,
		LastSeen: s.now().UTC(),
		Manual:   false,
	})
	if s.cfg.OnPeerUpdate != nil {
		s.cfg.OnPeerUpdate(rec, changed)
	}
}

// discoveredPeerCount counts non-manual peers; manual peers are operator-chosen and uncapped.
func (s *Service) discoveredPeerCount() int {
	n := 0
	for _, rec := range s.store.PeersSnapshot() {
		if !rec.Peer.Manual {
			n++
		}
	}
	return n
}

func (s *Service) expiryLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.ExpiryInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			expired := s.store.ExpireStalePeers(now.UTC(), s.cfg.PeerTTL)
			if s.cfg.OnPeerExpired != nil {
				for _, rec := range expired {
					s.cfg.OnPeerExpired(rec)
				}
			}
		}
	}
}
