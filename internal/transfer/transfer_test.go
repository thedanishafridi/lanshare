package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
)

func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srvCh := make(chan net.Conn, 1)
	errCh := make(chan error, 1)
	go func() {
		c, aErr := ln.Accept()
		if aErr != nil {
			errCh <- aErr
			return
		}
		srvCh <- c
	}()

	client, err := net.DialTimeout("tcp", ln.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatalf("net.DialTimeout: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	select {
	case server := <-srvCh:
		t.Cleanup(func() { _ = server.Close() })
		return client, server
	case aErr := <-errCh:
		t.Fatalf("Accept failed: %v", aErr)
		return nil, nil
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for loopback TCP accept")
		return nil, nil
	}
}

func TestExchangeHelloOverNetPipeAndTCP(t *testing.T) {
	runPair := func(t *testing.T, c1, c2 net.Conn) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		localA := protocol.HelloMsg{PeerID: model.MustNewUUID(), Name: "Alice", TCPPort: 9001, Version: protocol.ProtocolVersion}
		localB := protocol.HelloMsg{PeerID: model.MustNewUUID(), Name: "Bob", TCPPort: 9002, Version: protocol.ProtocolVersion}

		var gotA, gotB protocol.HelloMsg
		var errA, errB error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			gotA, errA = ExchangeHello(ctx, c1, localA)
		}()
		go func() {
			defer wg.Done()
			gotB, errB = ExchangeHello(ctx, c2, localB)
		}()
		wg.Wait()

		if errA != nil || errB != nil {
			t.Fatalf("ExchangeHello errors: errA=%v errB=%v", errA, errB)
		}
		if gotA != localB || gotB != localA {
			t.Fatalf("HELLO mismatch: gotA=%+v gotB=%+v", gotA, gotB)
		}
	}

	t.Run("net_pipe", func(t *testing.T) {
		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		runPair(t, c1, c2)
	})

	t.Run("loopback_tcp", func(t *testing.T) {
		c1, c2 := tcpPair(t)
		runPair(t, c1, c2)
	})
}

func TestListReqRespRelativePathsValidated(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(filepath.Join(shared, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir shared/docs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(shared, "docs", "readme.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}
	if err := os.WriteFile(filepath.Join(shared, "data.bin"), []byte("123456"), 0o644); err != nil {
		t.Fatalf("write data.bin: %v", err)
	}

	client, server := tcpPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	idx := storage.NewSharedIndexer(shared)
	srvErrCh := make(chan error, 1)
	go func() {
		frame, err := protocol.ReadFrame(server)
		if err != nil {
			srvErrCh <- err
			return
		}
		if frame.Type != protocol.MsgListReq {
			srvErrCh <- ErrUnexpectedFrame
			return
		}
		srvErrCh <- ServeListResponse(ctx, server, "peer-srv", "Server", idx)
	}()

	resp, err := RequestFileList(ctx, client)
	if err != nil {
		t.Fatalf("RequestFileList: %v", err)
	}
	if srvErr := <-srvErrCh; srvErr != nil {
		t.Fatalf("ServeListResponse: %v", srvErr)
	}
	if len(resp.Files) != 2 || resp.Files[0].RelPath != "data.bin" || resp.Files[1].RelPath != "docs/readme.txt" {
		t.Fatalf("unexpected relative file listing: %+v", resp.Files)
	}

	// Malicious peer returning an absolute Windows path must be rejected by security.SanitizeListing.
	badClient, badServer := net.Pipe()
	defer badClient.Close()
	defer badServer.Close()
	go func() {
		_, _ = protocol.ReadFrame(badServer)
		_ = protocol.WriteJSONFrame(badServer, protocol.MsgListResp, protocol.ListRespMsg{
			PeerID:   "evil",
			PeerName: "Evil",
			Files: []protocol.FileMeta{
				{Name: "win.ini", RelPath: `C:\Windows\win.ini`, Size: 10},
			},
		})
	}()
	if _, err := RequestFileList(ctx, badClient); err == nil {
		t.Fatal("expected RequestFileList to reject absolute path in LIST_RESP")
	}
}

func TestSendReceiveFileWithSHA256AndResume(t *testing.T) {
	// 200 KiB (>3 chunks at 64 KiB) to exercise multi-chunk streaming and progress reporting.
	payload := bytes.Repeat([]byte("LANShare-Chunk-Payload-0123456789!"), 6200)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	const modTimeUnix int64 = 1765985000

	t.Run("full_transfer_over_loopback_tcp", func(t *testing.T) {
		tmp := t.TempDir()
		srcPath := filepath.Join(tmp, "src.bin")
		if err := os.WriteFile(srcPath, payload, 0o644); err != nil {
			t.Fatalf("write src: %v", err)
		}

		partPath := filepath.Join(tmp, "dst.bin.part")
		metaPath := filepath.Join(tmp, "dst.bin.meta.json")
		lockPath := filepath.Join(tmp, "dst.bin.lock")

		senderConn, receiverConn := tcpPair(t)
		ctx, cancel := context.WithTimeout(WithTransferID(context.Background(), model.MustNewUUID()), 10*time.Second)
		defer cancel()

		var sendRes SendResult
		var sendErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			sendRes, sendErr = SendFile(ctx, senderConn, srcPath, 0, nil)
		}()

		var progressCalls int
		var lastBytes int64
		recvRes, recvErr := ReceiveFile(
			ctx, receiverConn, partPath, metaPath, lockPath,
			0, int64(len(payload)), modTimeUnix, wantSHA, nil,
			func(p ProgressUpdate) {
				progressCalls++
				if p.BytesDone < lastBytes {
					t.Errorf("non-monotonic progress: %d < %d", p.BytesDone, lastBytes)
				}
				lastBytes = p.BytesDone
			},
		)
		wg.Wait()

		if sendErr != nil || recvErr != nil {
			t.Fatalf("transfer errors: send=%v recv=%v", sendErr, recvErr)
		}
		if sendRes.SHA256 != wantSHA || recvRes.SHA256 != wantSHA {
			t.Fatalf("SHA mismatch: send=%q recv=%q want=%q", sendRes.SHA256, recvRes.SHA256, wantSHA)
		}
		if progressCalls < 3 || lastBytes != int64(len(payload)) {
			t.Fatalf("unexpected progress callbacks: calls=%d lastBytes=%d total=%d", progressCalls, lastBytes, len(payload))
		}

		// Handle must be closed before return so atomic os.Rename succeeds cleanly on Windows.
		finalPath := filepath.Join(tmp, "dst.bin")
		if err := os.Rename(partPath, finalPath); err != nil {
			t.Fatalf("os.Rename after ReceiveFile failed: %v", err)
		}
		gotBytes, err := os.ReadFile(finalPath)
		if err != nil || !bytes.Equal(gotBytes, payload) {
			t.Fatalf("final file content mismatch (err=%v)", err)
		}
	})

	t.Run("resume_with_hash_seed_over_net_pipe", func(t *testing.T) {
		tmp := t.TempDir()
		srcPath := filepath.Join(tmp, "src.bin")
		if err := os.WriteFile(srcPath, payload, 0o644); err != nil {
			t.Fatalf("write src: %v", err)
		}

		const resumeOffset int64 = 70000
		partPath := filepath.Join(tmp, "resumed.bin.part")
		metaPath := filepath.Join(tmp, "resumed.bin.meta.json")
		lockPath := filepath.Join(tmp, "resumed.bin.lock")
		tid := model.MustNewUUID()

		// Pre-populate .part and .meta.json with first resumeOffset bytes.
		if err := os.WriteFile(partPath, payload[:resumeOffset], 0o644); err != nil {
			t.Fatalf("write partial .part: %v", err)
		}
		if err := savePartMeta(context.Background(), metaPath, storage.PartMeta{
			TransferID:   tid,
			Size:         int64(len(payload)),
			ModTimeUnix:  modTimeUnix,
			BytesWritten: resumeOffset,
		}); err != nil {
			t.Fatalf("savePartMeta: %v", err)
		}

		sendSeed := sha256.New()
		sendSeed.Write(payload[:resumeOffset])
		recvSeed := sha256.New()
		recvSeed.Write(payload[:resumeOffset])

		senderConn, receiverConn := net.Pipe()
		defer senderConn.Close()
		defer receiverConn.Close()

		ctx, cancel := context.WithTimeout(WithTransferID(context.Background(), tid), 10*time.Second)
		defer cancel()

		var sendRes SendResult
		var sendErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			sendRes, sendErr = SendFile(ctx, senderConn, srcPath, resumeOffset, sendSeed)
		}()

		recvRes, recvErr := ReceiveFile(
			ctx, receiverConn, partPath, metaPath, lockPath,
			resumeOffset, int64(len(payload)), modTimeUnix, wantSHA, recvSeed, nil,
		)
		wg.Wait()

		if sendErr != nil || recvErr != nil {
			t.Fatalf("resume transfer errors: send=%v recv=%v", sendErr, recvErr)
		}
		if sendRes.BytesSent != int64(len(payload))-resumeOffset || recvRes.BytesReceived != int64(len(payload))-resumeOffset {
			t.Fatalf("unexpected resumed byte counts: send=%d recv=%d", sendRes.BytesSent, recvRes.BytesReceived)
		}
		if sendRes.SHA256 != wantSHA || recvRes.SHA256 != wantSHA {
			t.Fatalf("resumed SHA mismatch: send=%q recv=%q want=%q", sendRes.SHA256, recvRes.SHA256, wantSHA)
		}
		got, err := os.ReadFile(partPath)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("resumed file bytes mismatch (err=%v)", err)
		}
	})
}

// corruptChunkConn flips one byte inside the first CHUNK frame written through it.
type corruptChunkConn struct {
	net.Conn
	corrupted atomic.Bool
}

func (c *corruptChunkConn) Write(p []byte) (int, error) {
	// Frame header is 10 bytes ("LNSH", v1, MsgChunk=10, len) followed by 8-byte offset + data.
	// WriteFrame writes header and payload in separate Write calls; flip a byte in the first payload write (>16 bytes).
	if len(p) > 16 && !bytes.HasPrefix(p, protocol.FrameMagic[:]) && c.corrupted.CompareAndSwap(false, true) {
		cp := append([]byte(nil), p...)
		cp[len(cp)-1] ^= 0xff
		return c.Conn.Write(cp)
	}
	return c.Conn.Write(p)
}

func TestReceiveFileChecksumMismatchRejection(t *testing.T) {
	tmp := t.TempDir()
	payload := bytes.Repeat([]byte("integrity-check-bytes-"), 200)
	srcPath := filepath.Join(tmp, "src.bin")
	if err := os.WriteFile(srcPath, payload, 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	partPath := filepath.Join(tmp, "corrupt.bin.part")
	metaPath := filepath.Join(tmp, "corrupt.bin.meta.json")
	lockPath := filepath.Join(tmp, "corrupt.bin.lock")

	rawSender, receiverConn := net.Pipe()
	defer rawSender.Close()
	defer receiverConn.Close()
	senderConn := &corruptChunkConn{Conn: rawSender}

	ctx, cancel := context.WithTimeout(WithTransferID(context.Background(), model.MustNewUUID()), 5*time.Second)
	defer cancel()

	var sendErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, sendErr = SendFile(ctx, senderConn, srcPath, 0, nil)
	}()

	_, recvErr := ReceiveFile(ctx, receiverConn, partPath, metaPath, lockPath, 0, int64(len(payload)), 1765986000, "", nil, nil)
	wg.Wait()

	if !errors.Is(recvErr, storage.ErrHashMismatch) {
		t.Fatalf("expected ReceiveFile ErrHashMismatch, got %v", recvErr)
	}
	if !errors.Is(sendErr, ErrRemoteVerificationFailed) {
		t.Fatalf("expected SendFile ErrRemoteVerificationFailed, got %v", sendErr)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("expected corrupted .part to be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("expected corrupted .meta.json to be deleted, stat err=%v", err)
	}
}

func TestPushOfferAcceptRejectTTLExpiryAndControlDrop(t *testing.T) {
	makeOffer := func() protocol.PushOfferMsg {
		return protocol.PushOfferMsg{
			TransferID: model.MustNewUUID(),
			SenderID:   "peer-a",
			SenderName: "Alice",
			File: protocol.FileMeta{
				Name:        "notes.pdf",
				RelPath:     "notes.pdf",
				Size:        16384,
				ModTimeUnix: 1765987000,
			},
			TTLSeconds: 60,
		}
	}

	t.Run("accept_with_receiver_offset", func(t *testing.T) {
		client, server := tcpPair(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		offer := makeOffer()
		srvDone := make(chan error, 1)
		go func() {
			frame, err := protocol.ReadFrame(server)
			if err != nil {
				srvDone <- err
				return
			}
			var got protocol.PushOfferMsg
			if err := protocol.DecodeJSONPayload(frame, &got); err != nil {
				srvDone <- err
				return
			}
			dec, err := HandlePushOffer(ctx, server, got, 5*time.Second, func(inc model.IncomingOffer) (<-chan OfferDecision, func(), error) {
				ch := make(chan OfferDecision, 1)
				ch <- OfferDecision{Accepted: true, Offset: 4096}
				return ch, func() {}, nil
			})
			if err != nil || !dec.Accepted || dec.Offset != 4096 {
				srvDone <- errors.New("unexpected server accept decision")
				return
			}
			srvDone <- nil
		}()

		dec, err := SendPushOffer(ctx, client, offer, 5*time.Second)
		if err != nil {
			t.Fatalf("SendPushOffer: %v", err)
		}
		if !dec.Accepted || dec.Offset != 4096 {
			t.Fatalf("client decision = %+v, want Accepted=true Offset=4096", dec)
		}
		if srvErr := <-srvDone; srvErr != nil {
			t.Fatalf("server error: %v", srvErr)
		}
	})

	t.Run("user_reject", func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		offer := makeOffer()
		srvDone := make(chan error, 1)
		go func() {
			frame, err := protocol.ReadFrame(server)
			if err != nil {
				srvDone <- err
				return
			}
			var got protocol.PushOfferMsg
			if err := protocol.DecodeJSONPayload(frame, &got); err != nil {
				srvDone <- err
				return
			}
			_, err = HandlePushOffer(ctx, server, got, 5*time.Second, func(inc model.IncomingOffer) (<-chan OfferDecision, func(), error) {
				ch := make(chan OfferDecision, 1)
				ch <- OfferDecision{Accepted: false, Reason: "USER_REJECTED"}
				return ch, func() {}, nil
			})
			srvDone <- err
		}()

		dec, err := SendPushOffer(ctx, client, offer, 5*time.Second)
		if err != nil {
			t.Fatalf("SendPushOffer(reject): %v", err)
		}
		if dec.Accepted || dec.Reason != "USER_REJECTED" {
			t.Fatalf("expected USER_REJECTED, got %+v", dec)
		}
		if srvErr := <-srvDone; srvErr != nil {
			t.Fatalf("server error: %v", srvErr)
		}
	})

	t.Run("ttl_expiry_cleans_up_and_rejects", func(t *testing.T) {
		client, server := tcpPair(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		offer := makeOffer()
		var cleaned atomic.Bool
		srvErrCh := make(chan error, 1)

		go func() {
			frame, err := protocol.ReadFrame(server)
			if err != nil {
				srvErrCh <- err
				return
			}
			var got protocol.PushOfferMsg
			if err := protocol.DecodeJSONPayload(frame, &got); err != nil {
				srvErrCh <- err
				return
			}
			_, err = HandlePushOffer(ctx, server, got, 90*time.Millisecond, func(inc model.IncomingOffer) (<-chan OfferDecision, func(), error) {
				ch := make(chan OfferDecision, 1) // never receives decision -> TTL fires
				return ch, func() { cleaned.Store(true) }, nil
			})
			srvErrCh <- err
		}()

		dec, err := SendPushOffer(ctx, client, offer, 5*time.Second)
		if err != nil {
			t.Fatalf("SendPushOffer(ttl): %v", err)
		}
		if dec.Accepted || dec.Reason != "EXPIRED" {
			t.Fatalf("expected EXPIRED rejection on client, got %+v", dec)
		}
		if srvErr := <-srvErrCh; !errors.Is(srvErr, ErrOfferExpired) {
			t.Fatalf("expected server ErrOfferExpired, got %v", srvErr)
		}
		if !cleaned.Load() {
			t.Fatal("expected offer cleanup callback to be called on TTL expiry")
		}
	})

	t.Run("control_drop_while_waiting_cleans_up", func(t *testing.T) {
		client, server := tcpPair(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		offer := makeOffer()
		registeredCh := make(chan struct{})
		cleanedCh := make(chan struct{})
		srvErrCh := make(chan error, 1)

		go func() {
			frame, err := protocol.ReadFrame(server)
			if err != nil {
				srvErrCh <- err
				return
			}
			var got protocol.PushOfferMsg
			if err := protocol.DecodeJSONPayload(frame, &got); err != nil {
				srvErrCh <- err
				return
			}
			_, err = HandlePushOffer(ctx, server, got, 10*time.Second, func(inc model.IncomingOffer) (<-chan OfferDecision, func(), error) {
				close(registeredCh)
				ch := make(chan OfferDecision, 1)
				return ch, func() { close(cleanedCh) }, nil
			})
			srvErrCh <- err
		}()

		if err := protocol.WriteJSONFrame(client, protocol.MsgPushOffer, offer); err != nil {
			t.Fatalf("write PUSH_OFFER: %v", err)
		}
		<-registeredCh

		// Sender drops the TCP control connection before the human responds.
		_ = client.Close()

		select {
		case <-cleanedCh:
		case <-time.After(3 * time.Second):
			t.Fatal("expected offer cleanup on control disconnect")
		}

		select {
		case srvErr := <-srvErrCh:
			if !errors.Is(srvErr, ErrControlDisconnected) {
				t.Fatalf("expected ErrControlDisconnected, got %v", srvErr)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("HandlePushOffer did not exit after control disconnect")
		}
	})
}
