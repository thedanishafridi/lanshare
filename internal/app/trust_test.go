package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
	"lanshare/internal/transfer"
)

// startPairing has a contact b and returns the pairing as each side shows it.
func startPairing(t *testing.T, a, b *Node) (onA, onB model.Pairing) {
	t.Helper()
	onA, err := a.Supervisor().StartPairing(context.Background(), loopbackAddr(b))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the other screen to show the code", func() bool {
		p := b.Supervisor().PairingSnapshot()
		if p != nil {
			onB = *p
		}
		return p != nil
	})
	return onA, onB
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func pair(t *testing.T, a, b *Node) {
	t.Helper()
	onA, onB := startPairing(t, a, b)
	if onA.Code != onB.Code || len(onA.Code) != 6 {
		t.Fatalf("codes differ: %q and %q", onA.Code, onB.Code)
	}
	if err := a.Supervisor().AnswerPairing(onA.ID, true); err != nil {
		t.Fatal(err)
	}
	if len(b.trust.List()) != 0 {
		t.Fatal("trusted before both people said yes")
	}
	if err := b.Supervisor().AnswerPairing(onB.ID, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both devices to store the pairing", func() bool {
		return len(a.trust.List()) == 1 && len(b.trust.List()) == 1
	})
}

func noOffer(t *testing.T, p batchPair) {
	t.Helper()
	select {
	case o := <-p.offers:
		t.Fatalf("asked about %q", o.FileName)
	default:
	}
}

func TestPairedDeviceSendsWithoutAsking(t *testing.T) {
	p := startBatchPair(t)
	pair(t, p.a, p.b)

	send := func(name string) <-chan batchResult {
		return sendBatchAsync(p, stage(t, p.a, map[string][]byte{name: []byte("hello " + name)}, name))
	}
	send("one.txt")
	if j := p.received(t); j.State != model.StateCompleted {
		t.Fatalf("receive ended %s", j.State)
	}
	noOffer(t, p)

	key := p.b.trust.List()[0].Fingerprint
	if key != p.a.device.Fingerprint() {
		t.Fatal("stored somebody else's key")
	}
	if err := p.b.trust.SetAutoAccept(key, false); err != nil {
		t.Fatal(err)
	}
	send("two.txt")
	if o := p.offer(t); !o.Trusted {
		t.Fatal("a paired device's offer is not marked as trusted")
	} else if _, err := p.b.AcceptOffer(context.Background(), o.TransferID); err != nil {
		t.Fatal(err)
	}
	p.received(t)

	if err := p.b.trust.Remove(key); err != nil {
		t.Fatal(err)
	}
	send("three.txt")
	if o := p.offer(t); o.Trusted {
		t.Fatal("a removed device is still trusted")
	} else if _, err := p.b.RejectOffer(o.TransferID, "USER_REJECTED"); err != nil {
		t.Fatal(err)
	}
}

func TestPairingNeedsBothPeople(t *testing.T) {
	p := startBatchPair(t)
	onA, onB := startPairing(t, p.a, p.b)
	if _, err := p.a.Supervisor().StartPairing(context.Background(), loopbackAddr(p.b)); err != transfer.ErrPairingBusy {
		t.Fatalf("second pairing: %v", err)
	}
	if err := p.a.Supervisor().AnswerPairing(onA.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := p.b.Supervisor().AnswerPairing(onB.ID, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the pairing to end", func() bool {
		return p.a.Supervisor().PairingSnapshot() == nil && p.b.Supervisor().PairingSnapshot() == nil
	})
	if len(p.a.trust.List())+len(p.b.trust.List()) != 0 {
		t.Fatal("a declined pairing was stored")
	}
}

// An impostor copies everything a device announces, but not its key.
func TestCopiedNameAndIDIsNotTrusted(t *testing.T) {
	p := startBatchPair(t)
	known := testDevice("the real one").Fingerprint()
	const id = "6d1f8a52-6f0e-4c57-9a55-0f3a1f0f7f01"
	if err := p.b.trust.Put(model.TrustedDevice{Fingerprint: known, Name: "Raw", PeerID: id, AutoAccept: true}); err != nil {
		t.Fatal(err)
	}
	rawOffer(t, p.b, id, protocol.PushOfferMsg{
		TransferID: model.MustNewUUID(),
		File:       protocol.FileMeta{Name: "a.txt", RelPath: "a.txt", Size: 5},
	})
	o := p.offer(t)
	if o.Trusted || !o.NameBorrowed {
		t.Fatalf("trusted=%v name_borrowed=%v", o.Trusted, o.NameBorrowed)
	}
	if got := p.b.trust.List()[0].Fingerprint; got != known {
		t.Fatal("the impostor's key replaced the real one")
	}
}

// Sending to a paired device must not reach another machine that took over its ID.
func TestSendToPairedDeviceInsistsOnItsKey(t *testing.T) {
	p := startBatchPair(t)
	err := p.a.trust.Put(model.TrustedDevice{
		Fingerprint: testDevice("the real one").Fingerprint(), Name: "Receiver", PeerID: p.b.PeerID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	files := stage(t, p.a, map[string][]byte{"secret.txt": []byte("x")}, "secret.txt")
	job, _, err := (&nodeWebBackend{node: p.a}).StartPushBatch(ctx, p.b.PeerID(), loopbackAddr(p.b), files)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the send to fail", func() bool {
		j, ok := p.a.Store().GetTransfer(job.TransferID)
		return ok && j.State == model.StateFailed
	})
	noOffer(t, p)
}

// A relay that waits to see the other number before choosing its own is caught.
func TestPairingRefusesAChangedNumber(t *testing.T) {
	p := startBatchPair(t)
	conn := dialAs(t, "relay", loopbackAddr(p.b))
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	hello := protocol.HelloMsg{PeerID: model.MustNewUUID(), Name: "Relay", TCPPort: 1, Version: protocol.ProtocolVersion}
	if _, err := transfer.ExchangeHello(context.Background(), conn, hello); err != nil {
		t.Fatal(err)
	}
	say := func(step protocol.PairStep, value string) {
		if err := protocol.WriteJSONFrame(conn, protocol.MsgPair, protocol.PairMsg{Step: step, Value: value}); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte("lanshare pairing commit v1|" + strings.Repeat("a", 64)))
	say(protocol.PairCommit, hex.EncodeToString(sum[:]))
	if _, err := protocol.ReadFrame(conn); err != nil {
		t.Fatal(err)
	}
	say(protocol.PairReveal, strings.Repeat("b", 64))
	if _, err := protocol.ReadFrame(conn); err == nil {
		t.Fatal("the pairing went on")
	}
	if p.b.Supervisor().PairingSnapshot() != nil {
		t.Fatal("a code was shown")
	}
}

func TestPairedDevicesSurviveARestart(t *testing.T) {
	path := t.TempDir() + "/trusted.json"
	book, err := secure.OpenBook(path)
	if err != nil {
		t.Fatal(err)
	}
	key := testDevice("kept").Fingerprint()
	if err := book.Put(model.TrustedDevice{Fingerprint: key, Name: "Kept", AutoAccept: true}); err != nil {
		t.Fatal(err)
	}
	again, err := secure.OpenBook(path)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := again.Get(key); !ok || !d.AutoAccept || d.Name != "Kept" {
		t.Fatalf("reopened list holds %+v", again.List())
	}
	if _, ok := again.Get(""); ok {
		t.Fatal("an empty key matched")
	}
}
