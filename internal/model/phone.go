package model

import "time"

// Phone is a phone's browser that the user let in.
type Phone struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	ConnectedAt time.Time `json:"connected_at"`
}

// PhoneState is everything the UI shows about phones.
type PhoneState struct {
	// Invite is the code on screen; nil when no new phone can join.
	Invite *PhoneInvite `json:"invite,omitempty"`
	// Asking is the phone that scanned the code and waits for an answer.
	Asking *Phone  `json:"asking,omitempty"`
	Phones []Phone `json:"phones"`
}

// PhoneInvite is one QR code. It works once and only until ExpiresAt.
type PhoneInvite struct {
	URL       string    `json:"url"`
	QRPath    string    `json:"qr_path"` // SVG path data
	QRSize    int       `json:"qr_size"` // modules on a side
	ExpiresAt time.Time `json:"expires_at"`
}
