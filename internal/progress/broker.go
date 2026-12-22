package progress

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
)

const (
	// DefaultSubscriberQueueSize bounds per-subscriber pending events before coalescing.
	DefaultSubscriberQueueSize = 32

	// DefaultProgressInterval throttles intermediate progress events to max ~10/sec per job.
	DefaultProgressInterval = 100 * time.Millisecond

	// DefaultEMAAlpha is the smoothing factor for EMA transfer speed calculation.
	DefaultEMAAlpha = 0.30
)

// Config configures the SSE fan-out progress broker.
type Config struct {
	QueueSize        int
	ProgressInterval time.Duration
	EMAAlpha         float64
	Now              func() time.Time
}

// Event is a pre-encoded SSE event fanned out to subscribers.
type Event struct {
	Type       protocol.SSEEventType
	ID         string
	TransferID string
	Terminal   bool
	Payload    any
	Data       json.RawMessage
}

type jobRateState struct {
	lastSampleTime time.Time
	lastBytes      int64
	lastEmitTime   time.Time
	emaSpeedBPS    float64
	hasEMA         bool
}

// Broker fans out SSE events to subscribers with bounded queues, per-job ~10/sec
// intermediate progress throttling + EMA speed/ETA calculation, slow-subscriber
// intermediate coalescing, and guaranteed preservation of terminal events.
type Broker struct {
	queueSize        int
	progressInterval time.Duration
	emaAlpha         float64
	nowFn            func() time.Time

	nextID atomic.Uint64

	mu     sync.Mutex
	closed bool
	subs   map[*Subscription]struct{}
	rates  map[string]*jobRateState
}

// NewBroker constructs a progress Broker with defaults applied for unset Config fields.
func NewBroker(cfg Config) *Broker {
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = DefaultSubscriberQueueSize
	}
	if cfg.ProgressInterval <= 0 {
		cfg.ProgressInterval = DefaultProgressInterval
	}
	if cfg.EMAAlpha <= 0 || cfg.EMAAlpha > 1 {
		cfg.EMAAlpha = DefaultEMAAlpha
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Broker{
		queueSize:        cfg.QueueSize,
		progressInterval: cfg.ProgressInterval,
		emaAlpha:         cfg.EMAAlpha,
		nowFn:            cfg.Now,
		subs:             make(map[*Subscription]struct{}),
		rates:            make(map[string]*jobRateState),
	}
}

// Subscription receives fanned-out SSE Events until Close() or context cancellation.
type Subscription struct {
	broker  *Broker
	maxSize int

	mu       sync.Mutex
	queue    []Event
	closed   bool
	notify   chan struct{}
	abortCh  chan struct{}
	out      chan Event
	done     chan struct{}
	stopOnce sync.Once
}

// Subscribe registers a new subscriber with a bounded queue and returns a Subscription.
// Unsubscribes automatically when ctx is cancelled or when sub.Close() is called.
func (b *Broker) Subscribe(ctx context.Context) *Subscription {
	if ctx == nil {
		ctx = context.Background()
	}
	sub := &Subscription{
		broker:  b,
		maxSize: b.queueSize,
		queue:   make([]Event, 0, b.queueSize),
		notify:  make(chan struct{}, 1),
		abortCh: make(chan struct{}),
		out:     make(chan Event),
		done:    make(chan struct{}),
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(sub.abortCh)
		close(sub.out)
		close(sub.done)
		sub.closed = true
		return sub
	}
	b.subs[sub] = struct{}{}
	b.mu.Unlock()

	go sub.pump(ctx)
	return sub
}

// Events returns the subscriber's read-only event channel (closed when unsubscribed or broker closes).
func (s *Subscription) Events() <-chan Event {
	return s.out
}

// Close unsubscribes from the broker and stops the subscriber pump cleanly without deadlocking.
func (s *Subscription) Close() {
	s.stopOnce.Do(func() {
		s.broker.removeSub(s)
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		close(s.abortCh)
		s.signal()
	})
	<-s.done
}

func (s *Subscription) signal() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// enqueue appends ev to the subscriber's bounded queue:
//   - Intermediate SSEProgress events coalesce with any queued intermediate event for the same TransferID.
//   - When full, intermediate progress events are evicted/coalesced first; terminal events are NEVER dropped.
func (s *Subscription) enqueue(ev Event) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}

	isIntermediateProgress := ev.Type == protocol.SSEProgress && !ev.Terminal

	if isIntermediateProgress && ev.TransferID != "" {
		// Coalesce in place with any existing queued intermediate progress event for this job.
		for i := len(s.queue) - 1; i >= 0; i-- {
			if s.queue[i].Type == protocol.SSEProgress && !s.queue[i].Terminal && s.queue[i].TransferID == ev.TransferID {
				s.queue[i] = ev
				s.mu.Unlock()
				s.signal()
				return
			}
		}
	}

	if len(s.queue) >= s.maxSize {
		// Try evicting the oldest non-terminal progress event to preserve bounded memory.
		evictedIdx := -1
		for i := range s.queue {
			if s.queue[i].Type == protocol.SSEProgress && !s.queue[i].Terminal {
				evictedIdx = i
				break
			}
		}
		if evictedIdx >= 0 {
			s.queue = append(s.queue[:evictedIdx], s.queue[evictedIdx+1:]...)
		} else if isIntermediateProgress {
			// Queue is full of critical/terminal events; drop this intermediate progress update.
			s.mu.Unlock()
			return
		}
		// Terminal & critical events are ALWAYS appended (never dropped).
	}

	s.queue = append(s.queue, ev)
	s.mu.Unlock()
	s.signal()
}

func (s *Subscription) pump(ctx context.Context) {
	defer close(s.done)
	defer close(s.out)
	defer s.broker.removeSub(s)

	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			ev := s.queue[0]
			s.queue = s.queue[1:]
			s.mu.Unlock()

			select {
			case s.out <- ev:
				continue
			case <-s.abortCh:
				return
			case <-ctx.Done():
				s.mu.Lock()
				s.closed = true
				s.mu.Unlock()
				return
			}
		}
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()

		select {
		case <-s.notify:
		case <-s.abortCh:
			return
		case <-ctx.Done():
			s.mu.Lock()
			s.closed = true
			s.mu.Unlock()
			return
		}
	}
}

func (b *Broker) removeSub(sub *Subscription) {
	b.mu.Lock()
	delete(b.subs, sub)
	b.mu.Unlock()
}

// SubscriberCount returns the number of active SSE subscribers.
func (b *Broker) SubscriberCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// Close shuts down the broker and cleanly closes all subscriber streams without blocking
// on slow or detached subscribers.
func (b *Broker) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	subs := make([]*Subscription, 0, len(b.subs))
	for sub := range b.subs {
		subs = append(subs, sub)
	}
	b.subs = make(map[*Subscription]struct{})
	b.mu.Unlock()

	for _, sub := range subs {
		sub.Close()
	}
}

// PublishProgress updates EMA speed & ETA for ev.TransferID, throttles intermediate
// emissions to ~10/sec per job, and fans out the enriched ProgressEvent to all subscribers.
// Returns the enriched ProgressEvent and whether it was emitted (false if throttled).
func (b *Broker) PublishProgress(ev model.ProgressEvent) (model.ProgressEvent, bool) {
	now := ev.Timestamp
	if now.IsZero() {
		now = b.nowFn()
		ev.Timestamp = now
	}

	terminal := ev.State.IsTerminal()
	emit := true

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return ev, false
	}

	st, ok := b.rates[ev.TransferID]
	if !ok {
		st = &jobRateState{
			lastSampleTime: now,
			lastBytes:      ev.BytesTransferred,
		}
		b.rates[ev.TransferID] = st
	} else {
		dt := now.Sub(st.lastSampleTime).Seconds()
		deltaBytes := ev.BytesTransferred - st.lastBytes
		if dt > 0 && deltaBytes >= 0 {
			instBPS := float64(deltaBytes) / dt
			if !st.hasEMA {
				st.emaSpeedBPS = instBPS
				st.hasEMA = true
			} else {
				st.emaSpeedBPS = b.emaAlpha*instBPS + (1-b.emaAlpha)*st.emaSpeedBPS
			}
			st.lastSampleTime = now
			st.lastBytes = ev.BytesTransferred
		}
	}

	if st.hasEMA {
		ev.SpeedBPS = st.emaSpeedBPS
		if st.emaSpeedBPS > 0 && ev.TotalBytes > ev.BytesTransferred {
			ev.ETASeconds = float64(ev.TotalBytes-ev.BytesTransferred) / st.emaSpeedBPS
		} else {
			ev.ETASeconds = 0
		}
	}

	// Throttle intermediate progress events (max ~10/sec per job).
	// Never throttle terminal events or first emission.
	if !terminal && !st.lastEmitTime.IsZero() && now.Sub(st.lastEmitTime) < b.progressInterval {
		emit = false
	} else {
		st.lastEmitTime = now
	}
	if terminal {
		delete(b.rates, ev.TransferID)
	}
	b.mu.Unlock()

	if !emit {
		return ev, false
	}

	b.publish(protocol.SSEProgress, ev.TransferID, terminal, ev)
	return ev, true
}

// PublishTransferDone publishes a guaranteed terminal SSETransferDone event and clears
// any per-job EMA throttle state.
func (b *Broker) PublishTransferDone(job model.TransferJob) {
	b.mu.Lock()
	delete(b.rates, job.TransferID)
	b.mu.Unlock()

	jobCopy := job
	if job.CompletedAt != nil {
		t := *job.CompletedAt
		jobCopy.CompletedAt = &t
	}
	b.publish(protocol.SSETransferDone, job.TransferID, true, protocol.TransferActionResponse{
		TransferID: job.TransferID,
		State:      job.State,
		Job:        &jobCopy,
	})
}

// PublishSnapshot fans out a full StateResponse snapshot event.
func (b *Broker) PublishSnapshot(state protocol.StateResponse) {
	b.publish(protocol.SSESnapshot, "", false, state)
}

// PublishPeers fans out an updated peer table event.
func (b *Broker) PublishPeers(peers []model.Peer) {
	b.publish(protocol.SSEPeers, "", false, protocol.PeersResponse{Peers: peers})
}

// PublishOffer fans out an incoming offer event.
func (b *Broker) PublishOffer(offer model.IncomingOffer) {
	b.publish(protocol.SSEOffer, offer.TransferID, false, offer)
}

// PublishHistory fans out an updated transfer history list.
func (b *Broker) PublishHistory(records []model.HistoryRecord) {
	b.publish(protocol.SSEHistory, "", false, protocol.HistoryResponse{Records: records})
}

// PublishNode fans out this node's name and ghost mode after a change.
func (b *Broker) PublishNode(node protocol.NodeResponse) {
	b.publish(protocol.SSENode, "", false, node)
}

// PublishPairing fans out one step of a pairing.
func (b *Broker) PublishPairing(p model.Pairing) {
	b.publish(protocol.SSEPairing, "", false, p)
}

// PublishTrusted fans out the paired devices after a change.
func (b *Broker) PublishTrusted(devices []model.TrustedDevice) {
	b.publish(protocol.SSETrusted, "", false, protocol.TrustedResponse{Devices: devices})
}

// PublishPhones fans out the invite, the asking phone and the connected ones after a change.
func (b *Broker) PublishPhones(st model.PhoneState) {
	b.publish(protocol.SSEPhones, "", false, st)
}

// PublishShared fans out this node's shared file list after a change.
func (b *Broker) PublishShared(files []protocol.FileMeta) {
	b.publish(protocol.SSEShared, "", false, protocol.SharedResponse{Files: files})
}

func (b *Broker) publish(evType protocol.SSEEventType, transferID string, terminal bool, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	id := strconv.FormatUint(b.nextID.Add(1), 10)
	ev := Event{
		Type:       evType,
		ID:         id,
		TransferID: transferID,
		Terminal:   terminal,
		Payload:    payload,
		Data:       raw,
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	subs := make([]*Subscription, 0, len(b.subs))
	for sub := range b.subs {
		subs = append(subs, sub)
	}
	b.mu.Unlock()

	for _, sub := range subs {
		sub.enqueue(ev)
	}
}
