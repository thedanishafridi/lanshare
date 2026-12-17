package model

import "testing"

func TestTransferStateDefinitions(t *testing.T) {
	expected := []TransferState{
		"queued",
		"awaiting_accept",
		"handshaking",
		"transferring",
		"retrying",
		"verifying",
		"completed",
		"failed",
		"cancelled",
	}

	if len(AllTransferStates) != len(expected) {
		t.Fatalf("AllTransferStates length = %d, want %d", len(AllTransferStates), len(expected))
	}
	for i, s := range expected {
		if AllTransferStates[i] != s {
			t.Fatalf("AllTransferStates[%d] = %q, want %q", i, AllTransferStates[i], s)
		}
		if !s.Valid() {
			t.Fatalf("expected state %q to be valid", s)
		}
	}

	if TransferState("unknown").Valid() {
		t.Fatal("expected unknown state to be invalid")
	}

	for _, s := range AllTransferStates {
		wantTerminal := s == StateCompleted || s == StateFailed || s == StateCancelled
		if got := s.IsTerminal(); got != wantTerminal {
			t.Fatalf("state %q IsTerminal() = %v, want %v", s, got, wantTerminal)
		}
	}
}

func TestValidateTransitionAllowedPaths(t *testing.T) {
	paths := []struct {
		name   string
		states []TransferState
	}{
		{
			name:   "pull_happy_path",
			states: []TransferState{StateQueued, StateHandshaking, StateTransferring, StateVerifying, StateCompleted},
		},
		{
			name:   "push_happy_path",
			states: []TransferState{StateQueued, StateAwaitingAccept, StateHandshaking, StateTransferring, StateVerifying, StateCompleted},
		},
		{
			name:   "retry_during_handshake_and_transfer",
			states: []TransferState{StateQueued, StateHandshaking, StateRetrying, StateHandshaking, StateTransferring, StateRetrying, StateTransferring, StateVerifying, StateCompleted},
		},
		{
			name:   "verify_hash_mismatch_fail",
			states: []TransferState{StateQueued, StateHandshaking, StateTransferring, StateVerifying, StateFailed},
		},
		{
			name:   "offer_rejected_or_cancelled",
			states: []TransferState{StateQueued, StateAwaitingAccept, StateCancelled},
		},
		{
			name:   "offer_expired_fail",
			states: []TransferState{StateQueued, StateAwaitingAccept, StateFailed},
		},
		{
			name:   "cancel_mid_transfer",
			states: []TransferState{StateQueued, StateHandshaking, StateTransferring, StateCancelled},
		},
	}

	for _, tc := range paths {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < len(tc.states)-1; i++ {
				from, to := tc.states[i], tc.states[i+1]
				if err := ValidateTransition(from, to); err != nil {
					t.Fatalf("expected legal transition %s -> %s, got error: %v", from, to, err)
				}
			}
		})
	}
}

func TestValidateTransitionRejectsIllegalMoves(t *testing.T) {
	illegal := []struct {
		from TransferState
		to   TransferState
	}{
		// Cannot skip handshaking or verifying to reach completed.
		{StateQueued, StateTransferring},
		{StateQueued, StateVerifying},
		{StateQueued, StateCompleted},
		{StateAwaitingAccept, StateTransferring},
		{StateAwaitingAccept, StateCompleted},
		{StateHandshaking, StateVerifying},
		{StateHandshaking, StateCompleted},
		{StateTransferring, StateCompleted},
		{StateRetrying, StateVerifying},
		{StateRetrying, StateCompleted},
		// Cannot move backwards arbitrarily.
		{StateVerifying, StateTransferring},
		{StateVerifying, StateQueued},
		{StateTransferring, StateQueued},
		// Self-transitions are rejected.
		{StateQueued, StateQueued},
		{StateTransferring, StateTransferring},
		// Invalid state names.
		{TransferState("bogus"), StateQueued},
		{StateQueued, TransferState("bogus")},
	}

	for _, tc := range illegal {
		if err := ValidateTransition(tc.from, tc.to); err == nil {
			t.Errorf("expected error for illegal transition %s -> %s, got nil", tc.from, tc.to)
		}
	}

	// Terminal states cannot transition to any state (including themselves).
	terminals := []TransferState{StateCompleted, StateFailed, StateCancelled}
	for _, term := range terminals {
		for _, target := range AllTransferStates {
			if err := ValidateTransition(term, target); err == nil {
				t.Errorf("expected terminal state %s to reject transition to %s", term, target)
			}
		}
	}
}
