package model

import "fmt"

// TransferState represents the lifecycle state of a file transfer.
type TransferState string

const (
	StateQueued         TransferState = "queued"
	StateAwaitingAccept TransferState = "awaiting_accept"
	StateHandshaking    TransferState = "handshaking"
	StateTransferring   TransferState = "transferring"
	StateRetrying       TransferState = "retrying"
	StateVerifying      TransferState = "verifying"
	StateCompleted      TransferState = "completed"
	StateFailed         TransferState = "failed"
	StateCancelled      TransferState = "cancelled"
)

// AllTransferStates lists every defined TransferState in lifecycle order.
var AllTransferStates = []TransferState{
	StateQueued,
	StateAwaitingAccept,
	StateHandshaking,
	StateTransferring,
	StateRetrying,
	StateVerifying,
	StateCompleted,
	StateFailed,
	StateCancelled,
}

var allowedTransitions = map[TransferState]map[TransferState]bool{
	StateQueued: {
		StateAwaitingAccept: true,
		StateHandshaking:    true,
		StateFailed:         true,
		StateCancelled:      true,
	},
	StateAwaitingAccept: {
		StateHandshaking: true,
		StateFailed:      true,
		StateCancelled:   true,
	},
	StateHandshaking: {
		StateTransferring: true,
		StateRetrying:     true,
		StateFailed:       true,
		StateCancelled:    true,
	},
	StateTransferring: {
		StateVerifying: true,
		StateRetrying:  true,
		StateFailed:    true,
		StateCancelled: true,
	},
	StateRetrying: {
		StateHandshaking:  true,
		StateTransferring: true,
		StateFailed:       true,
		StateCancelled:    true,
	},
	StateVerifying: {
		StateCompleted: true,
		StateFailed:    true,
		StateCancelled: true,
	},
	StateCompleted: {},
	StateFailed:    {},
	StateCancelled: {},
}

// Valid reports whether s is a recognized TransferState.
func (s TransferState) Valid() bool {
	_, ok := allowedTransitions[s]
	return ok
}

// IsTerminal reports whether s is a final transfer state.
func (s TransferState) IsTerminal() bool {
	switch s {
	case StateCompleted, StateFailed, StateCancelled:
		return true
	default:
		return false
	}
}

// CanTransition reports whether transitioning from s to target is permitted.
func (s TransferState) CanTransition(target TransferState) bool {
	targets, ok := allowedTransitions[s]
	if !ok {
		return false
	}
	return targets[target]
}

// ValidateTransition checks whether a transition from -> to is valid and returns
// a descriptive error otherwise.
func ValidateTransition(from, to TransferState) error {
	if !from.Valid() {
		return fmt.Errorf("invalid source transfer state: %q", from)
	}
	if !to.Valid() {
		return fmt.Errorf("invalid target transfer state: %q", to)
	}
	if !from.CanTransition(to) {
		return fmt.Errorf("illegal transfer state transition: %s -> %s", from, to)
	}
	return nil
}
