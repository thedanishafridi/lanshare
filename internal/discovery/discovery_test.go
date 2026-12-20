package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/syncstate"
)

func TestComputeBroadcastAndInterfaceIsolation(t *testing.T) {
	b1 := ComputeBroadcastIPv4(net.ParseIP("192.168.1.42"), net.CIDRMask(24, 32))
	if b1 == nil || b1.String() != "192.168.1.255" {
		t.Fatalf("ComputeBroadcastIPv4(/24) = %v, want 192.168.1.255", b1)
	}
	b2 := ComputeBroadcastIPv4(net.ParseIP("10.20.5.7"), net.CIDRMask(20, 32))
	if b2 == nil || b2.String() != "10.20.15.255" {
		t.Fatalf("ComputeBroadcastIPv4(/20) = %v, want 10.20.15.255", b2)
	}
	if ComputeBroadcastIPv4(net.ParseIP("::1"), net.CIDRMask(128, 128)) != nil {
		t.Fatal("expected nil broadcast for IPv6")
	}
	if ComputeBroadcastIPv4(net.ParseIP("192.168.1.1"), net.CIDRMask(32, 32)) != nil {
		t.Fatal("expected nil broadcast for /32 host mask")
	}

	// Simulate broken virtual/WSL/VPN adapter alongside healthy Wi-Fi & Ethernet interfaces.
	ifaces := []net.Interface{
		{Index: 1, Name: "Loopback", Flags: net.FlagUp | net.FlagLoopback},
		{Index: 2, Name: "DownAdapter", Flags: 0},
		{Index: 3, Name: "vEthernet (WSL / Hyper-V)", Flags: net.FlagUp | net.FlagBroadcast},
		{Index: 4, Name: "Wi-Fi", Flags: net.FlagUp | net.FlagBroadcast},
		{Index: 5, Name: "Ethernet", Flags: net.FlagUp | net.FlagBroadcast},
	}

	targets, errs := enumerateBroadcastTargetsFrom(ifaces, func(iface net.Interface) ([]net.Addr, error) {
		switch iface.Name {
		case "vEthernet (WSL / Hyper-V)":
			return nil, errors.New("simulated virtual adapter error")
		case "Wi-Fi":
			return []net.Addr{
				&net.IPNet{IP: net.ParseIP("192.168.10.25"), Mask: net.CIDRMask(24, 32)},
				&net.IPNet{IP: net.ParseIP("169.254.1.5"), Mask: net.CIDRMask(16, 32)}, // link-local skipped
			}, nil
		case "Ethernet":
			return []net.Addr{
				&net.IPNet{IP: net.ParseIP("10.0.1.5"), Mask: net.CIDRMask(24, 32)},
			}, nil
		default:
			return nil, nil
		}
	})

	if len(errs) != 1 {
		t.Fatalf("expected 1 isolated interface error, got %d: %v", len(errs), errs)
	}
	if len(targets) != 2 {
		t.Fatalf("expected 2 healthy broadcast targets despite broken virtual adapter, got %+v", targets)
	}
	if targets[0].BroadcastIP.String() != "10.0.1.255" || targets[1].BroadcastIP.String() != "192.168.10.255" {
		t.Fatalf("unexpected broadcast targets: %+v", targets)
	}
}

func TestListenUDPReuseAllowsMultipleLocalBinders(t *testing.T) {
	ctx := context.Background()
	c1, err := ListenUDPReuse(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenUDPReuse(1) error: %v", err)
	}
	defer c1.Close()

	addr := c1.LocalAddr().String()
	c2, err := ListenUDPReuse(ctx, addr)
	if err != nil {
		t.Fatalf("ListenUDPReuse(2 on same %s) error: %v", addr, err)
	}
	defer c2.Close()
}

func TestDiscoveryLoopbackSelfIgnoreManualPeerAndExpiry(t *testing.T) {
	store := syncstate.NewStore(3)
	selfID := model.MustNewUUID()
	remoteID := model.MustNewUUID()

	discoveredCh := make(chan syncstate.PeerRecord, 8)
	expiredCh := make(chan syncstate.PeerRecord, 8)

	svc, err := NewService(Config{
		PeerID:                    selfID,
		Name:                      "Self-Node",
		TCPPort:                   9100,
		ListenAddr:                "127.0.0.1:0",
		ManualPeers:               []string{"192.168.1.77:9001"},
		DisableInterfaceBroadcast: true,
		BroadcastInterval:         time.Hour, // manual trigger / direct datagrams only
		PeerTTL:                   120 * time.Millisecond,
		ExpiryInterval:            25 * time.Millisecond,
		OnPeerUpdate: func(rec syncstate.PeerRecord, changed bool) {
			if changed && !rec.Peer.Manual {
				discoveredCh <- rec
			}
		},
		OnPeerExpired: func(rec syncstate.PeerRecord) {
			expiredCh <- rec
		},
	}, store)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer svc.Stop()

	// Manual peer must already be present in syncstate.
	if _, ok := store.FindPeerByAddr("192.168.1.77:9001"); !ok {
		t.Fatal("expected manual --peer to be registered on Start")
	}

	targetAddr := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: svc.BoundPort()}
	sender, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP sender: %v", err)
	}
	defer sender.Close()

	// 1. Send a self-beacon (must be ignored) followed by a remote peer beacon.
	selfPayload, err := protocol.EncodeBeacon(protocol.DiscoveryBeacon{
		PeerID:        selfID,
		Name:          "Self-Node",
		TCPPort:       9100,
		Version:       protocol.ProtocolVersion,
		TimestampUnix: time.Now().UTC().Unix(),
	})
	if err != nil {
		t.Fatalf("EncodeBeacon(self): %v", err)
	}
	if _, err := sender.WriteToUDP(selfPayload, targetAddr); err != nil {
		t.Fatalf("WriteToUDP(self): %v", err)
	}

	remotePayload, err := protocol.EncodeBeacon(protocol.DiscoveryBeacon{
		PeerID:        remoteID,
		Name:          "Remote-Node",
		TCPPort:       9200,
		Version:       protocol.ProtocolVersion,
		TimestampUnix: time.Now().UTC().Unix(),
	})
	if err != nil {
		t.Fatalf("EncodeBeacon(remote): %v", err)
	}
	if _, err := sender.WriteToUDP(remotePayload, targetAddr); err != nil {
		t.Fatalf("WriteToUDP(remote): %v", err)
	}

	select {
	case rec := <-discoveredCh:
		if rec.Peer.ID != remoteID || rec.Peer.Name != "Remote-Node" || rec.Peer.Port != 9200 {
			t.Fatalf("unexpected discovered peer: %+v", rec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for remote peer discovery")
	}

	if _, foundSelf := store.GetPeer(selfID); foundSelf {
		t.Fatal("self PeerID must never be upserted into syncstate")
	}

	// 2. Wait deterministically for remote peer TTL expiry; manual peer must remain.
	select {
	case exp := <-expiredCh:
		if exp.Peer.ID != remoteID {
			t.Fatalf("unexpected expired peer: %+v", exp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stale peer expiry")
	}

	if _, ok := store.FindPeerByAddr("192.168.1.77:9001"); !ok {
		t.Fatal("manual peer should not expire")
	}

	// 3. Clean context cancellation + Stop.
	cancel()
	if err := svc.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestTwoServicesExchangeBeaconsOverLoopback(t *testing.T) {
	storeA := syncstate.NewStore(3)
	storeB := syncstate.NewStore(3)

	idA := model.MustNewUUID()
	idB := model.MustNewUUID()

	seenByA := make(chan syncstate.PeerRecord, 4)

	svcA, err := NewService(Config{
		PeerID:                    idA,
		Name:                      "Alice",
		TCPPort:                   9301,
		ListenAddr:                "127.0.0.1:0",
		DisableInterfaceBroadcast: true,
		BroadcastInterval:         time.Hour,
		OnPeerUpdate: func(rec syncstate.PeerRecord, changed bool) {
			if changed {
				seenByA <- rec
			}
		},
	}, storeA)
	if err != nil {
		t.Fatalf("NewService(A): %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := svcA.Start(ctx); err != nil {
		t.Fatalf("Start(A): %v", err)
	}
	defer svcA.Stop()

	svcB, err := NewService(Config{
		PeerID:                    idB,
		Name:                      "Bob",
		TCPPort:                   9302,
		ListenAddr:                "127.0.0.1:0",
		ExtraTargets:              []string{fmt.Sprintf("127.0.0.1:%d", svcA.BoundPort())},
		DisableInterfaceBroadcast: true,
		BroadcastInterval:         50 * time.Millisecond,
	}, storeB)
	if err != nil {
		t.Fatalf("NewService(B): %v", err)
	}
	if err := svcB.Start(ctx); err != nil {
		t.Fatalf("Start(B): %v", err)
	}
	defer svcB.Stop()

	select {
	case rec := <-seenByA:
		if rec.Peer.ID != idB || rec.Peer.Name != "Bob" || rec.Peer.Port != 9302 || rec.Peer.IP != "127.0.0.1" {
			t.Fatalf("Service A discovered unexpected peer: %+v", rec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Service A to discover Service B over loopback UDP")
	}
}

func TestBeaconWithManualPrefixCannotHijackManualPeer(t *testing.T) {
	store := syncstate.NewStore(3)
	svc, err := NewService(Config{
		PeerID:        "self-id-1",
		Name:          "Alice",
		TCPPort:       9100,
		DiscoveryPort: 0,
	}, store)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := svc.RegisterManualPeer("10.0.0.5:9000", "Pinned-Server"); err != nil {
		t.Fatalf("RegisterManualPeer: %v", err)
	}
	spoofPayload, err := protocol.EncodeBeacon(protocol.DiscoveryBeacon{
		PeerID:        syncstate.ManualPeerID("10.0.0.5:9000"),
		Name:          "Evil-Hijacker",
		TCPPort:       9999,
		Version:       protocol.ProtocolVersion,
		TimestampUnix: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("EncodeBeacon: %v", err)
	}
	svc.handleDatagram(spoofPayload, &net.UDPAddr{IP: net.ParseIP("10.0.0.99"), Port: 9999})

	rec, ok := store.GetPeer(syncstate.ManualPeerID("10.0.0.5:9000"))
	if !ok {
		t.Fatal("manual peer disappeared")
	}
	if rec.Peer.Name != "Pinned-Server" || !rec.Peer.Manual || rec.Peer.IP != "10.0.0.5" {
		t.Fatalf("manual peer was modified by spoofed beacon: %+v", rec.Peer)
	}
}
