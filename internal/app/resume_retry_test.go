package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/storage"
	"lanshare/internal/transfer"
)

func writePartFixture(t *testing.T, downloadsDir, fileName string, partialBytes []byte, meta storage.PartMeta) (string, string) {
	t.Helper()
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		t.Fatalf("mkdir downloads: %v", err)
	}
	partPath := filepath.Join(downloadsDir, fileName+".part")
	metaPath := filepath.Join(downloadsDir, fileName+".meta.json")
	if err := os.WriteFile(partPath, partialBytes, 0o644); err != nil {
		t.Fatalf("write part fixture: %v", err)
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal meta fixture: %v", err)
	}
	if err := os.WriteFile(metaPath, raw, 0o644); err != nil {
		t.Fatalf("write meta fixture: %v", err)
	}
	return partPath, metaPath
}

func TestResumePullFromOffsetWithPrefixSHA256(t *testing.T) {
	nodeB := startTestNode(t, "Server-B", NodeOptions{})
	nodeA := startTestNode(t, "Client-A", NodeOptions{})

	payload := bytes.Repeat([]byte("resume-pull-prefix-sha256-data-"), 6500) // ~201 KiB
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	sharedFile := filepath.Join(nodeB.Config().Dirs.Shared, "big.bin")
	if err := os.WriteFile(sharedFile, payload, 0o644); err != nil {
		t.Fatalf("write shared big.bin: %v", err)
	}
	fi, err := os.Stat(sharedFile)
	if err != nil {
		t.Fatalf("stat shared big.bin: %v", err)
	}
	modTimeUnix := fi.ModTime().Unix()

	const resumeOffset int64 = 81920
	tid := model.MustNewUUID()
	writePartFixture(t, nodeA.Config().Dirs.Downloads, "big.bin", payload[:resumeOffset], storage.PartMeta{
		TransferID:   tid,
		Size:         int64(len(payload)),
		ModTimeUnix:  modTimeUnix,
		BytesWritten: resumeOffset,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	addrB := fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort())
	job, doneCh, err := nodeA.StartPullWithOptions(ctx, transfer.PullOptions{
		TransferID:       tid,
		PeerAddr:         addrB,
		PeerID:           nodeB.PeerID(),
		PeerName:         "Server-B",
		RelPath:          "big.bin",
		KnownSize:        int64(len(payload)),
		KnownModTimeUnix: modTimeUnix,
		StrictResume:     true,
	})
	if err != nil {
		t.Fatalf("StartPullWithOptions(resume): %v", err)
	}
	if job.TransferID != tid {
		t.Fatalf("TransferID changed: got %q, want %q", job.TransferID, tid)
	}

	select {
	case finalJob := <-doneCh:
		if finalJob.State != model.StateCompleted || !finalJob.Verified || finalJob.SHA256 != wantSHA {
			t.Fatalf("unexpected resumed PULL final job: %+v (want sha=%s)", finalJob, wantSHA)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for resumed PULL completion")
	}

	gotBytes, err := os.ReadFile(filepath.Join(nodeA.Config().Dirs.Downloads, "big.bin"))
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("resumed file content mismatch (err=%v)", err)
	}
}

func TestResumeMetadataMismatchRejection(t *testing.T) {
	nodeB := startTestNode(t, "Receiver-B", NodeOptions{
		OnOffer: func(o model.IncomingOffer) {
			t.Errorf("OnOffer should not be invoked when resume metadata mismatches: %+v", o)
		},
	})
	nodeA := startTestNode(t, "Sender-A", NodeOptions{})

	payload := bytes.Repeat([]byte("mismatch-test-payload-"), 1000)
	outFile := filepath.Join(nodeA.Config().Dirs.Outbox, "doc.bin")
	if err := os.WriteFile(outFile, payload, 0o644); err != nil {
		t.Fatalf("write outbox doc.bin: %v", err)
	}
	fi, _ := os.Stat(outFile)
	tid := model.MustNewUUID()

	// 1. Pre-stage .part + .meta.json on Node A with WRONG Size -> StrictResume PULL fails immediately.
	writePartFixture(t, nodeA.Config().Dirs.Downloads, "doc.bin", payload[:100], storage.PartMeta{
		TransferID:   tid,
		Size:         int64(len(payload)) + 999,
		ModTimeUnix:  fi.ModTime().Unix(),
		BytesWritten: 100,
	})
	if _, _, err := nodeA.StartPullWithOptions(context.Background(), transfer.PullOptions{
		TransferID:       tid,
		PeerAddr:         fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort()),
		RelPath:          "doc.bin",
		KnownSize:        int64(len(payload)),
		KnownModTimeUnix: fi.ModTime().Unix(),
		StrictResume:     true,
	}); !errors.Is(err, storage.ErrResumeMetaMismatch) {
		t.Fatalf("expected ErrResumeMetaMismatch on strict pull resume, got %v", err)
	}

	// 2. Pre-stage .part + .meta.json on Node B with SAME TransferID but WRONG ModTimeUnix -> incoming PUSH_OFFER rejected.
	pushTID := model.MustNewUUID()
	writePartFixture(t, nodeB.Config().Dirs.Downloads, "doc.bin", payload[:512], storage.PartMeta{
		TransferID:   pushTID,
		Size:         int64(len(payload)),
		ModTimeUnix:  fi.ModTime().Unix() - 500, // mismatched mtime!
		BytesWritten: 512,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := nodeA.StartPushWithOptions(ctx, transfer.PushOptions{
		TransferID:  pushTID,
		PeerAddr:    fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort()),
		PeerID:      nodeB.PeerID(),
		PeerName:    "Receiver-B",
		FileRelPath: "doc.bin",
	})
	if err == nil {
		t.Fatal("expected PUSH_OFFER with mismatched resume metadata to be rejected")
	}
}

func TestAutoAcceptOnMatchingResumedPushOffer(t *testing.T) {
	var humanPrompted atomic.Bool
	recvDoneCh := make(chan model.TransferJob, 2)

	nodeB := startTestNode(t, "Receiver-B", NodeOptions{
		OnOffer: func(o model.IncomingOffer) {
			humanPrompted.Store(true)
		},
		OnTransferDone: func(job model.TransferJob, rec model.HistoryRecord) {
			recvDoneCh <- job
		},
	})
	nodeA := startTestNode(t, "Sender-A", NodeOptions{})

	payload := bytes.Repeat([]byte("auto-accept-resumed-push-data!!"), 5200) // ~161 KiB
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	outFile := filepath.Join(nodeA.Config().Dirs.Outbox, "deck.bin")
	if err := os.WriteFile(outFile, payload, 0o644); err != nil {
		t.Fatalf("write outbox deck.bin: %v", err)
	}
	fi, err := os.Stat(outFile)
	if err != nil {
		t.Fatalf("stat outbox deck.bin: %v", err)
	}

	const resumeOffset int64 = 65536
	tid := model.MustNewUUID()
	writePartFixture(t, nodeB.Config().Dirs.Downloads, "deck.bin", payload[:resumeOffset], storage.PartMeta{
		TransferID:   tid,
		Size:         int64(len(payload)),
		ModTimeUnix:  fi.ModTime().Unix(),
		BytesWritten: resumeOffset,
		Peer:         nodeA.device.Fingerprint(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	jobA, sendDoneCh, err := nodeA.StartPushWithOptions(ctx, transfer.PushOptions{
		TransferID:  tid,
		PeerAddr:    fmt.Sprintf("127.0.0.1:%d", nodeB.TCPPort()),
		PeerID:      nodeB.PeerID(),
		PeerName:    "Receiver-B",
		FileRelPath: "deck.bin",
	})
	if err != nil {
		t.Fatalf("StartPushWithOptions(auto-accept resume): %v", err)
	}
	if jobA.TransferID != tid {
		t.Fatalf("TransferID changed: got %q, want %q", jobA.TransferID, tid)
	}

	select {
	case finalA := <-sendDoneCh:
		if finalA.State != model.StateCompleted || finalA.SHA256 != wantSHA {
			t.Fatalf("unexpected sender final job: %+v", finalA)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for auto-accepted resumed PUSH sender")
	}

	select {
	case finalB := <-recvDoneCh:
		if finalB.State != model.StateCompleted || !finalB.Verified || finalB.SHA256 != wantSHA {
			t.Fatalf("unexpected receiver final job: %+v", finalB)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for auto-accepted resumed PUSH receiver")
	}

	if humanPrompted.Load() {
		t.Fatal("expected matching resumed PUSH_OFFER to auto-accept without re-prompting the human")
	}
	gotBytes, err := os.ReadFile(filepath.Join(nodeB.Config().Dirs.Downloads, "deck.bin"))
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("auto-accepted resumed file mismatch (err=%v)", err)
	}
}

// faultInjectingPullServer is a minimal 127.0.0.1 peer implementing HELLO + PULL_REQ +
// REDIRECT + TOKEN_AUTH + CHUNK + HASH_REPORT with deterministic per-attempt fault injection.
type faultInjectingPullServer struct {
	addr         string
	payload      []byte
	fullSHA      string
	modTimeUnix  int64
	corruptCount int // corrupt first N attempts
	dropAfter    int // if >0, drop TCP conn on attempt 1 after sending dropAfter bytes

	mu       sync.Mutex
	attempts []protocol.PullReqMsg
	ln       net.Listener
}

func startFaultInjectingPullServer(t *testing.T, payload []byte, modTimeUnix int64, corruptCount int, dropAfter int) *faultInjectingPullServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fault server: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	sum := sha256.Sum256(payload)
	s := &faultInjectingPullServer{
		addr:         ln.Addr().String(),
		payload:      payload,
		fullSHA:      hex.EncodeToString(sum[:]),
		modTimeUnix:  modTimeUnix,
		corruptCount: corruptCount,
		dropAfter:    dropAfter,
		ln:           ln,
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.handleControl(conn)
		}
	}()
	return s
}

func (s *faultInjectingPullServer) getAttempts() []protocol.PullReqMsg {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]protocol.PullReqMsg, len(s.attempts))
	copy(cp, s.attempts)
	return cp
}

func (s *faultInjectingPullServer) handleControl(raw net.Conn) {
	defer raw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := testDevice("fault-server").Server(ctx, raw, "")
	if err != nil {
		return
	}

	if _, err := transfer.ExchangeHello(ctx, conn, protocol.HelloMsg{
		PeerID:  "fault-server",
		Name:    "Fault-Server",
		TCPPort: 9999,
		Version: protocol.ProtocolVersion,
	}); err != nil {
		return
	}

	frame, err := protocol.ReadFrame(conn)
	if err != nil || frame.Type != protocol.MsgPullReq {
		return
	}
	var req protocol.PullReqMsg
	if err := protocol.DecodeJSONPayload(frame, &req); err != nil {
		return
	}

	s.mu.Lock()
	s.attempts = append(s.attempts, req)
	attemptIdx := len(s.attempts)
	s.mu.Unlock()

	dataLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	port := dataLn.Addr().(*net.TCPAddr).Port
	tok, _ := protocol.GenerateToken()

	go s.serveData(dataLn, req, tok, attemptIdx)

	_ = protocol.WriteJSONFrame(conn, protocol.MsgRedirect, protocol.RedirectMsg{
		TransferID: req.TransferID,
		Port:       port,
		Token:      tok,
		Offset:     req.Offset,
		File: protocol.FileMeta{
			Name:        "payload.bin",
			RelPath:     req.RelPath,
			Size:        int64(len(s.payload)),
			ModTimeUnix: s.modTimeUnix,
		},
	})
}

func (s *faultInjectingPullServer) serveData(ln net.Listener, req protocol.PullReqMsg, token string, attemptIdx int) {
	defer ln.Close()
	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	raw, err := ln.Accept()
	if err != nil {
		return
	}
	defer raw.Close()
	conn, err := testDevice("fault-server").Server(context.Background(), raw, "")
	if err != nil {
		return
	}

	authFrame, err := protocol.ReadFrame(conn)
	if err != nil || authFrame.Type != protocol.MsgTokenAuth {
		return
	}
	var auth protocol.TokenAuthMsg
	if err := protocol.DecodeJSONPayload(authFrame, &auth); err != nil || auth.Token != token {
		return
	}
	_ = protocol.WriteJSONFrame(conn, protocol.MsgAck, protocol.AckMsg{TransferID: req.TransferID, OK: true})

	offset := req.Offset
	corruptThis := attemptIdx <= s.corruptCount
	dropThis := attemptIdx == 1 && s.dropAfter > 0
	sent := 0

	for offset < int64(len(s.payload)) {
		end := offset + protocol.DefaultChunkSize
		if end > int64(len(s.payload)) {
			end = int64(len(s.payload))
		}
		chunk := append([]byte(nil), s.payload[offset:end]...)
		if corruptThis && sent == 0 && len(chunk) > 0 {
			chunk[0] ^= 0xff // flip byte to trigger SHA-256 verification failure
		}
		if err := protocol.WriteChunkFrame(conn, offset, chunk); err != nil {
			return
		}
		offset = end
		sent += len(chunk)
		if dropThis && sent >= s.dropAfter {
			// Abrupt mid-stream disconnect before HASH_REPORT!
			return
		}
	}

	_ = protocol.WriteJSONFrame(conn, protocol.MsgHashReport, protocol.HashReportMsg{
		TransferID: req.TransferID,
		SHA256:     s.fullSHA,
		TotalBytes: int64(len(s.payload)),
	})
	_, _ = protocol.ReadFrame(conn) // drain ACK or ERR
}

func TestHashMismatchDeleteAndRestartOnce(t *testing.T) {
	payload := bytes.Repeat([]byte("hash-restart-once-payload-012345"), 3500) // ~112 KiB
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	const modTimeUnix int64 = 1765991000

	t.Run("fails_once_restarts_at_zero_and_succeeds", func(t *testing.T) {
		srv := startFaultInjectingPullServer(t, payload, modTimeUnix, 1, 0)

		var retriesMu sync.Mutex
		var retryReasons []string
		nodeA := startTestNode(t, "Client-A", NodeOptions{
			RetryPolicy: transfer.RetryPolicy{
				MaxAttempts:     3,
				BaseDelay:       20 * time.Millisecond,
				MaxDelay:        100 * time.Millisecond,
				JitterFraction:  0.1,
				MaxHashRestarts: 1,
			},
			OnRetry: func(transferID string, attempt int, delay time.Duration, reason string) {
				retriesMu.Lock()
				retryReasons = append(retryReasons, reason)
				retriesMu.Unlock()
			},
		})

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		job, doneCh, err := nodeA.StartPull(ctx, srv.addr, "fault-server", "Fault-Server", "payload.bin")
		if err != nil {
			t.Fatalf("StartPull: %v", err)
		}

		finalJob := <-doneCh
		if finalJob.State != model.StateCompleted || !finalJob.Verified || finalJob.SHA256 != wantSHA {
			t.Fatalf("expected completed after 1 hash restart, got %+v", finalJob)
		}

		attempts := srv.getAttempts()
		if len(attempts) != 2 {
			t.Fatalf("expected exactly 2 attempts (1 corrupt + 1 restart), got %d", len(attempts))
		}
		if attempts[0].TransferID != job.TransferID || attempts[1].TransferID != job.TransferID {
			t.Fatalf("TransferID must remain stable across restart: %+v", attempts)
		}
		if attempts[1].Offset != 0 {
			t.Fatalf("hash-mismatch restart must start at offset 0, got %d", attempts[1].Offset)
		}

		gotBytes, err := os.ReadFile(filepath.Join(nodeA.Config().Dirs.Downloads, "payload.bin"))
		if err != nil || !bytes.Equal(gotBytes, payload) {
			t.Fatalf("restarted file mismatch (err=%v)", err)
		}
		hist, _ := nodeA.History().List(ctx)
		if len(hist) != 1 || hist[0].State != model.StateCompleted {
			t.Fatalf("expected 1 completed history entry, got %+v", hist)
		}
	})

	t.Run("fails_twice_marks_failed_and_records_history", func(t *testing.T) {
		srv := startFaultInjectingPullServer(t, payload, modTimeUnix, 5, 0) // always corrupt!

		nodeA := startTestNode(t, "Client-A", NodeOptions{
			RetryPolicy: transfer.RetryPolicy{
				MaxAttempts:     4,
				BaseDelay:       20 * time.Millisecond,
				MaxDelay:        100 * time.Millisecond,
				JitterFraction:  0.1,
				MaxHashRestarts: 1,
			},
		})

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		job, doneCh, err := nodeA.StartPull(ctx, srv.addr, "fault-server", "Fault-Server", "payload.bin")
		if err != nil {
			t.Fatalf("StartPull: %v", err)
		}

		finalJob := <-doneCh
		if finalJob.State != model.StateFailed {
			t.Fatalf("expected StateFailed after 2nd hash mismatch, got %+v", finalJob)
		}

		// Must restart ONCE (total 2 attempts, NEVER 3+).
		attempts := srv.getAttempts()
		if len(attempts) != 2 {
			t.Fatalf("expected exactly 2 attempts (initial + 1 restart), got %d", len(attempts))
		}
		if attempts[0].TransferID != job.TransferID || attempts[1].TransferID != job.TransferID {
			t.Fatalf("TransferID must remain stable: %+v", attempts)
		}

		// Corrupted .part and .meta.json must be deleted.
		if _, err := os.Stat(filepath.Join(nodeA.Config().Dirs.Downloads, "payload.bin.part")); !os.IsNotExist(err) {
			t.Fatalf("expected corrupted .part to be deleted")
		}
		if _, err := os.Stat(filepath.Join(nodeA.Config().Dirs.Downloads, "payload.bin")); !os.IsNotExist(err) {
			t.Fatalf("corrupted final file must not exist")
		}

		hist, _ := nodeA.History().List(ctx)
		if len(hist) != 1 || hist[0].State != model.StateFailed || hist[0].TransferID != job.TransferID {
			t.Fatalf("expected 1 failed history record, got %+v", hist)
		}
	})
}

func TestParentOwnedRetryBackoffAndMidStreamResume(t *testing.T) {
	payload := bytes.Repeat([]byte("midstream-drop-and-resume-payload!"), 5500) // ~187 KiB
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	const modTimeUnix int64 = 1765992000

	// Drop connection mid-stream on attempt 1 right after 64 KiB chunk!
	srv := startFaultInjectingPullServer(t, payload, modTimeUnix, 0, protocol.DefaultChunkSize)

	var retryCount atomic.Int32
	var observedDelay atomic.Int64
	nodeA := startTestNode(t, "Client-A", NodeOptions{
		RetryPolicy: transfer.RetryPolicy{
			MaxAttempts:     3,
			BaseDelay:       30 * time.Millisecond,
			MaxDelay:        200 * time.Millisecond,
			JitterFraction:  0.2,
			MaxHashRestarts: 1,
		},
		OnRetry: func(transferID string, attempt int, delay time.Duration, reason string) {
			retryCount.Add(1)
			observedDelay.Store(int64(delay))
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	job, doneCh, err := nodeA.StartPull(ctx, srv.addr, "fault-server", "Fault-Server", "payload.bin")
	if err != nil {
		t.Fatalf("StartPull: %v", err)
	}

	finalJob := <-doneCh
	if finalJob.State != model.StateCompleted || !finalJob.Verified || finalJob.SHA256 != wantSHA {
		t.Fatalf("expected completed after mid-stream retry+resume, got %+v", finalJob)
	}
	if retryCount.Load() != 1 || observedDelay.Load() <= 0 {
		t.Fatalf("expected 1 parent-owned retry with positive backoff, got count=%d delay=%v", retryCount.Load(), time.Duration(observedDelay.Load()))
	}

	attempts := srv.getAttempts()
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts (drop + resume), got %d", len(attempts))
	}
	if attempts[0].TransferID != job.TransferID || attempts[1].TransferID != job.TransferID {
		t.Fatalf("TransferID must remain stable across retry: %+v", attempts)
	}
	if attempts[0].Offset != 0 || attempts[1].Offset != protocol.DefaultChunkSize {
		t.Fatalf("expected attempt 0 offset=0 and attempt 1 resume offset=%d, got %d and %d",
			protocol.DefaultChunkSize, attempts[0].Offset, attempts[1].Offset)
	}

	gotBytes, err := os.ReadFile(filepath.Join(nodeA.Config().Dirs.Downloads, "payload.bin"))
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("resumed file bytes mismatch (err=%v)", err)
	}
	hist, _ := nodeA.History().List(ctx)
	if len(hist) != 1 || hist[0].State != model.StateCompleted {
		t.Fatalf("expected 1 completed history entry after retry+resume, got %+v", hist)
	}
}
