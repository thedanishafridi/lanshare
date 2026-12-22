package syncstate

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"lanshare/internal/model"
)

var (
	ErrPeerNotFound     = errors.New("peer not found")
	ErrOfferExists      = errors.New("pending offer already exists")
	ErrOfferNotFound    = errors.New("pending offer not found")
	ErrTransferExists   = errors.New("transfer already exists")
	ErrTransferNotFound = errors.New("transfer not found")
)

// PeerRecord stores a peer keyed by PeerID along with all observed addresses for that peer.
type PeerRecord struct {
	Peer  model.Peer `json:"peer"`
	Addrs []string   `json:"addrs"`
	// NameLearned marks a manual peer's name as taken from its HELLO, so a later
	// HELLO may update it. A name the user chose is never replaced.
	NameLearned bool `json:"-"`
}

// Clone returns a deep copy of PeerRecord safe to use outside any lock.
func (r PeerRecord) Clone() PeerRecord {
	cp := r
	if len(r.Addrs) > 0 {
		cp.Addrs = make([]string, len(r.Addrs))
		copy(cp.Addrs, r.Addrs)
	}
	return cp
}

// OfferDecision communicates the outcome of a pending IncomingOffer to its waiting control handler.
type OfferDecision struct {
	TransferID   string
	Status       model.OfferStatus
	Offset       int64
	Reason       string
	Disconnected bool
}

type pendingOffer struct {
	offer      model.IncomingOffer
	decisionCh chan OfferDecision
	resolved   bool
}

// Store holds thread-safe runtime state for peers, pending offers, active transfers,
// and the send-direction semaphore. All snapshot methods copy data under a brief RLock
// so callers never hold mutexes across I/O or channel operations.
type Store struct {
	mu        sync.RWMutex
	peers     map[string]*PeerRecord
	offers    map[string]*pendingOffer
	transfers map[string]model.TransferJob
	sendSem   *SendSemaphore
}

// NewStore creates a Store with an unnamed SendSemaphore of capacity maxConcurrentSends.
func NewStore(maxConcurrentSends int) *Store {
	return newStore(NewSendSemaphore(maxConcurrentSends))
}

// NewNamedStore creates a Store whose SendSemaphore is the kernel semaphore called semName,
// so the send limit is visible to, and shared with, any process that opens the same name.
func NewNamedStore(semName string, maxConcurrentSends int) (*Store, error) {
	sem, err := NewNamedSendSemaphore(semName, maxConcurrentSends)
	if err != nil {
		return nil, err
	}
	return newStore(sem), nil
}

func newStore(sem *SendSemaphore) *Store {
	return &Store{
		peers:     make(map[string]*PeerRecord),
		offers:    make(map[string]*pendingOffer),
		transfers: make(map[string]model.TransferJob),
		sendSem:   sem,
	}
}

// Close releases the kernel handles held by the Store's SendSemaphore.
func (s *Store) Close() error {
	return s.sendSem.Close()
}

// SendSemaphore returns the counting semaphore gating all send-direction workers.
func (s *Store) SendSemaphore() *SendSemaphore {
	return s.sendSem
}

// UpsertPeer inserts or updates a peer keyed by peer.ID, merging its address into Addrs
// and updating its heartbeat LastSeen. Returns the updated PeerRecord copy and whether
// the peer was newly added or changed (name, primary addr, or newly observed addr).
func (s *Store) UpsertPeer(peer model.Peer) (PeerRecord, bool) {
	if strings.TrimSpace(peer.ID) == "" {
		return PeerRecord{}, false
	}
	if peer.LastSeen.IsZero() {
		peer.LastSeen = time.Now().UTC()
	}
	addr := ""
	if strings.TrimSpace(peer.IP) != "" && peer.Port > 0 {
		addr = peer.Addr()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.peers[peer.ID]
	if !ok {
		rec := &PeerRecord{Peer: peer}
		if addr != "" {
			rec.Addrs = []string{addr}
		}
		s.peers[peer.ID] = rec
		return rec.Clone(), true
	}

	changed := false
	// Re-registering a manual peer without a name must not put its address back.
	placeholder := peer.Manual && existing.Peer.Manual && peer.Name == peer.Addr()
	if peer.Name != "" && !placeholder {
		if peer.Manual {
			existing.NameLearned = false
		}
		if peer.Name != existing.Peer.Name {
			existing.Peer.Name = peer.Name
			changed = true
		}
	}
	if peer.Manual && !existing.Peer.Manual {
		existing.Peer.Manual = true
		changed = true
	}
	if peer.LastSeen.After(existing.Peer.LastSeen) {
		existing.Peer.LastSeen = peer.LastSeen
	}
	if addr != "" {
		if existing.Peer.IP != peer.IP || existing.Peer.Port != peer.Port {
			existing.Peer.IP = peer.IP
			existing.Peer.Port = peer.Port
			changed = true
		}
		if !containsString(existing.Addrs, addr) {
			existing.Addrs = append(existing.Addrs, addr)
			sort.Strings(existing.Addrs)
			changed = true
		}
	}

	return existing.Clone(), changed
}

// RenameManualPeer sets the name the manual peer registered for addr (host:port)
// announced in HELLO, replacing the address placeholder or an earlier learned name.
// A name the user chose is kept. It reports false when nothing changed.
func (s *Store) RenameManualPeer(addr, name string) (PeerRecord, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return PeerRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.peers[ManualPeerID(addr)]
	if !ok || !rec.Peer.Manual || name == rec.Peer.Name ||
		(!rec.NameLearned && strings.TrimSpace(rec.Peer.Name) != rec.Peer.Addr()) {
		return PeerRecord{}, false
	}
	rec.Peer.Name = name
	rec.NameLearned = true
	return rec.Clone(), true
}

// ManualPeerID returns the peer ID used for a manual peer registered at addr (host:port).
func ManualPeerID(addr string) string {
	return "manual-" + addr
}

// GetPeer returns a copy of the PeerRecord for peerID.
func (s *Store) GetPeer(peerID string) (PeerRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.peers[peerID]
	if !ok {
		return PeerRecord{}, false
	}
	return rec.Clone(), true
}

// FindPeerByAddr finds the first PeerRecord that lists addr among its known addresses.
func (s *Store) FindPeerByAddr(addr string) (PeerRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, rec := range s.peers {
		if rec.Peer.Addr() == addr || containsString(rec.Addrs, addr) {
			return rec.Clone(), true
		}
	}
	return PeerRecord{}, false
}

// ExpireStalePeers removes discovered (non-manual) peers whose LastSeen exceeded ttl as of now.
func (s *Store) ExpireStalePeers(now time.Time, ttl time.Duration) []PeerRecord {
	if ttl <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var removed []PeerRecord
	for id, rec := range s.peers {
		if rec.Peer.IsExpired(now, ttl) {
			removed = append(removed, rec.Clone())
			delete(s.peers, id)
		}
	}
	sort.Slice(removed, func(i, j int) bool {
		return removed[i].Peer.ID < removed[j].Peer.ID
	})
	return removed
}

// PeersSnapshot returns a deep-copied, deterministically sorted snapshot of all peers.
func (s *Store) PeersSnapshot() []PeerRecord {
	s.mu.RLock()
	out := make([]PeerRecord, 0, len(s.peers))
	for _, rec := range s.peers {
		out = append(out, rec.Clone())
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Peer.Name != out[j].Peer.Name {
			return out[i].Peer.Name < out[j].Peer.Name
		}
		return out[i].Peer.ID < out[j].Peer.ID
	})
	return out
}

// ModelPeersSnapshot returns a snapshot of primary model.Peer entries for API/SSE responses.
func (s *Store) ModelPeersSnapshot() []model.Peer {
	recs := s.PeersSnapshot()
	out := make([]model.Peer, len(recs))
	for i, r := range recs {
		out[i] = r.Peer
	}
	return out
}

// RegisterOffer adds a pending IncomingOffer keyed by TransferID and returns a channel
// that receives exactly one OfferDecision (on accept, reject, TTL expiry, or control disconnect).
func (s *Store) RegisterOffer(offer model.IncomingOffer) (<-chan OfferDecision, error) {
	if strings.TrimSpace(offer.TransferID) == "" {
		return nil, errors.New("offer transfer_id must not be empty")
	}
	if offer.Status == "" {
		offer.Status = model.OfferPending
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.offers[offer.TransferID]; exists {
		return nil, fmt.Errorf("%w: %s", ErrOfferExists, offer.TransferID)
	}

	ch := make(chan OfferDecision, 1)
	s.offers[offer.TransferID] = &pendingOffer{
		offer:      offer,
		decisionCh: ch,
	}
	return ch, nil
}

// ResolveOffer resolves and removes a pending offer, notifying its waiting control handler
// after releasing the store mutex.
func (s *Store) ResolveOffer(transferID string, decision OfferDecision) (model.IncomingOffer, error) {
	s.mu.Lock()
	po, ok := s.offers[transferID]
	if !ok || po.resolved {
		s.mu.Unlock()
		return model.IncomingOffer{}, fmt.Errorf("%w: %s", ErrOfferNotFound, transferID)
	}
	po.resolved = true
	po.offer.Status = decision.Status
	offerCopy := po.offer
	ch := po.decisionCh
	delete(s.offers, transferID)
	s.mu.Unlock()

	decision.TransferID = transferID
	ch <- decision
	close(ch)
	return offerCopy, nil
}

// CancelOfferOnDisconnect cleans up a pending offer if its TCP control connection closes
// before the user accepts or rejects. Safe to call unconditionally via defer.
func (s *Store) CancelOfferOnDisconnect(transferID string) bool {
	s.mu.Lock()
	po, ok := s.offers[transferID]
	if !ok || po.resolved {
		s.mu.Unlock()
		return false
	}
	po.resolved = true
	po.offer.Status = model.OfferExpired
	ch := po.decisionCh
	delete(s.offers, transferID)
	s.mu.Unlock()

	ch <- OfferDecision{
		TransferID:   transferID,
		Status:       model.OfferExpired,
		Reason:       "CONTROL_DISCONNECTED",
		Disconnected: true,
	}
	close(ch)
	return true
}

// ExpireOffers removes all pending offers that have reached or passed ExpiresAt as of now,
// notifying their waiting control handlers outside the store mutex.
func (s *Store) ExpireOffers(now time.Time) []model.IncomingOffer {
	type expiredItem struct {
		offer model.IncomingOffer
		ch    chan OfferDecision
	}

	s.mu.Lock()
	var expired []expiredItem
	for id, po := range s.offers {
		if !po.resolved && po.offer.IsExpired(now) {
			po.resolved = true
			po.offer.Status = model.OfferExpired
			expired = append(expired, expiredItem{
				offer: po.offer,
				ch:    po.decisionCh,
			})
			delete(s.offers, id)
		}
	}
	s.mu.Unlock()

	out := make([]model.IncomingOffer, 0, len(expired))
	for _, item := range expired {
		item.ch <- OfferDecision{
			TransferID: item.offer.TransferID,
			Status:     model.OfferExpired,
			Reason:     "EXPIRED",
		}
		close(item.ch)
		out = append(out, item.offer)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].TransferID < out[j].TransferID
	})
	return out
}

// GetOffer returns a copy of a pending offer by TransferID.
func (s *Store) GetOffer(transferID string) (model.IncomingOffer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	po, ok := s.offers[transferID]
	if !ok {
		return model.IncomingOffer{}, false
	}
	return po.offer, true
}

// OffersSnapshot returns a copied, sorted snapshot of all currently pending offers.
func (s *Store) OffersSnapshot() []model.IncomingOffer {
	s.mu.RLock()
	out := make([]model.IncomingOffer, 0, len(s.offers))
	for _, po := range s.offers {
		out = append(out, po.offer)
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].TransferID < out[j].TransferID
	})
	return out
}

// AddTransfer registers a TransferJob keyed by its stable TransferID.
func (s *Store) AddTransfer(job model.TransferJob) error {
	if strings.TrimSpace(job.TransferID) == "" {
		return errors.New("transfer_id must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.transfers[job.TransferID]; exists {
		return fmt.Errorf("%w: %s", ErrTransferExists, job.TransferID)
	}
	s.transfers[job.TransferID] = cloneTransferJob(job)
	return nil
}

// GetTransfer returns a deep copy of the TransferJob for transferID.
func (s *Store) GetTransfer(transferID string) (model.TransferJob, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	job, ok := s.transfers[transferID]
	if !ok {
		return model.TransferJob{}, false
	}
	return cloneTransferJob(job), true
}

// SetWorkerPID records the OS worker process PID on an active transfer.
func (s *Store) SetWorkerPID(transferID string, workerPID int, now time.Time) (model.TransferJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.transfers[transferID]
	if !ok {
		return model.TransferJob{}, fmt.Errorf("%w: %s", ErrTransferNotFound, transferID)
	}
	if workerPID > 0 {
		job.WorkerPID = workerPID
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	job.UpdatedAt = now
	s.transfers[transferID] = job
	return cloneTransferJob(job), nil
}

// UpdateTransferState validates and applies a state transition on transferID.
func (s *Store) UpdateTransferState(transferID string, next model.TransferState, errMsg string, now time.Time) (model.TransferJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.transfers[transferID]
	if !ok {
		return model.TransferJob{}, fmt.Errorf("%w: %s", ErrTransferNotFound, transferID)
	}
	if err := job.Transition(next, now); err != nil {
		return model.TransferJob{}, err
	}
	if errMsg != "" {
		job.Error = errMsg
	}
	s.transfers[transferID] = job
	return cloneTransferJob(job), nil
}

// ApplyProgress updates transfer progress metrics, WorkerPID, and optional state transition.
func (s *Store) ApplyProgress(ev model.ProgressEvent) (model.TransferJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.transfers[ev.TransferID]
	if !ok {
		return model.TransferJob{}, fmt.Errorf("%w: %s", ErrTransferNotFound, ev.TransferID)
	}
	if err := job.ApplyProgress(ev); err != nil {
		return model.TransferJob{}, err
	}
	s.transfers[ev.TransferID] = job
	return cloneTransferJob(job), nil
}

// RemoveTransfer deletes a transfer from the active registry and returns its final copy.
func (s *Store) RemoveTransfer(transferID string) (model.TransferJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.transfers[transferID]
	if !ok {
		return model.TransferJob{}, false
	}
	delete(s.transfers, transferID)
	return cloneTransferJob(job), true
}

// TransfersSnapshot returns a deep-copied, deterministically sorted snapshot of all tracked transfers.
func (s *Store) TransfersSnapshot() []model.TransferJob {
	s.mu.RLock()
	out := make([]model.TransferJob, 0, len(s.transfers))
	for _, job := range s.transfers {
		out = append(out, cloneTransferJob(job))
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].TransferID < out[j].TransferID
	})
	return out
}

func cloneTransferJob(j model.TransferJob) model.TransferJob {
	cp := j
	if j.CompletedAt != nil {
		t := *j.CompletedAt
		cp.CompletedAt = &t
	}
	return cp
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
