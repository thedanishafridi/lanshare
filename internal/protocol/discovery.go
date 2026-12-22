package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// ProtocolVersion is the current wire protocol version for UDP beacons and TCP frames.
	// Version 2 carries every TCP frame inside TLS 1.3.
	ProtocolVersion uint8 = 2

	// MaxBeaconSize bounds UDP discovery datagram payloads.
	MaxBeaconSize = 4096
)

var (
	// ErrInvalidBeacon indicates a syntactically or semantically invalid discovery beacon.
	ErrInvalidBeacon = errors.New("invalid discovery beacon")
)

// DiscoveryBeacon is broadcast over UDP for LAN peer discovery.
// Intentionally excludes HTTPPort; the local Web UI is bound to loopback only.
type DiscoveryBeacon struct {
	PeerID        string `json:"peer_id"`
	Name          string `json:"name"`
	TCPPort       int    `json:"tcp_port"`
	Version       uint8  `json:"version"`
	TimestampUnix int64  `json:"timestamp_unix"`
}

// Validate checks that all required DiscoveryBeacon fields are populated and in range.
func (b DiscoveryBeacon) Validate() error {
	if strings.TrimSpace(b.PeerID) == "" {
		return fmt.Errorf("%w: peer_id must not be empty", ErrInvalidBeacon)
	}
	if strings.TrimSpace(b.Name) == "" {
		return fmt.Errorf("%w: name must not be empty", ErrInvalidBeacon)
	}
	if b.TCPPort < 1 || b.TCPPort > 65535 {
		return fmt.Errorf("%w: tcp_port %d out of range [1,65535]", ErrInvalidBeacon, b.TCPPort)
	}
	if b.Version != ProtocolVersion {
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidBeacon, b.Version)
	}
	if b.TimestampUnix <= 0 {
		return fmt.Errorf("%w: timestamp_unix must be positive", ErrInvalidBeacon)
	}
	return nil
}

// EncodeBeacon validates and marshals a DiscoveryBeacon into JSON bytes for UDP broadcast.
func EncodeBeacon(b DiscoveryBeacon) ([]byte, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return nil, fmt.Errorf("marshal discovery beacon: %w", err)
	}
	if len(data) > MaxBeaconSize {
		return nil, fmt.Errorf("%w: encoded size %d exceeds max %d", ErrInvalidBeacon, len(data), MaxBeaconSize)
	}
	return data, nil
}

// DecodeBeacon strictly unmarshals and validates a UDP DiscoveryBeacon datagram.
func DecodeBeacon(data []byte) (DiscoveryBeacon, error) {
	if len(data) == 0 {
		return DiscoveryBeacon{}, fmt.Errorf("%w: empty payload", ErrInvalidBeacon)
	}
	if len(data) > MaxBeaconSize {
		return DiscoveryBeacon{}, fmt.Errorf("%w: payload size %d exceeds max %d", ErrInvalidBeacon, len(data), MaxBeaconSize)
	}
	var b DiscoveryBeacon
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return DiscoveryBeacon{}, fmt.Errorf("%w: malformed json: %v", ErrInvalidBeacon, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return DiscoveryBeacon{}, fmt.Errorf("%w: trailing data after json object", ErrInvalidBeacon)
	}
	if err := b.Validate(); err != nil {
		return DiscoveryBeacon{}, err
	}
	return b, nil
}
