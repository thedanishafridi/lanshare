package syncstate

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lanshare/internal/model"
)

func TestPeerTableMultiAddressHeartbeatAndExpiry(t *testing.T) {
	store := NewStore(3)
	t0 := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)

	pid := model.MustNewUUID()
	rec1, changed := store.UpsertPeer(model.Peer{
		ID:       pid,
		Name:     "Alice-PC",
		IP:       "192.168.1.10",
		Port:     9000,
		LastSeen: t0,
	})
	if !changed || len(rec1.Addrs) != 1 || rec1.Addrs[0] != "192.168.1.10:9000" {
		t.Fatalf("unexpected initial upsert: rec=%+v changed=%v", rec1, changed)
	}

	// Same peer observed on a second interface / address with a newer heartbeat.
	rec2, changed := store.UpsertPeer(model.Peer{
		ID:       pid,
		Name:     "Alice-PC",
		IP:       "10.0.0.10",
		Port:     9000,
		LastSeen: t0.Add(2 * time.Second),
	})
	if !changed || len(rec2.Addrs) != 2 {
		t.Fatalf("expected 2 addresses on multi-homed peer, got %+v (changed=%v)", rec2, changed)
	}

	// FindPeerByAddr finds the peer via either address.
	if found, ok := store.FindPeerByAddr("192.168.1.10:9000"); !ok || found.Peer.ID != pid {
		t.Fatalf("FindPeerByAddr(first) failed: %+v, %v", found, ok)
	}
	if found, ok := store.FindPeerByAddr("10.0.0.10:9000"); !ok || found.Peer.ID != pid {
		t.Fatalf("FindPeerByAddr(second) failed: %+v, %v", found, ok)
	}

	// Add a manual peer and verify stale expiry removes only the discovered peer.
	manualID := model.MustNewUUID()
	store.UpsertPeer(model.Peer{
		ID:       manualID,
		Name:     "Manual-Peer",
		IP:       "192.168.1.99",
		Port:     9001,
		LastSeen: t0,
		Manual:   true,
	})

	// Before expiry (t0 + 11s vs LastSeen t0+2s with 10s TTL).
	if removed := store.ExpireStalePeers(t0.Add(11*time.Second), 10*time.Second); len(removed) != 0 {
		t.Fatalf("expected 0 expired peers at +11s, got %+v", removed)
	}
	// At expiry (t0 + 12s).
	removed := store.ExpireStalePeers(t0.Add(12*time.Second), 10*time.Second)
	if len(removed) != 1 || removed[0].Peer.ID != pid {
		t.Fatalf("expected discovered peer to expire, got %+v", removed)
	}
	snap := store.PeersSnapshot()
	if len(snap) != 1 || snap[0].Peer.ID != manualID {
		t.Fatalf("expected manual peer to survive expiry, got %+v", snap)
	}
}

func TestPendingOffersAcceptRejectTTLExpiryAndDisconnectCleanup(t *testing.T) {
	store := NewStore(3)
	now := time.Date(2026, 12, 17, 19, 0, 0, 0, time.UTC)

	// 1. Accept path.
	offer1, err := model.NewIncomingOffer("", "p1", "Alice", "192.168.1.10:9000", "a.bin", 100, now, 60*time.Second)
	if err != nil {
		t.Fatalf("NewIncomingOffer: %v", err)
	}
	ch1, err := store.RegisterOffer(offer1)
	if err != nil {
		t.Fatalf("RegisterOffer: %v", err)
	}
	if _, err := store.ResolveOffer(offer1.TransferID, OfferDecision{Status: model.OfferAccepted, Offset: 32}); err != nil {
		t.Fatalf("ResolveOffer(accept): %v", err)
	}
	dec1 := <-ch1
	if dec1.Status != model.OfferAccepted || dec1.Offset != 32 || dec1.Disconnected {
		t.Fatalf("unexpected accept decision: %+v", dec1)
	}

	// 2. TTL expiry path.
	offer2, _ := model.NewIncomingOffer("", "p2", "Bob", "192.168.1.20:9000", "b.bin", 200, now, 60*time.Second)
	ch2, err := store.RegisterOffer(offer2)
	if err != nil {
		t.Fatalf("RegisterOffer(2): %v", err)
	}
	expired := store.ExpireOffers(now.Add(60 * time.Second))
	if len(expired) != 1 || expired[0].TransferID != offer2.TransferID {
		t.Fatalf("expected offer2 to expire, got %+v", expired)
	}
	dec2 := <-ch2
	if dec2.Status != model.OfferExpired || dec2.Reason != "EXPIRED" {
		t.Fatalf("unexpected expiry decision: %+v", dec2)
	}

	// 3. Control connection disconnect cleanup path.
	offer3, _ := model.NewIncomingOffer("", "p3", "Charlie", "192.168.1.30:9000", "c.bin", 300, now, 60*time.Second)
	ch3, err := store.RegisterOffer(offer3)
	if err != nil {
		t.Fatalf("RegisterOffer(3): %v", err)
	}
	if !store.CancelOfferOnDisconnect(offer3.TransferID) {
		t.Fatal("expected CancelOfferOnDisconnect to clean up pending offer3")
	}
	dec3 := <-ch3
	if !dec3.Disconnected || dec3.Status != model.OfferExpired {
		t.Fatalf("unexpected disconnect decision: %+v", dec3)
	}
	if len(store.OffersSnapshot()) != 0 {
		t.Fatalf("expected 0 pending offers after cleanup, got %d", len(store.OffersSnapshot()))
	}
}

func TestSendSemaphoreBoundsConcurrencyAndRespectsContext(t *testing.T) {
	sem := NewSendSemaphore(2)
	ctx := context.Background()

	if err := sem.Acquire(ctx); err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	if err := sem.Acquire(ctx); err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	if sem.InUse() != 2 || sem.Capacity() != 2 {
		t.Fatalf("InUse=%d Capacity=%d, want 2/2", sem.InUse(), sem.Capacity())
	}
	if sem.TryAcquire() {
		t.Fatal("TryAcquire should fail when semaphore is full")
	}

	// Third acquire must block until timeout if no permit is released.
	shortCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if err := sem.Acquire(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded when full, got %v", err)
	}

	// Release one permit -> Acquire succeeds immediately.
	if err := sem.Release(); err != nil {
		t.Fatalf("Release 1: %v", err)
	}
	if err := sem.Acquire(ctx); err != nil {
		t.Fatalf("Acquire after release: %v", err)
	}
	_ = sem.Release()
	_ = sem.Release()
	if err := sem.Release(); !errors.Is(err, ErrSemaphoreUnderflow) {
		t.Fatalf("expected ErrSemaphoreUnderflow on extra Release, got %v", err)
	}
}

func TestStoreMultiGoroutineStressRace(t *testing.T) {
	store := NewStore(3)
	const workers = 16
	const iters = 40

	var maxObserved atomic.Int64
	var currentInUse atomic.Int64
	var wg sync.WaitGroup

	// Concurrent peer heartbeats, snapshots, offers, transfers, and semaphore gating.
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			now := time.Now().UTC()
			peerID := fmt.Sprintf("peer-%d", id%4)

			for i := 0; i < iters; i++ {
				store.UpsertPeer(model.Peer{
					ID:       peerID,
					Name:     fmt.Sprintf("Node-%d", id%4),
					IP:       fmt.Sprintf("192.168.1.%d", 10+id),
					Port:     9000 + (i % 2),
					LastSeen: now.Add(time.Duration(i) * time.Millisecond),
				})

				// Snapshot mutations by caller must never affect internal store state.
				peers := store.PeersSnapshot()
				if len(peers) > 0 && len(peers[0].Addrs) > 0 {
					peers[0].Addrs[0] = "mutated"
				}

				// Offer register + resolve or disconnect.
				offer, err := model.NewIncomingOffer("", peerID, "N", "127.0.0.1:9000", "f.bin", 10, now, time.Minute)
				if err == nil {
					if ch, regErr := store.RegisterOffer(offer); regErr == nil {
						if i%2 == 0 {
							_, _ = store.ResolveOffer(offer.TransferID, OfferDecision{Status: model.OfferRejected, Reason: "NO"})
						} else {
							store.CancelOfferOnDisconnect(offer.TransferID)
						}
						<-ch
					}
				}
				_ = store.OffersSnapshot()

				// Transfer job add, PID update, progress, and snapshot.
				job, err := model.NewTransferJob("", model.DirectionSend, model.KindPull, peerID, "N", "127.0.0.1:9000", "f.bin", 100, now)
				if err == nil && store.AddTransfer(job) == nil {
					_, _ = store.SetWorkerPID(job.TransferID, 1000+id, now)
					_, _ = store.UpdateTransferState(job.TransferID, model.StateHandshaking, "", now)
					_, _ = store.ApplyProgress(model.ProgressEvent{
						TransferID:       job.TransferID,
						WorkerPID:        1000 + id,
						State:            model.StateTransferring,
						BytesTransferred: 50,
						TotalBytes:       100,
						Timestamp:        now,
					})
					_ = store.TransfersSnapshot()
					store.RemoveTransfer(job.TransferID)
				}

				// SendSemaphore bound verification under contention.
				if err := store.SendSemaphore().Acquire(context.Background()); err == nil {
					cur := currentInUse.Add(1)
					for {
						prev := maxObserved.Load()
						if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
							break
						}
					}
					time.Sleep(100 * time.Microsecond)
					currentInUse.Add(-1)
					_ = store.SendSemaphore().Release()
				}
			}
		}(g)
	}

	wg.Wait()

	if max := maxObserved.Load(); max > 3 {
		t.Fatalf("SendSemaphore exceeded limit 3: maxObserved=%d", max)
	}
	if store.SendSemaphore().InUse() != 0 {
		t.Fatalf("expected 0 permits held after stress test, got %d", store.SendSemaphore().InUse())
	}
}

func TestRenameManualPeerReplacesOnlyPlaceholderName(t *testing.T) {
	store := NewStore(1)
	store.UpsertPeer(model.Peer{ID: ManualPeerID("127.0.0.1:9002"), Name: "127.0.0.1:9002", IP: "127.0.0.1", Port: 9002, Manual: true})
	store.UpsertPeer(model.Peer{ID: ManualPeerID("127.0.0.1:9003"), Name: "Chosen", IP: "127.0.0.1", Port: 9003, Manual: true})
	store.UpsertPeer(model.Peer{ID: "disc-1", Name: "10.0.0.5:9000", IP: "10.0.0.5", Port: 9000})

	if _, ok := store.RenameManualPeer("127.0.0.1:9002", "  "); ok {
		t.Fatal("blank HELLO name must not rename")
	}
	rec, ok := store.RenameManualPeer("127.0.0.1:9002", "Bob")
	if !ok || rec.Peer.Name != "Bob" {
		t.Fatalf("placeholder not renamed: ok=%v rec=%+v", ok, rec)
	}
	rec, ok = store.RenameManualPeer("127.0.0.1:9002", "Other")
	if !ok || rec.Peer.Name != "Other" {
		t.Fatalf("a learned name must follow a later HELLO: ok=%v rec=%+v", ok, rec)
	}
	// Re-registering by address alone keeps the learned name.
	rec, _ = store.UpsertPeer(model.Peer{ID: ManualPeerID("127.0.0.1:9002"), Name: "127.0.0.1:9002", IP: "127.0.0.1", Port: 9002, Manual: true})
	if rec.Peer.Name != "Other" {
		t.Fatalf("address placeholder overwrote a learned name: %+v", rec)
	}
	if _, ok := store.RenameManualPeer("127.0.0.1:9003", "Bob"); ok {
		t.Fatal("a user-chosen name must be kept")
	}
	if _, ok := store.RenameManualPeer("10.0.0.5:9000", "Eve"); ok {
		t.Fatal("discovered (non-manual) peers are not renamed here")
	}
	if _, ok := store.RenameManualPeer("127.0.0.1:1", "Nobody"); ok {
		t.Fatal("unknown address must not create a peer")
	}
}
