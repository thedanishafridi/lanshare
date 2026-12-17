package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/syncstate"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestNodeStartStopRuntimeJSONAndPeerDiscoveredLogging(t *testing.T) {
	var logBufA syncBuffer
	loggerA := config.NewLoggerWithWriter(&logBufA, slog.LevelInfo)

	dirA := t.TempDir()
	cfgA, err := config.ParseFlags([]string{
		"--port", "0",
		"--discovery-port", "0",
		"--data-dir", dirA,
		"--name", "Node-A",
		"--ui-addr", "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("ParseFlags(A): %v", err)
	}

	discoveredCh := make(chan syncstate.PeerRecord, 4)
	nodeA, err := NewNode(cfgA, NodeOptions{
		Logger:                    loggerA,
		TCPListenHost:             "127.0.0.1",
		DiscoveryListenAddr:       "127.0.0.1:0",
		DisableInterfaceBroadcast: true,
		BroadcastInterval:         time.Hour,
		OnPeerDiscovered: func(rec syncstate.PeerRecord) {
			discoveredCh <- rec
		},
	})
	if err != nil {
		t.Fatalf("NewNode(A): %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := nodeA.Start(ctx); err != nil {
		t.Fatalf("nodeA.Start: %v", err)
	}
	defer nodeA.Stop()

	// Verify runtime.json was written with actual bound ports and PeerID.
	rawRuntime, err := os.ReadFile(cfgA.Dirs.RuntimeFile)
	if err != nil {
		t.Fatalf("read runtime.json: %v", err)
	}
	var rt RuntimeInfo
	if err := json.Unmarshal(rawRuntime, &rt); err != nil {
		t.Fatalf("unmarshal runtime.json: %v", err)
	}
	if !model.IsValidUUIDv4(rt.PeerID) || rt.PeerID != nodeA.PeerID() {
		t.Fatalf("runtime.json PeerID = %q, want %q", rt.PeerID, nodeA.PeerID())
	}
	if rt.TCPPort <= 0 || rt.TCPPort != nodeA.TCPPort() {
		t.Fatalf("runtime.json TCPPort = %d, want >0 and %d", rt.TCPPort, nodeA.TCPPort())
	}
	if rt.UDPPort <= 0 || rt.UDPPort != nodeA.UDPPort() {
		t.Fatalf("runtime.json UDPPort = %d, want >0 and %d", rt.UDPPort, nodeA.UDPPort())
	}
	if rt.PID != os.Getpid() || rt.PPID != os.Getppid() {
		t.Fatalf("runtime.json PID/PPID = %d/%d, want %d/%d", rt.PID, rt.PPID, os.Getpid(), os.Getppid())
	}

	// Start Node B configured to announce to Node A's loopback UDP discovery port.
	var logBufB syncBuffer
	cfgB, err := config.ParseFlags([]string{
		"--port", "0",
		"--discovery-port", "0",
		"--data-dir", t.TempDir(),
		"--name", "Node-B",
		"--ui-addr", "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("ParseFlags(B): %v", err)
	}
	nodeB, err := NewNode(cfgB, NodeOptions{
		Logger:                    config.NewLoggerWithWriter(&logBufB, slog.LevelInfo),
		TCPListenHost:             "127.0.0.1",
		DiscoveryListenAddr:       "127.0.0.1:0",
		DiscoveryExtraTargets:     []string{fmt.Sprintf("127.0.0.1:%d", nodeA.UDPPort())},
		DisableInterfaceBroadcast: true,
		BroadcastInterval:         50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewNode(B): %v", err)
	}
	if err := nodeB.Start(ctx); err != nil {
		t.Fatalf("nodeB.Start: %v", err)
	}
	defer nodeB.Stop()

	// Deterministically wait for Node A to discover Node B.
	select {
	case rec := <-discoveredCh:
		if rec.Peer.ID != nodeB.PeerID() || rec.Peer.Name != "Node-B" || rec.Peer.Port != nodeB.TCPPort() {
			t.Fatalf("unexpected discovered peer on Node A: %+v", rec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Node A to discover Node B")
	}

	// Verify "peer discovered" slog line includes pid, ppid, peer_id, name, and addr.
	logs := logBufA.String()
	expectedTokens := []string{
		`msg="peer discovered"`,
		fmt.Sprintf("pid=%d", os.Getpid()),
		fmt.Sprintf("ppid=%d", os.Getppid()),
		fmt.Sprintf("peer_id=%s", nodeB.PeerID()),
		"name=Node-B",
		fmt.Sprintf("addr=127.0.0.1:%d", nodeB.TCPPort()),
	}
	for _, tok := range expectedTokens {
		if !strings.Contains(logs, tok) {
			t.Errorf("Node A logs missing %q:\n%s", tok, logs)
		}
	}

	// Clean Stop removes runtime.json.
	if err := nodeB.Stop(); err != nil {
		t.Fatalf("nodeB.Stop: %v", err)
	}
	if err := nodeA.Stop(); err != nil {
		t.Fatalf("nodeA.Stop: %v", err)
	}
	if _, err := os.Stat(cfgA.Dirs.RuntimeFile); !os.IsNotExist(err) {
		t.Fatalf("expected runtime.json to be removed on Stop(), stat err = %v", err)
	}
}

func TestNodeBrokerSSEFanOutAndLifecycleShutdown(t *testing.T) {
	nodeB := startTestNode(t, "Server-B", NodeOptions{})
	nodeA := startTestNode(t, "Client-A", NodeOptions{})

	var httpStopped bool
	if err := nodeA.AttachHTTP("127.0.0.1:18080", func(ctx context.Context) error {
		httpStopped = true
		return nil
	}); err != nil {
		t.Fatalf("AttachHTTP: %v", err)
	}

	// Verify runtime.json updated with bound UIAddr.
	rawRT, err := os.ReadFile(nodeA.Config().Dirs.RuntimeFile)
	if err != nil {
		t.Fatalf("read runtime.json after AttachHTTP: %v", err)
	}
	var rt RuntimeInfo
	if err := json.Unmarshal(rawRT, &rt); err != nil || rt.UIAddr != "127.0.0.1:18080" {
		t.Fatalf("expected UIAddr=127.0.0.1:18080 in runtime.json, got %+v (err=%v)", rt, err)
	}

	sub := nodeA.Broker().Subscribe(context.Background())
	defer sub.Close()

	// Share a file on Node B and pull from Node A while watching SSE events on Node A's Broker.
	payload := bytes.Repeat([]byte("sse-wired-pull-data!"), 5000)
	if err := os.WriteFile(nodeB.Config().Dirs.Shared+"/wired.bin", payload, 0o644); err != nil {
		t.Fatalf("write shared wired.bin: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, doneCh, err := nodeA.StartPull(ctx, fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort()), nodeB.PeerID(), "Server-B", "wired.bin")
	if err != nil {
		t.Fatalf("StartPull: %v", err)
	}
	finalJob := <-doneCh
	if finalJob.State != model.StateCompleted {
		t.Fatalf("expected StateCompleted, got %+v", finalJob)
	}

	// Drain broker subscription until we observe transfer_done.
	gotDoneEvent := false
	timeout := time.After(3 * time.Second)
	for !gotDoneEvent {
		select {
		case ev := <-sub.Events():
			if ev.Type == "transfer_done" && ev.TransferID == finalJob.TransferID {
				gotDoneEvent = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for transfer_done SSE event from nodeA.Broker()")
		}
	}

	// Stop nodeA -> must invoke attached StopHTTP hook, close SSE stream, and remove runtime.json.
	if err := nodeA.Stop(); err != nil {
		t.Fatalf("nodeA.Stop: %v", err)
	}
	if !httpStopped {
		t.Fatal("expected attached StopHTTP hook to run during lifecycle shutdown")
	}
	if _, err := os.Stat(nodeA.Config().Dirs.RuntimeFile); !os.IsNotExist(err) {
		t.Fatalf("expected runtime.json removed on Stop, err=%v", err)
	}
}

// testHTTPClient bounds every request so a hung node fails the test instead of blocking it.
var testHTTPClient = &http.Client{Timeout: 30 * time.Second}

func TestNodeWiredWebUILiveEndpoints(t *testing.T) {
	nodeB := startTestNode(t, "Server-B", NodeOptions{})
	nodeA := startTestNode(t, "Client-A", NodeOptions{})

	if nodeA.UIAddr() == "" {
		t.Fatal("expected Node.Start to bind embedded web UI on 127.0.0.1:0")
	}
	if err := os.WriteFile(nodeB.Config().Dirs.Shared+"/demo.txt", []byte("hello from web ui"), 0o644); err != nil {
		t.Fatalf("write shared demo.txt: %v", err)
	}

	baseURL := "http://" + nodeA.UIAddr()

	// 1. Add Node B as manual peer via POST /api/peers with X-LANShare-Client: 1.
	addReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/peers",
		strings.NewReader(fmt.Sprintf(`{"addr":"127.0.0.1:%d","name":"Server-B"}`, nodeB.TCPPort())))
	addReq.Header.Set("Content-Type", "application/json")
	addReq.Header.Set("X-LANShare-Client", "1")
	addResp, err := testHTTPClient.Do(addReq)
	if err != nil {
		t.Fatalf("POST /api/peers: %v", err)
	}
	var addedPeer model.Peer
	_ = json.NewDecoder(addResp.Body).Decode(&addedPeer)
	_ = addResp.Body.Close()
	if addResp.StatusCode != http.StatusCreated || addedPeer.ID == "" {
		t.Fatalf("POST /api/peers status=%d peer=%+v", addResp.StatusCode, addedPeer)
	}

	// 2. Browse Node B's shared files via GET /api/peers/{id}/files.
	filesResp, err := testHTTPClient.Get(baseURL + "/api/peers/" + addedPeer.ID + "/files")
	if err != nil {
		t.Fatalf("GET /api/peers/{id}/files: %v", err)
	}
	var pf protocol.PeerFilesResponse
	_ = json.NewDecoder(filesResp.Body).Decode(&pf)
	_ = filesResp.Body.Close()
	if filesResp.StatusCode != http.StatusOK || len(pf.Files) != 1 || pf.Files[0].RelPath != "demo.txt" {
		t.Fatalf("unexpected /api/peers/{id}/files response: status=%d resp=%+v", filesResp.StatusCode, pf)
	}

	// 3. GET /api/state reflects the added peer and bound UIAddr.
	stResp, err := testHTTPClient.Get(baseURL + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state: %v", err)
	}
	var st protocol.StateResponse
	_ = json.NewDecoder(stResp.Body).Decode(&st)
	_ = stResp.Body.Close()
	if stResp.StatusCode != http.StatusOK || st.UIAddr != nodeA.UIAddr() || len(st.Peers) != 1 {
		t.Fatalf("unexpected /api/state: status=%d st=%+v", stResp.StatusCode, st)
	}
}

// A peer added with --peer shows its address until a HELLO reveals the real name; the node
// must probe it so the peer list shows "Server-B" without the user opening the peer first.
func TestManualPeerLearnsNameFromHello(t *testing.T) {
	nodeB := startTestNode(t, "Server-B", NodeOptions{})

	cfg, err := config.ParseFlags([]string{
		"--port", "0",
		"--discovery-port", "0",
		"--data-dir", t.TempDir(),
		"--name", "Client-A",
		"--ui-addr", "127.0.0.1:0",
		"--peer", fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort()),
	})
	if err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	nodeA, err := NewNode(cfg, NodeOptions{
		Logger:                    config.NewLoggerWithWriter(io.Discard, slog.LevelError),
		TCPListenHost:             "127.0.0.1",
		DisableInterfaceBroadcast: true,
		WorkerExec:                testWorkerExec(),
	})
	if err != nil {
		t.Fatalf("NewNode: %v", err)
	}
	if err := nodeA.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = nodeA.Stop() })

	deadline := time.Now().Add(10 * time.Second)
	for {
		peers := nodeA.store.ModelPeersSnapshot()
		if len(peers) == 1 && peers[0].Name == "Server-B" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("manual peer never learned its name: %+v", peers)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
