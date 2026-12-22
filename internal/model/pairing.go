package model

import "time"

// TrustedDevice is a device the user paired with by comparing codes.
type TrustedDevice struct {
	Fingerprint string    `json:"fingerprint"`
	Name        string    `json:"name"`
	PeerID      string    `json:"peer_id"`
	AutoAccept  bool      `json:"auto_accept"`
	PairedAt    time.Time `json:"paired_at"`
}

// PairingState is where a pairing stands on this device.
type PairingState string

const (
	PairingCompare   PairingState = "compare"   // both screens show the code
	PairingConfirmed PairingState = "confirmed" // said yes here, waiting for the other side
	PairingPaired    PairingState = "paired"
	PairingFailed    PairingState = "failed"
)

// Reasons a pairing failed.
const (
	PairingDeclined = "DECLINED" // someone said the codes differ, or closed it
	PairingExpired  = "EXPIRED"
	PairingLost     = "LOST" // the connection dropped
	PairingNotSaved = "NOT_SAVED"
)

// Pairing is one attempt to pair, as shown to the user.
type Pairing struct {
	ID          string       `json:"id"`
	PeerID      string       `json:"peer_id"`
	PeerName    string       `json:"peer_name"`
	Fingerprint string       `json:"fingerprint"`
	Code        string       `json:"code"` // six digits
	Incoming    bool         `json:"incoming"`
	State       PairingState `json:"state"`
	Reason      string       `json:"reason,omitempty"`
	ExpiresAt   time.Time    `json:"expires_at"`
}
