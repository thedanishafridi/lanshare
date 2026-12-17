package discovery

import (
	"net"
	"testing"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/syncstate"
)

func beaconBytes(t *testing.T, peerID string) []byte {
	t.Helper()
	payload, err := protocol.EncodeBeacon(protocol.DiscoveryBeacon{
		PeerID:        peerID,
		Name:          "peer",
		TCPPort:       9200,
		Version:       protocol.ProtocolVersion,
		TimestampUnix: time.Now().UTC().Unix(),
	})
	if err != nil {
		t.Fatalf("EncodeBeacon: %v", err)
	}
	return payload
}

func newDirectService(t *testing.T, cfg Config) (*Service, *syncstate.Store) {
	t.Helper()
	store := syncstate.NewStore(3)
	cfg.PeerID = model.MustNewUUID()
	cfg.Name = "Self"
	cfg.TCPPort = 9100
	svc, err := NewService(cfg, store)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, store
}

func udpFrom(ip string, port int) net.Addr {
	return &net.UDPAddr{IP: net.ParseIP(ip), Port: port}
}

func TestSourceLimiterRefillsAndIsPerSource(t *testing.T) {
	l := newSourceLimiter(2, 3)
	start := time.Unix(1000, 0)

	for i := 0; i < 3; i++ {
		if !l.allow("10.0.0.1", start) {
			t.Fatalf("burst datagram %d should pass", i)
		}
	}
	if l.allow("10.0.0.1", start) {
		t.Fatal("datagram beyond the burst must be dropped")
	}
	if !l.allow("10.0.0.2", start) {
		t.Fatal("a different source has its own budget")
	}
	if !l.allow("10.0.0.1", start.Add(600*time.Millisecond)) {
		t.Fatal("tokens should refill at the configured rate")
	}
	if l.allow("10.0.0.1", start.Add(600*time.Millisecond)) {
		t.Fatal("only one token had refilled")
	}
}

func TestDatagramFloodFromOneSourceIsRateLimited(t *testing.T) {
	svc, store := newDirectService(t, Config{BeaconRatePerSource: 1, BeaconBurstPerSource: 4})
	fixed := time.Unix(2000, 0)
	svc.now = func() time.Time { return fixed }

	// Each datagram uses a fresh peer ID and source port, like a spoofing flood from one host.
	for i := 0; i < 50; i++ {
		svc.handleDatagram(beaconBytes(t, model.MustNewUUID()), udpFrom("10.1.1.1", 40000+i))
	}
	if got := len(store.PeersSnapshot()); got != 4 {
		t.Fatalf("flood from one source admitted %d peers, want the burst of 4", got)
	}

	// Another source is unaffected.
	svc.handleDatagram(beaconBytes(t, model.MustNewUUID()), udpFrom("10.1.1.2", 40000))
	if got := len(store.PeersSnapshot()); got != 5 {
		t.Fatalf("second source should still be admitted, have %d peers", got)
	}
}

func TestDiscoveredPeerTableIsCappedButKnownPeersStillUpdate(t *testing.T) {
	svc, store := newDirectService(t, Config{MaxDiscoveredPeers: 3, BeaconBurstPerSource: 1000, BeaconRatePerSource: 1000})
	store.UpsertPeer(model.Peer{ID: "manual-192.168.1.9:1", Name: "m", IP: "192.168.1.9", Port: 1, Manual: true})

	ids := make([]string, 6)
	for i := range ids {
		ids[i] = model.MustNewUUID()
		svc.handleDatagram(beaconBytes(t, ids[i]), udpFrom("10.2.2."+string(rune('1'+i)), 40000))
	}

	discovered := 0
	for _, rec := range store.PeersSnapshot() {
		if !rec.Peer.Manual {
			discovered++
		}
	}
	if discovered != 3 {
		t.Fatalf("discovered peers = %d, want cap 3 (manual peers are not counted)", discovered)
	}
	if _, ok := store.GetPeer("manual-192.168.1.9:1"); !ok {
		t.Fatal("manual peer must survive the cap")
	}

	// A peer already in the table keeps heartbeating when the table is full.
	before, ok := store.GetPeer(ids[0])
	if !ok {
		t.Fatal("first discovered peer should be present")
	}
	later := before.Peer.LastSeen.Add(5 * time.Second)
	svc.now = func() time.Time { return later }
	svc.handleDatagram(beaconBytes(t, ids[0]), udpFrom("10.2.2.1", 40000))
	after, _ := store.GetPeer(ids[0])
	if !after.Peer.LastSeen.After(before.Peer.LastSeen) {
		t.Fatal("known peer heartbeat must still refresh LastSeen when the table is full")
	}
}
