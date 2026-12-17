package protocol

import (
	"errors"
	"fmt"
	"strings"
)

// FileMeta carries wire metadata for a file being listed, pulled, or offered.
type FileMeta struct {
	Name        string `json:"name"`
	RelPath     string `json:"rel_path"`
	Size        int64  `json:"size"`
	ModTimeUnix int64  `json:"mod_time_unix"`
	SHA256      string `json:"sha256,omitempty"`
}

// Validate checks basic invariants on FileMeta.
func (f FileMeta) Validate() error {
	if strings.TrimSpace(f.Name) == "" {
		return errors.New("file metadata name must not be empty")
	}
	if strings.TrimSpace(f.RelPath) == "" {
		return errors.New("file metadata rel_path must not be empty")
	}
	if f.Size < 0 {
		return fmt.Errorf("file metadata size cannot be negative: %d", f.Size)
	}
	return nil
}

// HelloMsg opens a TCP control session and identifies the connecting peer.
type HelloMsg struct {
	PeerID  string `json:"peer_id"`
	Name    string `json:"name"`
	TCPPort int    `json:"tcp_port"`
	Version uint8  `json:"version"`
}

// ListReqMsg requests the remote peer's shared/ directory catalog.
type ListReqMsg struct{}

// ListRespMsg returns the peer's shared/ directory catalog.
type ListRespMsg struct {
	PeerID   string     `json:"peer_id"`
	PeerName string     `json:"peer_name"`
	Files    []FileMeta `json:"files"`
}

// PullReqMsg requests a file download from the remote peer's shared/ directory.
// Offset is chosen by the receiver (which owns any existing .part file).
type PullReqMsg struct {
	TransferID string `json:"transfer_id"`
	RelPath    string `json:"rel_path"`
	Offset     int64  `json:"offset"`
}

// PushOfferMsg offers a file to a remote peer for approval within TTLSeconds (~60s).
type PushOfferMsg struct {
	TransferID string   `json:"transfer_id"`
	SenderID   string   `json:"sender_id"`
	SenderName string   `json:"sender_name"`
	File       FileMeta `json:"file"`
	TTLSeconds int      `json:"ttl_seconds,omitempty"`
}

// AcceptMsg accepts a PUSH_OFFER. Offset is chosen by the receiver (which owns .part).
type AcceptMsg struct {
	TransferID string `json:"transfer_id"`
	Offset     int64  `json:"offset"`
}

// RejectMsg declines or expires a PUSH_OFFER.
type RejectMsg struct {
	TransferID string `json:"transfer_id"`
	Reason     string `json:"reason"`
}

// RedirectMsg directs the active peer to connect to the passive worker's ephemeral port
// with a one-time Token bound strictly to TransferID.
type RedirectMsg struct {
	TransferID string   `json:"transfer_id"`
	Port       int      `json:"port"`
	Token      string   `json:"token"`
	Offset     int64    `json:"offset,omitempty"`
	File       FileMeta `json:"file,omitempty"`
}

// TokenAuthMsg is the first frame sent by the active worker on the redirected data port.
type TokenAuthMsg struct {
	TransferID string `json:"transfer_id"`
	Token      string `json:"token"`
}

// HashReportMsg conveys the final SHA-256 checksum and byte count after streaming chunks.
type HashReportMsg struct {
	TransferID string `json:"transfer_id"`
	SHA256     string `json:"sha256"`
	TotalBytes int64  `json:"total_bytes"`
}

// AckMsg acknowledges TOKEN_AUTH or HASH_REPORT verification.
type AckMsg struct {
	TransferID string `json:"transfer_id"`
	OK         bool   `json:"ok"`
	Message    string `json:"message,omitempty"`
}

// ErrMsg communicates a structured control or data channel error.
type ErrMsg struct {
	TransferID string `json:"transfer_id,omitempty"`
	Code       string `json:"code"`
	Message    string `json:"message"`
}
