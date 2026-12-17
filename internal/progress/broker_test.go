package progress

import (
	"context"
	"math"
	"testing"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
)

func TestBrokerSSEFanOutToMultipleSubscribers(t *testing.T) {
	broker := NewBroker(Config{QueueSize: 16, ProgressInterval: 10 * time.Millisecond})
	defer broker.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sub1 := broker.Subscribe(ctx)
	sub2 := broker.Subscribe(ctx)
	sub3 := broker.Subscribe(ctx)
	if got := broker.SubscriberCount(); got != 3 {
		t.Fatalf("SubscriberCount() = %d, want 3", got)
	}

	broker.PublishPeers([]model.Peer{{ID: "p1", Name: "Alice", IP: "127.0.0.1", Port: 9000}})
	broker.PublishOffer(model.IncomingOffer{TransferID: "t1", FileName: "notes.pdf", FileSize: 1024, Status: model.OfferPending})
	broker.PublishTransferDone(model.TransferJob{TransferID: "t1", State: model.StateCompleted})

	wantTypes := []protocol.SSEEventType{protocol.SSEPeers, protocol.SSEOffer, protocol.SSETransferDone}
	for idx, sub := range []*Subscription{sub1, sub2, sub3} {
		for _, want := range wantTypes {
			select {
			case ev := <-sub.Events():
				if ev.Type != want {
					t.Fatalf("sub[%d] got event %s, want %s", idx, ev.Type, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("sub[%d] timed out waiting for %s", idx, want)
			}
		}
	}

	sub1.Close()
	if got := broker.SubscriberCount(); got != 2 {
		t.Fatalf("SubscriberCount() after Close = %d, want 2", got)
	}
}

func TestProgressThrottlingAndEMASpeedETA(t *testing.T) {
	broker := NewBroker(Config{
		QueueSize:        32,
		ProgressInterval: 100 * time.Millisecond,
		EMAAlpha:         0.5,
	})
	defer broker.Close()

	sub := broker.Subscribe(context.Background())
	defer sub.Close()

	t0 := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	const tid = "job-ema-1"

	// First event at t0 (0 bytes): emitted immediately.
	_, emitted0 := broker.PublishProgress(model.ProgressEvent{
		TransferID:       tid,
		WorkerPID:        1001,
		State:            model.StateTransferring,
		BytesTransferred: 0,
		TotalBytes:       10000,
		Timestamp:        t0,
	})
	if !emitted0 {
		t.Fatal("expected first progress event to emit")
	}

	// Burst within 100ms window (20ms, 50ms, 80ms) must be throttled!
	for _, ms := range []int{20, 50, 80} {
		_, emitted := broker.PublishProgress(model.ProgressEvent{
			TransferID:       tid,
			WorkerPID:        1001,
			State:            model.StateTransferring,
			BytesTransferred: int64(ms * 10),
			TotalBytes:       10000,
			Timestamp:        t0.Add(time.Duration(ms) * time.Millisecond),
		})
		if emitted {
			t.Fatalf("expected progress at +%dms to be throttled (<100ms)", ms)
		}
	}

	// At +100ms (1000 bytes -> inst speed 10000 B/s): emitted with EMA speed & ETA.
	ev100, emitted100 := broker.PublishProgress(model.ProgressEvent{
		TransferID:       tid,
		WorkerPID:        1001,
		State:            model.StateTransferring,
		BytesTransferred: 1000,
		TotalBytes:       10000,
		Timestamp:        t0.Add(100 * time.Millisecond),
	})
	if !emitted100 {
		t.Fatal("expected progress at +100ms to emit")
	}
	if ev100.SpeedBPS <= 0 || ev100.ETASeconds <= 0 {
		t.Fatalf("expected positive EMA speed & ETA at +100ms, got speed=%v eta=%v", ev100.SpeedBPS, ev100.ETASeconds)
	}

	// At +200ms (+2000 bytes in 0.1s -> inst speed 20000 B/s; EMA with alpha=0.5 blends previous EMA and 20000).
	ev200, emitted200 := broker.PublishProgress(model.ProgressEvent{
		TransferID:       tid,
		WorkerPID:        1001,
		State:            model.StateTransferring,
		BytesTransferred: 3000,
		TotalBytes:       10000,
		Timestamp:        t0.Add(200 * time.Millisecond),
	})
	if !emitted200 {
		t.Fatal("expected progress at +200ms to emit")
	}
	wantEMA := 0.5*20000 + 0.5*ev100.SpeedBPS
	if math.Abs(ev200.SpeedBPS-wantEMA) > 1.0 {
		t.Fatalf("EMA speed = %.2f, want ~%.2f", ev200.SpeedBPS, wantEMA)
	}
	wantETA := float64(10000-3000) / ev200.SpeedBPS
	if math.Abs(ev200.ETASeconds-wantETA) > 0.01 {
		t.Fatalf("ETA = %.4fs, want ~%.4fs", ev200.ETASeconds, wantETA)
	}
}

func TestSlowSubscriberCoalescingAndTerminalPreservation(t *testing.T) {
	// Tiny queue (3) and tiny throttle interval so we blast 50 intermediate events
	// plus 3 distinct terminal events (completed, failed, cancelled) while the
	// subscriber is paused/slow.
	broker := NewBroker(Config{
		QueueSize:        3,
		ProgressInterval: time.Nanosecond,
	})
	defer broker.Close()

	sub := broker.Subscribe(context.Background())
	defer sub.Close()

	base := time.Now().UTC()

	// Blast 50 intermediate progress updates for job-1 without reading from sub.
	for i := 1; i <= 50; i++ {
		broker.PublishProgress(model.ProgressEvent{
			TransferID:       "job-1",
			WorkerPID:        2001,
			State:            model.StateTransferring,
			BytesTransferred: int64(i * 100),
			TotalBytes:       10000,
			Timestamp:        base.Add(time.Duration(i) * time.Millisecond),
		})
	}

	// Publish all 3 terminal event types across jobs while subscriber is STILL slow!
	broker.PublishTransferDone(model.TransferJob{TransferID: "job-1", State: model.StateCompleted})
	broker.PublishTransferDone(model.TransferJob{TransferID: "job-2", State: model.StateFailed, Error: "disk full"})
	broker.PublishTransferDone(model.TransferJob{TransferID: "job-3", State: model.StateCancelled})

	// Also push more intermediate progress on job-4 to confirm terminal events are never evicted.
	for i := 1; i <= 10; i++ {
		broker.PublishProgress(model.ProgressEvent{
			TransferID:       "job-4",
			WorkerPID:        2004,
			State:            model.StateTransferring,
			BytesTransferred: int64(i * 50),
			TotalBytes:       5000,
			Timestamp:        base.Add(time.Duration(100+i) * time.Millisecond),
		})
	}

	// Drain events from the slow subscriber until all 3 terminal events arrive (plus trailing coalesced progress).
	var progressCount int
	gotTerminal := make(map[string]model.TransferState)
	timeout := time.After(3 * time.Second)

	for len(gotTerminal) < 3 {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("subscription closed unexpectedly before delivering all terminal events")
			}
			switch ev.Type {
			case protocol.SSEProgress:
				progressCount++
			case protocol.SSETransferDone:
				resp, ok := ev.Payload.(protocol.TransferActionResponse)
				if !ok {
					t.Fatalf("unexpected SSETransferDone payload type: %T", ev.Payload)
				}
				gotTerminal[resp.TransferID] = resp.State
			}
		case <-timeout:
			t.Fatalf("timed out waiting for terminal events; got %+v", gotTerminal)
		}
	}
	broker.Close()

	if progressCount >= 20 {
		t.Fatalf("expected slow subscriber intermediate progress to coalesce well below 60, got %d", progressCount)
	}

	wantTerminal := map[string]model.TransferState{
		"job-1": model.StateCompleted,
		"job-2": model.StateFailed,
		"job-3": model.StateCancelled,
	}
	for id, wantState := range wantTerminal {
		if gotState, ok := gotTerminal[id]; !ok || gotState != wantState {
			t.Fatalf("missing or mismatched terminal event for %s: got %q (present=%v), want %q", id, gotState, ok, wantState)
		}
	}
}
