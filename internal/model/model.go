package model

import (
	"fmt"
	"net"
	"strconv"
	"time"
)

// DefaultOfferTTL is the default acceptance window for an incoming PUSH_OFFER.
const DefaultOfferTTL = 60 * time.Second

// TransferDirection indicates whether the local node is sending or receiving bytes.
type TransferDirection string

const (
	DirectionSend TransferDirection = "send"
	DirectionRecv TransferDirection = "recv"
)

// Valid reports whether d is a known transfer direction.
func (d TransferDirection) Valid() bool {
	return d == DirectionSend || d == DirectionRecv
}

// TransferKind distinguishes pull (download) from push (upload offer) workflows.
type TransferKind string

const (
	KindPull TransferKind = "pull"
	KindPush TransferKind = "push"
)

// Valid reports whether k is a known transfer kind.
func (k TransferKind) Valid() bool {
	return k == KindPull || k == KindPush
}

// OfferStatus tracks the decision state of an IncomingOffer.
type OfferStatus string

const (
	OfferPending  OfferStatus = "pending"
	OfferAccepted OfferStatus = "accepted"
	OfferRejected OfferStatus = "rejected"
	OfferExpired  OfferStatus = "expired"
)

// Peer represents another LANShare node discovered via UDP broadcast or added manually.
type Peer struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	IP       string    `json:"ip"`
	Port     int       `json:"port"`
	LastSeen time.Time `json:"last_seen"`
	Manual   bool      `json:"manual"`
	// Fingerprint is the key of the paired device proved at this address, or "".
	Fingerprint string `json:"fingerprint,omitempty"`
	// NameBorrowed marks a device that uses a paired device's name without its key.
	NameBorrowed bool `json:"name_borrowed,omitempty"`
}

// Addr returns the host:port TCP control address of the peer.
func (p Peer) Addr() string {
	return net.JoinHostPort(p.IP, strconv.Itoa(p.Port))
}

// IsExpired reports whether a discovered (non-manual) peer has exceeded ttl as of now.
func (p Peer) IsExpired(now time.Time, ttl time.Duration) bool {
	if p.Manual {
		return false
	}
	if ttl <= 0 {
		return false
	}
	return !now.Before(p.LastSeen.Add(ttl))
}

// FileEntry describes a file exposed in a peer's shared/ directory.
type FileEntry struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	SHA256  string    `json:"sha256,omitempty"`
}

// IncomingOffer represents a pending PUSH_OFFER awaiting user accept/reject before ExpiresAt.
type IncomingOffer struct {
	TransferID string      `json:"transfer_id"`
	SenderID   string      `json:"sender_id"`
	SenderName string      `json:"sender_name"`
	SenderAddr string      `json:"sender_addr"`
	FileName   string      `json:"file_name"`
	FileSize   int64       `json:"file_size"`
	SHA256     string      `json:"sha256,omitempty"`
	CreatedAt  time.Time   `json:"created_at"`
	ExpiresAt  time.Time   `json:"expires_at"`
	Status     OfferStatus `json:"status"`
	// Trusted means the sender proved the key of a paired device. NameBorrowed means it
	// uses a paired device's name without that key.
	Trusted      bool `json:"trusted,omitempty"`
	NameBorrowed bool `json:"name_borrowed,omitempty"`
	BatchInfo
	// BatchFiles lists at most 100 manifest entries; BatchCount is the total.
	BatchFiles []BatchFile `json:"batch_files,omitempty"`
}

// NewIncomingOffer constructs a pending IncomingOffer with ExpiresAt = now + ttl
// (defaulting to DefaultOfferTTL when ttl <= 0).
func NewIncomingOffer(
	transferID, senderID, senderName, senderAddr, fileName string,
	fileSize int64,
	now time.Time,
	ttl time.Duration,
) (IncomingOffer, error) {
	if transferID == "" {
		var err error
		transferID, err = NewUUID()
		if err != nil {
			return IncomingOffer{}, err
		}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if ttl <= 0 {
		ttl = DefaultOfferTTL
	}
	return IncomingOffer{
		TransferID: transferID,
		SenderID:   senderID,
		SenderName: senderName,
		SenderAddr: senderAddr,
		FileName:   fileName,
		FileSize:   fileSize,
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
		Status:     OfferPending,
	}, nil
}

// IsExpired reports whether the offer has reached or passed ExpiresAt as of now.
func (o IncomingOffer) IsExpired(now time.Time) bool {
	if o.ExpiresAt.IsZero() {
		return true
	}
	return !now.Before(o.ExpiresAt)
}

// RemainingTTL returns the remaining time until ExpiresAt, clamped at 0.
func (o IncomingOffer) RemainingTTL(now time.Time) time.Duration {
	if o.IsExpired(now) {
		return 0
	}
	return o.ExpiresAt.Sub(now)
}

// TransferJob holds the authoritative live state for an active or finished transfer.
type TransferJob struct {
	TransferID       string            `json:"transfer_id"`
	Direction        TransferDirection `json:"direction"`
	Kind             TransferKind      `json:"kind"`
	PeerID           string            `json:"peer_id"`
	PeerName         string            `json:"peer_name"`
	PeerAddr         string            `json:"peer_addr"`
	FileName         string            `json:"file_name"`
	FilePath         string            `json:"file_path,omitempty"`
	FileSize         int64             `json:"file_size"`
	BytesTransferred int64             `json:"bytes_transferred"`
	SpeedBPS         float64           `json:"speed_bps"`
	ETASeconds       float64           `json:"eta_seconds"`
	SHA256           string            `json:"sha256,omitempty"`
	Verified         bool              `json:"verified"`
	State            TransferState     `json:"state"`
	WorkerPID        int               `json:"worker_pid"`
	Error            string            `json:"error,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
	CompletedAt      *time.Time        `json:"completed_at,omitempty"`
	BatchInfo
}

// NewTransferJob creates a new TransferJob in StateQueued with a stable TransferID.
func NewTransferJob(
	transferID string,
	direction TransferDirection,
	kind TransferKind,
	peerID, peerName, peerAddr, fileName string,
	fileSize int64,
	now time.Time,
) (TransferJob, error) {
	if !direction.Valid() {
		return TransferJob{}, fmt.Errorf("invalid transfer direction: %q", direction)
	}
	if !kind.Valid() {
		return TransferJob{}, fmt.Errorf("invalid transfer kind: %q", kind)
	}
	if fileSize < 0 {
		return TransferJob{}, fmt.Errorf("file size cannot be negative: %d", fileSize)
	}
	if transferID == "" {
		var err error
		transferID, err = NewUUID()
		if err != nil {
			return TransferJob{}, err
		}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return TransferJob{
		TransferID: transferID,
		Direction:  direction,
		Kind:       kind,
		PeerID:     peerID,
		PeerName:   peerName,
		PeerAddr:   peerAddr,
		FileName:   fileName,
		FileSize:   fileSize,
		State:      StateQueued,
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

// Transition moves the job to target if the transition is permitted.
func (j *TransferJob) Transition(target TransferState, now time.Time) error {
	if err := ValidateTransition(j.State, target); err != nil {
		return err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	j.State = target
	j.UpdatedAt = now
	if target.IsTerminal() {
		t := now
		j.CompletedAt = &t
	}
	return nil
}

// ApplyProgress updates transfer metrics, WorkerPID, and optional state from a ProgressEvent.
func (j *TransferJob) ApplyProgress(ev ProgressEvent) error {
	if ev.TransferID != j.TransferID {
		return fmt.Errorf("progress event transfer_id mismatch: got %q, want %q", ev.TransferID, j.TransferID)
	}
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	if ev.State != "" && ev.State != j.State {
		if err := j.Transition(ev.State, ts); err != nil {
			return err
		}
	}
	if ev.WorkerPID > 0 {
		j.WorkerPID = ev.WorkerPID
	}
	if ev.TotalBytes > 0 {
		j.FileSize = ev.TotalBytes
	}
	if ev.BytesTransferred >= 0 {
		j.BytesTransferred = ev.BytesTransferred
	}
	if ev.SpeedBPS >= 0 {
		j.SpeedBPS = ev.SpeedBPS
	}
	if ev.ETASeconds >= 0 {
		j.ETASeconds = ev.ETASeconds
	}
	if ev.SHA256 != "" {
		j.SHA256 = ev.SHA256
	}
	if ev.Verified {
		j.Verified = true
	}
	if ev.Error != "" {
		j.Error = ev.Error
	}
	j.UpdatedAt = ts
	return nil
}

// ProgressPercent returns completion percentage in [0, 100].
func (j TransferJob) ProgressPercent() float64 {
	if j.FileSize <= 0 {
		if j.State == StateCompleted {
			return 100
		}
		return 0
	}
	pct := (float64(j.BytesTransferred) / float64(j.FileSize)) * 100
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

// BatchInfo tags a record that belongs to a multi-file send. All fields are zero
// (and omitted from JSON) for a single-file transfer. BatchIndex is 1-based.
type BatchInfo struct {
	BatchID    string `json:"batch_id,omitempty"`
	BatchIndex int    `json:"batch_index,omitempty"`
	BatchCount int    `json:"batch_count,omitempty"`
	BatchName  string `json:"batch_name,omitempty"`
	BatchBytes int64  `json:"batch_bytes,omitempty"`
}

// BatchFile is one manifest entry shown with a batch offer. Name is the path
// inside the batch, with forward slashes.
type BatchFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// ToHistoryRecord converts a TransferJob snapshot into a persistent HistoryRecord.
func (j TransferJob) ToHistoryRecord() HistoryRecord {
	finished := j.UpdatedAt
	if j.CompletedAt != nil {
		finished = *j.CompletedAt
	}
	return HistoryRecord{
		TransferID:       j.TransferID,
		Direction:        j.Direction,
		Kind:             j.Kind,
		PeerID:           j.PeerID,
		PeerName:         j.PeerName,
		PeerAddr:         j.PeerAddr,
		FileName:         j.FileName,
		FileSize:         j.FileSize,
		BytesTransferred: j.BytesTransferred,
		SHA256:           j.SHA256,
		Verified:         j.Verified,
		State:            j.State,
		WorkerPID:        j.WorkerPID,
		Error:            j.Error,
		StartedAt:        j.CreatedAt,
		FinishedAt:       finished,
		FilePath:         j.FilePath,
		BatchInfo:        j.BatchInfo,
	}
}

// ProgressEvent is emitted over IPC/SSE to report live progress and WorkerPID for a transfer.
type ProgressEvent struct {
	TransferID       string        `json:"transfer_id"`
	WorkerPID        int           `json:"worker_pid"`
	State            TransferState `json:"state,omitempty"`
	BytesTransferred int64         `json:"bytes_transferred"`
	TotalBytes       int64         `json:"total_bytes"`
	SpeedBPS         float64       `json:"speed_bps"`
	ETASeconds       float64       `json:"eta_seconds"`
	SHA256           string        `json:"sha256,omitempty"`
	Verified         bool          `json:"verified,omitempty"`
	Error            string        `json:"error,omitempty"`
	Timestamp        time.Time     `json:"timestamp"`
	BatchInfo
}

// HistoryRecord is a single persisted line written to history/history.jsonl.
type HistoryRecord struct {
	TransferID       string            `json:"transfer_id"`
	Direction        TransferDirection `json:"direction"`
	Kind             TransferKind      `json:"kind"`
	PeerID           string            `json:"peer_id"`
	PeerName         string            `json:"peer_name"`
	PeerAddr         string            `json:"peer_addr"`
	FileName         string            `json:"file_name"`
	FileSize         int64             `json:"file_size"`
	BytesTransferred int64             `json:"bytes_transferred"`
	SHA256           string            `json:"sha256,omitempty"`
	Verified         bool              `json:"verified"`
	State            TransferState     `json:"state"`
	WorkerPID        int               `json:"worker_pid"`
	Error            string            `json:"error,omitempty"`
	StartedAt        time.Time         `json:"started_at"`
	FinishedAt       time.Time         `json:"finished_at"`
	// FilePath is where a received file was saved, relative to downloads.
	FilePath string `json:"file_path,omitempty"`
	BatchInfo
}
