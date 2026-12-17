package model

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPeerAddrAndExpiry(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	p := Peer{
		ID:       MustNewUUID(),
		Name:     "Alice-PC",
		IP:       "192.168.1.42",
		Port:     9000,
		LastSeen: base,
		Manual:   false,
	}
	if got := p.Addr(); got != "192.168.1.42:9000" {
		t.Fatalf("Peer.Addr() = %q, want %q", got, "192.168.1.42:9000")
	}
	if p.IsExpired(base.Add(9*time.Second), 10*time.Second) {
		t.Fatal("expected discovered peer not to be expired before TTL")
	}
	if !p.IsExpired(base.Add(10*time.Second), 10*time.Second) {
		t.Fatal("expected discovered peer to expire at TTL boundary")
	}

	// Manual peers do not expire via UDP TTL.
	p.Manual = true
	if p.IsExpired(base.Add(time.Hour), 10*time.Second) {
		t.Fatal("expected manual peer never to expire")
	}
}

func TestIncomingOfferTTLExpiry(t *testing.T) {
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)

	offer, err := NewIncomingOffer(
		"",
		"peer-1",
		"Bob-Laptop",
		"192.168.1.50:9000",
		"slides.pdf",
		2048,
		now,
		0, // defaults to DefaultOfferTTL (60s)
	)
	if err != nil {
		t.Fatalf("NewIncomingOffer() error: %v", err)
	}
	if !IsValidUUIDv4(offer.TransferID) {
		t.Fatalf("expected generated v4 UUID for TransferID, got %q", offer.TransferID)
	}
	if offer.Status != OfferPending {
		t.Fatalf("Status = %q, want %q", offer.Status, OfferPending)
	}
	if want := now.Add(DefaultOfferTTL); !offer.ExpiresAt.Equal(want) {
		t.Fatalf("ExpiresAt = %v, want %v", offer.ExpiresAt, want)
	}

	if offer.IsExpired(now.Add(59 * time.Second)) {
		t.Fatal("offer should not be expired at 59s")
	}
	if rem := offer.RemainingTTL(now.Add(45 * time.Second)); rem != 15*time.Second {
		t.Fatalf("RemainingTTL at +45s = %v, want 15s", rem)
	}
	if !offer.IsExpired(now.Add(60 * time.Second)) {
		t.Fatal("offer should be expired at exact 60s TTL boundary")
	}
	if !offer.IsExpired(now.Add(61 * time.Second)) {
		t.Fatal("offer should be expired after 60s TTL")
	}
	if rem := offer.RemainingTTL(now.Add(65 * time.Second)); rem != 0 {
		t.Fatalf("RemainingTTL after expiry = %v, want 0", rem)
	}
}

func TestTransferJobLifecycleAndProgress(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)

	job, err := NewTransferJob(
		"",
		DirectionRecv,
		KindPull,
		"peer-2",
		"Charlie-PC",
		"192.168.1.60:9000",
		"archive.zip",
		1000,
		t0,
	)
	if err != nil {
		t.Fatalf("NewTransferJob() error: %v", err)
	}
	origID := job.TransferID
	if !IsValidUUIDv4(origID) {
		t.Fatalf("expected valid UUIDv4 TransferID, got %q", origID)
	}
	if job.State != StateQueued {
		t.Fatalf("initial state = %q, want %q", job.State, StateQueued)
	}

	if err := job.Transition(StateHandshaking, t0.Add(time.Second)); err != nil {
		t.Fatalf("transition to handshaking failed: %v", err)
	}

	// Progress event sets WorkerPID and transitions to transferring.
	ev := ProgressEvent{
		TransferID:       origID,
		WorkerPID:        4242,
		State:            StateTransferring,
		BytesTransferred: 500,
		TotalBytes:       1000,
		SpeedBPS:         250,
		ETASeconds:       2.0,
		Timestamp:        t0.Add(2 * time.Second),
	}
	if err := job.ApplyProgress(ev); err != nil {
		t.Fatalf("ApplyProgress() error: %v", err)
	}
	if job.TransferID != origID {
		t.Fatalf("TransferID mutated from %q to %q", origID, job.TransferID)
	}
	if job.WorkerPID != 4242 {
		t.Fatalf("WorkerPID = %d, want 4242", job.WorkerPID)
	}
	if job.State != StateTransferring {
		t.Fatalf("State = %q, want %q", job.State, StateTransferring)
	}
	if pct := job.ProgressPercent(); pct != 50 {
		t.Fatalf("ProgressPercent() = %v, want 50", pct)
	}

	// Mismatched TransferID must be rejected.
	badEv := ev
	badEv.TransferID = MustNewUUID()
	if err := job.ApplyProgress(badEv); err == nil {
		t.Fatal("expected error for mismatched TransferID in ProgressEvent")
	}

	// Complete via verifying -> completed.
	if err := job.ApplyProgress(ProgressEvent{
		TransferID:       origID,
		WorkerPID:        4242,
		State:            StateVerifying,
		BytesTransferred: 1000,
		TotalBytes:       1000,
		SHA256:           "deadbeef",
		Timestamp:        t0.Add(4 * time.Second),
	}); err != nil {
		t.Fatalf("ApplyProgress(verifying) error: %v", err)
	}
	if err := job.ApplyProgress(ProgressEvent{
		TransferID:       origID,
		WorkerPID:        4242,
		State:            StateCompleted,
		BytesTransferred: 1000,
		TotalBytes:       1000,
		SHA256:           "deadbeef",
		Verified:         true,
		Timestamp:        t0.Add(5 * time.Second),
	}); err != nil {
		t.Fatalf("ApplyProgress(completed) error: %v", err)
	}
	if job.CompletedAt == nil || !job.CompletedAt.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("CompletedAt = %v, want %v", job.CompletedAt, t0.Add(5*time.Second))
	}

	// History conversion preserves stable TransferID, WorkerPID, SHA256, Verified, and terminal state.
	rec := job.ToHistoryRecord()
	if rec.TransferID != origID || rec.WorkerPID != 4242 || rec.SHA256 != "deadbeef" || !rec.Verified || rec.State != StateCompleted {
		t.Fatalf("unexpected HistoryRecord: %+v", rec)
	}
	if !rec.StartedAt.Equal(t0) || !rec.FinishedAt.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("unexpected HistoryRecord timestamps: start=%v finish=%v", rec.StartedAt, rec.FinishedAt)
	}

	// JSON round-trip check.
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatalf("json.Marshal(job) error: %v", err)
	}
	var decoded TransferJob
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(job) error: %v", err)
	}
	if decoded.TransferID != origID || decoded.WorkerPID != 4242 || decoded.State != StateCompleted {
		t.Fatalf("decoded TransferJob mismatch: %+v", decoded)
	}
}

func TestNewTransferJobValidation(t *testing.T) {
	now := time.Now().UTC()
	if _, err := NewTransferJob("", "sideways", KindPull, "p", "n", "127.0.0.1:9000", "a.txt", 10, now); err == nil {
		t.Fatal("expected error for invalid direction")
	}
	if _, err := NewTransferJob("", DirectionSend, "stream", "p", "n", "127.0.0.1:9000", "a.txt", 10, now); err == nil {
		t.Fatal("expected error for invalid kind")
	}
	if _, err := NewTransferJob("", DirectionSend, KindPush, "p", "n", "127.0.0.1:9000", "a.txt", -1, now); err == nil {
		t.Fatal("expected error for negative file size")
	}
}
