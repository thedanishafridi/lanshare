package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/transfer"
	"lanshare/internal/worker"
)

// TestMain re-executes the test binary as a real LANShare --worker child process when
// LANSHARE_TEST_WORKER=1 is set, enabling full multi-process integration tests.
func TestMain(m *testing.M) {
	if os.Getenv("LANSHARE_TEST_WORKER") == "1" {
		logger := config.NewLogger(slog.LevelInfo)
		if err := worker.RunWithOptions(context.Background(), os.Stdin, os.Stdout, worker.Options{
			Logger: logger,
		}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testWorkerExec() transfer.WorkerExec {
	return transfer.WorkerExec{
		Executable: os.Args[0],
		Args:       []string{},
		Env:        append(os.Environ(), "LANSHARE_TEST_WORKER=1"),
	}
}

func startTestNode(t *testing.T, name string, opts NodeOptions) *Node {
	t.Helper()
	cfg, err := config.ParseFlags([]string{
		"--port", "0",
		"--discovery-port", "0",
		"--data-dir", t.TempDir(),
		"--name", name,
		"--ui-addr", "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("ParseFlags(%s): %v", name, err)
	}
	if opts.Logger == nil {
		opts.Logger = config.NewLoggerWithWriter(io.Discard, slog.LevelError)
	}
	opts.TCPListenHost = "127.0.0.1"
	opts.DisableInterfaceBroadcast = true
	opts.WorkerExec = testWorkerExec()

	node, err := NewNode(cfg, opts)
	if err != nil {
		t.Fatalf("NewNode(%s): %v", name, err)
	}
	if err := node.Start(context.Background()); err != nil {
		t.Fatalf("node.Start(%s): %v", name, err)
	}
	t.Cleanup(func() { _ = node.Stop() })
	return node
}

func TestRealWorkerPullEndToEnd(t *testing.T) {
	nodeB := startTestNode(t, "Server-B", NodeOptions{})
	nodeA := startTestNode(t, "Client-A", NodeOptions{})

	payload := bytes.Repeat([]byte("real-worker-pull-payload-1234567890!"), 4500) // ~162 KiB
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	sharedFile := filepath.Join(nodeB.Config().Dirs.Shared, "docs", "guide.bin")
	if err := os.MkdirAll(filepath.Dir(sharedFile), 0o755); err != nil {
		t.Fatalf("mkdir shared/docs: %v", err)
	}
	if err := os.WriteFile(sharedFile, payload, 0o644); err != nil {
		t.Fatalf("write shared guide.bin: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	addrB := fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort())

	// 1. Browse Node B's shared/ via LIST_REQ/LIST_RESP.
	listResp, err := nodeA.ListPeerFiles(ctx, addrB)
	if err != nil {
		t.Fatalf("ListPeerFiles: %v", err)
	}
	if len(listResp.Files) != 1 || listResp.Files[0].RelPath != "docs/guide.bin" {
		t.Fatalf("unexpected listing: %+v", listResp.Files)
	}

	// 2. Pull docs/guide.bin over real spawned child worker processes.
	job, doneCh, err := nodeA.StartPull(ctx, addrB, nodeB.PeerID(), "Server-B", "docs/guide.bin")
	if err != nil {
		t.Fatalf("StartPull: %v", err)
	}
	if job.WorkerPID <= 0 || job.WorkerPID == os.Getpid() {
		t.Fatalf("expected separate child WorkerPID, got %d (parent=%d)", job.WorkerPID, os.Getpid())
	}

	select {
	case finalJob := <-doneCh:
		if finalJob.State != model.StateCompleted || !finalJob.Verified || finalJob.SHA256 != wantSHA {
			t.Fatalf("unexpected final PULL job: %+v (want sha=%s)", finalJob, wantSHA)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for PULL transfer completion")
	}

	// Verify downloaded file bytes and history.jsonl persistence on Node A.
	gotBytes, err := os.ReadFile(filepath.Join(nodeA.Config().Dirs.Downloads, "guide.bin"))
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("downloaded file mismatch (err=%v)", err)
	}

	histA, err := nodeA.History().List(ctx)
	if err != nil || len(histA) != 1 || histA[0].State != model.StateCompleted || histA[0].WorkerPID <= 0 {
		t.Fatalf("unexpected Node A history: %+v (err=%v)", histA, err)
	}

	// Wait briefly for Node B's send worker to finish reaping and release upload semaphore.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if nodeB.Store().SendSemaphore().InUse() == 0 {
			histB, _ := nodeB.History().List(ctx)
			if len(histB) == 1 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if inUse := nodeB.Store().SendSemaphore().InUse(); inUse != 0 {
		t.Fatalf("Node B upload semaphore leaked: inUse=%d", inUse)
	}
	histB, err := nodeB.History().List(ctx)
	if err != nil || len(histB) != 1 || histB[0].State != model.StateCompleted || histB[0].WorkerPID == os.Getpid() {
		t.Fatalf("unexpected Node B history: %+v (err=%v)", histB, err)
	}
}

func TestRealWorkerPushEndToEnd(t *testing.T) {
	offerCh := make(chan model.IncomingOffer, 4)
	recvDoneCh := make(chan model.TransferJob, 4)

	nodeB := startTestNode(t, "Receiver-B", NodeOptions{
		OnOffer: func(o model.IncomingOffer) {
			offerCh <- o
		},
		OnTransferDone: func(job model.TransferJob, rec model.HistoryRecord) {
			recvDoneCh <- job
		},
	})
	nodeA := startTestNode(t, "Sender-A", NodeOptions{})

	payload := bytes.Repeat([]byte("real-worker-push-payload-abcdef!"), 4000) // ~128 KiB
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	stagedFile := filepath.Join(nodeA.Config().Dirs.Outbox, "slides.bin")
	if err := os.WriteFile(stagedFile, payload, 0o644); err != nil {
		t.Fatalf("write outbox slides.bin: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Accept incoming PUSH_OFFER automatically on Node B as soon as it arrives.
	go func() {
		select {
		case off := <-offerCh:
			_, _ = nodeB.AcceptOffer(ctx, off.TransferID)
		case <-ctx.Done():
		}
	}()

	addrB := fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort())
	jobA, sendDoneCh, err := nodeA.StartPush(ctx, addrB, nodeB.PeerID(), "Receiver-B", "slides.bin")
	if err != nil {
		t.Fatalf("StartPush: %v", err)
	}
	if jobA.WorkerPID <= 0 || jobA.WorkerPID == os.Getpid() {
		t.Fatalf("expected separate child WorkerPID on sender, got %d", jobA.WorkerPID)
	}

	select {
	case finalA := <-sendDoneCh:
		if finalA.State != model.StateCompleted || finalA.SHA256 != wantSHA {
			t.Fatalf("unexpected final PUSH sender job: %+v", finalA)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for PUSH sender completion")
	}

	select {
	case finalB := <-recvDoneCh:
		if finalB.State != model.StateCompleted || !finalB.Verified || finalB.SHA256 != wantSHA {
			t.Fatalf("unexpected final PUSH receiver job: %+v", finalB)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for PUSH receiver completion")
	}

	gotBytes, err := os.ReadFile(filepath.Join(nodeB.Config().Dirs.Downloads, "slides.bin"))
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("received PUSH file mismatch (err=%v)", err)
	}
	if inUse := nodeA.Store().SendSemaphore().InUse(); inUse != 0 {
		t.Fatalf("Node A upload semaphore leaked after PUSH: inUse=%d", inUse)
	}
	histA, _ := nodeA.History().List(ctx)
	histB, _ := nodeB.History().List(ctx)
	if len(histA) != 1 || len(histB) != 1 {
		t.Fatalf("expected 1 history record on each node, got A=%d B=%d", len(histA), len(histB))
	}
}

func TestUploadSemaphoreGatingAndConnectTimeoutRelease(t *testing.T) {
	// Configure Node B with MaxConcurrentSends=1 and short WorkerConnectTimeout=350ms.
	nodeB := startTestNode(t, "Gated-B", NodeOptions{
		MaxConcurrentSends:   1,
		WorkerConnectTimeout: 350 * time.Millisecond,
	})
	nodeA := startTestNode(t, "Client-A", NodeOptions{})

	payload := []byte("semaphore-gating-verification-content")
	if err := os.WriteFile(filepath.Join(nodeB.Config().Dirs.Shared, "file.txt"), payload, 0o644); err != nil {
		t.Fatalf("write shared file.txt: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	addrB := fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort())

	// 1. Send a raw PULL_REQ to Node B and intentionally NEVER connect to the redirected data port.
	//    This holds Node B's sole upload semaphore permit until the passive worker's connect timeout fires!
	rawConn, err := net.DialTimeout("tcp", addrB, 3*time.Second)
	if err != nil {
		t.Fatalf("dial Node B: %v", err)
	}
	defer rawConn.Close()
	if _, err := transfer.ExchangeHello(ctx, rawConn, protocol.HelloMsg{
		PeerID:  model.MustNewUUID(),
		Name:    "Ghost-Client",
		TCPPort: 9999,
		Version: protocol.ProtocolVersion,
	}); err != nil {
		t.Fatalf("ExchangeHello: %v", err)
	}
	if err := protocol.WriteJSONFrame(rawConn, protocol.MsgPullReq, protocol.PullReqMsg{
		TransferID: model.MustNewUUID(),
		RelPath:    "file.txt",
		Offset:     0,
	}); err != nil {
		t.Fatalf("write PULL_REQ: %v", err)
	}
	redirFrame, err := protocol.ReadFrame(rawConn)
	if err != nil || redirFrame.Type != protocol.MsgRedirect {
		t.Fatalf("expected REDIRECT frame, got type=%v err=%v", redirFrame.Type, err)
	}
	_ = rawConn.Close()

	// Semaphore permit is now held by the waiting listen/send worker.
	if inUse := nodeB.Store().SendSemaphore().InUse(); inUse != 1 {
		t.Fatalf("expected upload semaphore InUse=1 while ghost worker waits, got %d", inUse)
	}

	// 2. Immediately start a real PULL from Node A: it MUST queue behind the semaphore until
	//    the ghost worker times out (~350ms) and releases the permit, then succeed cleanly!
	start := time.Now()
	_, doneCh, err := nodeA.StartPull(ctx, addrB, nodeB.PeerID(), "Gated-B", "file.txt")
	if err != nil {
		t.Fatalf("second StartPull after semaphore release failed: %v", err)
	}
	elapsedToStart := time.Since(start)
	if elapsedToStart < 200*time.Millisecond {
		t.Fatalf("expected second PULL to wait on upload semaphore (~350ms), proceeded too fast in %v", elapsedToStart)
	}

	select {
	case finalJob := <-doneCh:
		if finalJob.State != model.StateCompleted {
			t.Fatalf("expected second PULL to complete after semaphore release, got %+v", finalJob)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for second PULL completion")
	}

	// Wait briefly for Node B's second worker to reap and confirm semaphore returns to 0.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && nodeB.Store().SendSemaphore().InUse() != 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if inUse := nodeB.Store().SendSemaphore().InUse(); inUse != 0 {
		t.Fatalf("expected upload semaphore InUse=0 after all workers exit, got %d", inUse)
	}
}
