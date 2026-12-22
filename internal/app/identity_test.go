package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/transfer"
)

// startIdentityNode starts a node on dir. An empty name omits --name, so the saved
// identity applies.
func startIdentityNode(t *testing.T, dir, name string, opts NodeOptions) *Node {
	t.Helper()
	args := []string{"--port", "0", "--discovery-port", "0", "--data-dir", dir, "--ui-addr", "127.0.0.1:0"}
	if name != "" {
		args = append(args, "--name", name)
	}
	cfg, err := config.ParseFlags(args)
	if err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	opts.Logger = config.NewLoggerWithWriter(io.Discard, slog.LevelError)
	opts.TCPListenHost = "127.0.0.1"
	opts.DiscoveryListenAddr = "127.0.0.1:0"
	opts.DisableInterfaceBroadcast = true
	opts.WorkerExec = testWorkerExec()
	node, err := NewNode(cfg, opts)
	if err != nil {
		t.Fatalf("NewNode: %v", err)
	}
	if err := node.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = node.Stop() })
	return node
}

// beaconSink returns a UDP socket that receives a node's beacons.
func beaconSink(t *testing.T) (*net.UDPConn, []string) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen sink: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, []string{conn.LocalAddr().String()}
}

// nextBeacon returns the next beacon arriving within wait.
func nextBeacon(t *testing.T, sink *net.UDPConn, wait time.Duration) (protocol.DiscoveryBeacon, bool) {
	t.Helper()
	buf := make([]byte, protocol.MaxBeaconSize)
	_ = sink.SetReadDeadline(time.Now().Add(wait))
	n, err := sink.Read(buf)
	if err != nil {
		return protocol.DiscoveryBeacon{}, false
	}
	b, err := protocol.DecodeBeacon(buf[:n])
	if err != nil {
		t.Fatalf("DecodeBeacon: %v", err)
	}
	return b, true
}

func drainBeacons(t *testing.T, sink *net.UDPConn) {
	t.Helper()
	for {
		if _, ok := nextBeacon(t, sink, 100*time.Millisecond); !ok {
			return
		}
	}
}

func loopbackAddr(n *Node) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(n.TCPPort())) }

func manualName(n *Node, addr string) string {
	for _, rec := range n.Store().PeersSnapshot() {
		if rec.Peer.Addr() == addr {
			return rec.Peer.Name
		}
	}
	return ""
}

func waitName(t *testing.T, n *Node, addr, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for manualName(n, addr) != want {
		if time.Now().After(deadline) {
			t.Fatalf("peer %s name = %q, want %q", addr, manualName(n, addr), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestIdentityAndGhostSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	first := startIdentityNode(t, dir, "", NodeOptions{})
	id := first.PeerID()
	if !first.NodeInfo().NameIsDefault {
		t.Fatalf("hostname should report name_is_default, got %+v", first.NodeInfo())
	}
	_ = first.Stop()

	second := startIdentityNode(t, dir, "", NodeOptions{})
	if second.PeerID() != id {
		t.Fatalf("peer ID changed across restart: %s -> %s", id, second.PeerID())
	}
	if err := second.SetName("  Lab PC  "); err != nil {
		t.Fatalf("SetName: %v", err)
	}
	if err := second.SetGhost(true); err != nil {
		t.Fatalf("SetGhost: %v", err)
	}
	_ = second.Stop()

	sink, targets := beaconSink(t)
	third := startIdentityNode(t, dir, "", NodeOptions{DiscoveryExtraTargets: targets, BroadcastInterval: 50 * time.Millisecond})
	want := protocol.NodeResponse{Name: "Lab PC", Ghost: true}
	if third.PeerID() != id || third.NodeInfo() != want || third.Config().Name != "Lab PC" {
		t.Fatalf("after restart: id=%s info=%+v, want id=%s %+v", third.PeerID(), third.NodeInfo(), id, want)
	}
	if b, ok := nextBeacon(t, sink, 400*time.Millisecond); ok {
		t.Fatalf("ghosted node sent a beacon on start: %+v", b)
	}
	_ = third.Stop()

	flagged := startIdentityNode(t, dir, "From Flag", NodeOptions{})
	if info := flagged.NodeInfo(); info.Name != "From Flag" || info.NameIsDefault {
		t.Fatalf("explicit --name must beat the saved name, got %+v", info)
	}
}

func TestRenameReachesBeaconHelloAndManualPeers(t *testing.T) {
	sink, targets := beaconSink(t)
	a := startIdentityNode(t, t.TempDir(), "Alpha", NodeOptions{DiscoveryExtraTargets: targets, BroadcastInterval: time.Hour})
	b := startIdentityNode(t, t.TempDir(), "Beta", NodeOptions{BroadcastInterval: time.Hour})
	if _, err := a.Discovery().RegisterManualPeer(loopbackAddr(b), "Chosen"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Discovery().RegisterManualPeer(loopbackAddr(a), ""); err != nil {
		t.Fatal(err)
	}
	drainBeacons(t, sink)

	for _, name := range []string{"First Rename", "Second Rename"} {
		if err := a.SetName(name); err != nil {
			t.Fatalf("SetName: %v", err)
		}
		if beacon, ok := nextBeacon(t, sink, 2*time.Second); !ok || beacon.Name != name {
			t.Fatalf("next beacon = %+v (got=%v), want name %q", beacon, ok, name)
		}
		waitName(t, b, loopbackAddr(a), name)
	}

	conn := dialAs(t, "beta", loopbackAddr(a))
	hello, err := transfer.ExchangeHello(context.Background(), conn, protocol.HelloMsg{PeerID: b.PeerID(), Name: "Beta", TCPPort: b.TCPPort()})
	if err != nil || hello.Name != "Second Rename" {
		t.Fatalf("HELLO = %+v, %v", hello, err)
	}

	if err := b.SetName("Beta Renamed"); err != nil {
		t.Fatalf("SetName: %v", err)
	}
	if _, err := b.ListPeerFiles(context.Background(), loopbackAddr(a)); err != nil {
		t.Fatalf("ListPeerFiles: %v", err)
	}
	if got := manualName(a, loopbackAddr(b)); got != "Chosen" {
		t.Fatalf("user-chosen peer name replaced with %q", got)
	}
}

func TestGhostModeRefusesInboundAndStillSends(t *testing.T) {
	sink, targets := beaconSink(t)
	offers := make(chan model.IncomingOffer, 4)
	a := startIdentityNode(t, t.TempDir(), "Ghost", NodeOptions{
		DiscoveryExtraTargets: targets,
		BroadcastInterval:     50 * time.Millisecond,
		OnOffer:               func(o model.IncomingOffer) { offers <- o },
	})
	bOffers := make(chan model.IncomingOffer, 4)
	b := startIdentityNode(t, t.TempDir(), "Other", NodeOptions{OnOffer: func(o model.IncomingOffer) { bOffers <- o }})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	shared := filepath.Join(a.Config().Dirs.Shared, "secret.bin")
	staged := filepath.Join(b.Config().Dirs.Outbox, "in.bin")
	out := filepath.Join(a.Config().Dirs.Outbox, "out.bin")
	payload := []byte("ghost-mode-payload")
	for _, path := range []string{shared, staged, out} {
		if err := os.WriteFile(path, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.ListPeerFiles(ctx, loopbackAddr(a)); err != nil {
		t.Fatalf("list before ghost: %v", err)
	}
	if _, ok := nextBeacon(t, sink, 2*time.Second); !ok {
		t.Fatal("no beacon before ghost mode")
	}

	if err := a.SetGhost(true); err != nil {
		t.Fatalf("SetGhost: %v", err)
	}
	drainBeaconsUntilQuiet(t, sink)

	conn, err := net.Dial("tcp", loopbackAddr(a))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(conn)
	if len(got) != 0 {
		t.Fatalf("ghosted node wrote %d bytes: %q", len(got), got)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("ghosted node left the connection open")
	}

	if err := b.Supervisor().ProbePeer(ctx, loopbackAddr(a)); err == nil {
		t.Fatal("probe of ghosted node succeeded")
	}
	if _, err := b.ListPeerFiles(ctx, loopbackAddr(a)); err == nil {
		t.Fatal("list of ghosted node succeeded")
	}
	refused := func(what string, job model.TransferJob, done <-chan model.TransferJob, err error) {
		if err != nil {
			return
		}
		select {
		case final := <-done:
			if final.State == model.StateCompleted {
				t.Fatalf("%s against ghosted node completed", what)
			}
		case <-ctx.Done():
			t.Fatalf("%s against ghosted node did not finish: %+v", what, job)
		}
	}
	job, done, err := b.StartPull(ctx, loopbackAddr(a), a.PeerID(), "Ghost", "secret.bin")
	refused("pull", job, done, err)
	job, done, err = b.StartPush(ctx, loopbackAddr(a), a.PeerID(), "Ghost", "in.bin")
	refused("push offer", job, done, err)
	if len(offers) != 0 {
		t.Fatal("ghosted node received a push offer")
	}

	go func() {
		select {
		case o := <-bOffers:
			_, _ = b.AcceptOffer(ctx, o.TransferID)
		case <-ctx.Done():
		}
	}()
	_, done, err = a.StartPush(ctx, loopbackAddr(b), b.PeerID(), "Other", "out.bin")
	if err != nil {
		t.Fatalf("push from ghosted node: %v", err)
	}
	sum := sha256.Sum256(payload)
	select {
	case final := <-done:
		if final.State != model.StateCompleted || !final.Verified || final.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatalf("push from ghosted node: %+v", final)
		}
	case <-ctx.Done():
		t.Fatal("push from ghosted node timed out")
	}
	if beacon, ok := nextBeacon(t, sink, 400*time.Millisecond); ok {
		t.Fatalf("ghosted node sent a beacon: %+v", beacon)
	}

	if err := a.SetGhost(false); err != nil {
		t.Fatalf("SetGhost(false): %v", err)
	}
	if _, ok := nextBeacon(t, sink, 2*time.Second); !ok {
		t.Fatal("no beacon after leaving ghost mode")
	}
	if _, err := b.ListPeerFiles(ctx, loopbackAddr(a)); err != nil {
		t.Fatalf("list after ghost: %v", err)
	}
}

// A connection that finished HELLO just before ghost went on must get nothing.
func TestGhostModeDropsConnectionOpenedBeforeGhost(t *testing.T) {
	offers := make(chan model.IncomingOffer, 4)
	a := startIdentityNode(t, t.TempDir(), "Ghost", NodeOptions{OnOffer: func(o model.IncomingOffer) { offers <- o }})

	requests := []struct {
		msg     protocol.MsgType
		payload any
	}{
		{protocol.MsgListReq, struct{}{}},
		{protocol.MsgPushOffer, protocol.PushOfferMsg{
			TransferID: model.MustNewUUID(),
			SenderID:   "other",
			SenderName: "Other",
			File:       protocol.FileMeta{Name: "a.bin", RelPath: "a.bin", Size: 1},
		}},
	}
	for _, req := range requests {
		if err := a.SetGhost(false); err != nil {
			t.Fatal(err)
		}
		conn := dialAs(t, "other", loopbackAddr(a))
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		hello := protocol.HelloMsg{PeerID: "other", Name: "Other", TCPPort: 1, Version: protocol.ProtocolVersion}
		if _, err := transfer.ExchangeHello(context.Background(), conn, hello); err != nil {
			t.Fatalf("hello: %v", err)
		}
		if err := a.SetGhost(true); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if err := protocol.WriteJSONFrame(conn, req.msg, req.payload); err != nil {
			t.Fatalf("write request: %v", err)
		}
		got, err := io.ReadAll(conn)
		if len(got) != 0 {
			t.Fatalf("%v: ghosted node answered %d bytes", req.msg, len(got))
		}
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatalf("%v: ghosted node left the connection open", req.msg)
		}
	}
	if len(offers) != 0 {
		t.Fatal("ghosted node registered a push offer")
	}
}

// drainBeaconsUntilQuiet discards beacons queued before ghost mode took effect; with a
// 50 ms interval a node that kept broadcasting would never leave a 100 ms gap.
func drainBeaconsUntilQuiet(t *testing.T, sink *net.UDPConn) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := nextBeacon(t, sink, 200*time.Millisecond); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("ghosted node keeps sending beacons")
		}
	}
}
