package worker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
)

var testKey = func() *secure.Identity {
	id, err := secure.New()
	if err != nil {
		panic(err)
	}
	return id
}()

// The token alone isn't enough: a device other than the one that agreed the transfer is
// dropped before it can show it, and the right one still gets through afterwards.
func TestWorkerRefusesDataConnectionFromAnotherDevice(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "shared"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "shared", "a.txt"), []byte("secret"), 0o644)
	tid := model.MustNewUUID()
	token, _ := protocol.GenerateToken()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inW, evCh, _ := runWorkerAsync(ctx, protocol.ParentCommand{
		Type: protocol.IPCCommandRun, Role: protocol.WorkerRoleListen, Direction: protocol.WorkerDirSend,
		TransferID: tid, PeerAddr: "127.0.0.1", Token: token, FileRelPath: "a.txt", Size: 6, DataDir: dir,
	}, Options{Logger: config.NewLoggerWithWriter(io.Discard, slog.LevelError)})
	defer inW.Close()
	addr := fmt.Sprintf("127.0.0.1:%d", (<-evCh).Port)

	try := func(id *secure.Identity) error {
		raw, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			return err
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
		conn, err := id.Client(ctx, raw, "")
		if err != nil {
			return err
		}
		if err := protocol.WriteJSONFrame(conn, protocol.MsgTokenAuth, protocol.TokenAuthMsg{TransferID: tid, Token: token}); err != nil {
			return err
		}
		reply, err := protocol.ReadFrame(conn)
		if err == nil && reply.Type != protocol.MsgAck {
			err = fmt.Errorf("reply %v", reply.Type)
		}
		return err
	}
	stranger, err := secure.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := try(stranger); err == nil {
		t.Fatal("a stranger with the token was let in")
	}
	if err := try(testKey); err != nil {
		t.Fatalf("the right device was refused: %v", err)
	}
}

func runWorkerAsync(
	ctx context.Context,
	cmd protocol.ParentCommand,
	opts Options,
) (stdinW *io.PipeWriter, eventsCh <-chan protocol.WorkerEvent, errCh <-chan error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	// One test key plays both ends unless the test names others.
	if cmd.Identity == "" {
		cmd.Identity, _ = testKey.Export()
	}
	if cmd.PeerFingerprint == "" {
		cmd.PeerFingerprint = testKey.Fingerprint()
	}

	evCh := make(chan protocol.WorkerEvent, 32)
	doneErr := make(chan error, 1)

	go func() {
		defer close(evCh)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 0, 16*1024), 1<<20)
		for sc.Scan() {
			if ev, err := protocol.DecodeWorkerEvent(sc.Bytes()); err == nil {
				evCh <- ev
			}
		}
	}()

	go func() {
		err := RunWithOptions(ctx, inR, outW, opts)
		_ = outW.Close()
		doneErr <- err
	}()

	go func() {
		_ = protocol.WriteParentCommand(inW, cmd)
	}()

	return inW, evCh, doneErr
}

func TestWorkerListenAndDialEndToEnd(t *testing.T) {
	senderDir := t.TempDir()
	recvDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(senderDir, "shared"), 0o755); err != nil {
		t.Fatalf("mkdir shared: %v", err)
	}
	payload := bytes.Repeat([]byte("worker-stream-test-data-"), 4096) // ~96 KiB
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(senderDir, "shared", "demo.bin"), payload, 0o644); err != nil {
		t.Fatalf("write demo.bin: %v", err)
	}

	tid := model.MustNewUUID()
	token, err := protocol.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var logBuf bytes.Buffer
	opts := Options{Logger: config.NewLoggerWithWriter(&logBuf, slog.LevelInfo)}

	sendIn, sendEvCh, sendErrCh := runWorkerAsync(ctx, protocol.ParentCommand{
		Type:        protocol.IPCCommandRun,
		Role:        protocol.WorkerRoleListen,
		Direction:   protocol.WorkerDirSend,
		TransferID:  tid,
		Offset:      0,
		PeerAddr:    "127.0.0.1",
		Token:       token,
		FileRelPath: "demo.bin",
		Size:        int64(len(payload)),
		ModTimeUnix: 1765990000,
		DataDir:     senderDir,
	}, opts)
	defer sendIn.Close()

	// Wait for listen port.
	var listenPort int
	select {
	case ev := <-sendEvCh:
		if ev.Type != protocol.IPCEventListening || ev.Port <= 0 {
			t.Fatalf("expected listening event, got %+v", ev)
		}
		listenPort = ev.Port
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for worker listening event")
	}

	recvIn, recvEvCh, recvErrCh := runWorkerAsync(ctx, protocol.ParentCommand{
		Type:           protocol.IPCCommandRun,
		Role:           protocol.WorkerRoleDial,
		Direction:      protocol.WorkerDirReceive,
		TransferID:     tid,
		Offset:         0,
		PeerAddr:       fmt.Sprintf("127.0.0.1:%d", listenPort),
		Token:          token,
		FileRelPath:    "demo.bin",
		Size:           int64(len(payload)),
		ModTimeUnix:    1765990000,
		ExpectedSHA256: wantSHA,
		DataDir:        recvDir,
	}, opts)
	defer recvIn.Close()

	var sendCompleted, recvCompleted bool
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for ev := range sendEvCh {
			if ev.Type == protocol.IPCEventCompleted && ev.SHA256 == wantSHA {
				sendCompleted = true
			}
		}
	}()
	go func() {
		defer wg.Done()
		for ev := range recvEvCh {
			if ev.Type == protocol.IPCEventCompleted && ev.SHA256 == wantSHA {
				recvCompleted = true
			}
		}
	}()

	if err := <-sendErrCh; err != nil {
		t.Fatalf("send worker error: %v", err)
	}
	if err := <-recvErrCh; err != nil {
		t.Fatalf("recv worker error: %v", err)
	}
	wg.Wait()

	if !sendCompleted || !recvCompleted {
		t.Fatalf("expected completed events on both workers: send=%v recv=%v", sendCompleted, recvCompleted)
	}

	gotBytes, err := os.ReadFile(filepath.Join(recvDir, "downloads", "demo.bin"))
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("downloaded file mismatch (err=%v)", err)
	}
}

func TestWorkerOneTimeTokenValidation(t *testing.T) {
	cases := []struct {
		name     string
		badTID   bool
		badToken bool
	}{
		{"wrong_token", false, true},
		{"wrong_transfer_id", true, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			_ = os.MkdirAll(filepath.Join(dir, "shared"), 0o755)
			_ = os.WriteFile(filepath.Join(dir, "shared", "a.txt"), []byte("secret"), 0o644)

			tid := model.MustNewUUID()
			token, _ := protocol.GenerateToken()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			inW, evCh, errCh := runWorkerAsync(ctx, protocol.ParentCommand{
				Type:        protocol.IPCCommandRun,
				Role:        protocol.WorkerRoleListen,
				Direction:   protocol.WorkerDirSend,
				TransferID:  tid,
				PeerAddr:    "127.0.0.1",
				Token:       token,
				FileRelPath: "a.txt",
				Size:        6,
				DataDir:     dir,
			}, Options{Logger: config.NewLoggerWithWriter(io.Discard, slog.LevelError)})
			defer inW.Close()

			ev := <-evCh
			if ev.Type != protocol.IPCEventListening {
				t.Fatalf("expected listening event, got %+v", ev)
			}

			raw, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", ev.Port), 2*time.Second)
			if err != nil {
				t.Fatalf("dial listener: %v", err)
			}
			defer raw.Close()
			conn, err := testKey.Client(ctx, raw, "")
			if err != nil {
				t.Fatalf("secure listener: %v", err)
			}

			authTID := tid
			authTok := token
			if tc.badTID {
				authTID = model.MustNewUUID()
			}
			if tc.badToken {
				authTok = "0000000000000000000000000000000000000000000000000000000000000000"
			}
			if err := protocol.WriteJSONFrame(conn, protocol.MsgTokenAuth, protocol.TokenAuthMsg{
				TransferID: authTID,
				Token:      authTok,
			}); err != nil {
				t.Fatalf("write TOKEN_AUTH: %v", err)
			}

			reply, err := protocol.ReadFrame(conn)
			if err != nil || reply.Type != protocol.MsgErr {
				t.Fatalf("expected ERR reply on bad auth, got type=%v err=%v", reply.Type, err)
			}

			if wErr := <-errCh; !errors.Is(wErr, ErrUnauthorizedToken) {
				t.Fatalf("expected worker ErrUnauthorizedToken, got %v", wErr)
			}
		})
	}
}

func TestWorkerWrongIPRejectionAndConnectTimeout(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "shared"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "shared", "a.txt"), []byte("secret"), 0o644)

	tid := model.MustNewUUID()
	token, _ := protocol.GenerateToken()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Expect 127.0.0.2 so a connection originating from 127.0.0.1 is rejected as wrong IP!
	inW, evCh, errCh := runWorkerAsync(ctx, protocol.ParentCommand{
		Type:             protocol.IPCCommandRun,
		Role:             protocol.WorkerRoleListen,
		Direction:        protocol.WorkerDirSend,
		TransferID:       tid,
		PeerAddr:         "127.0.0.2",
		Token:            token,
		FileRelPath:      "a.txt",
		Size:             6,
		DataDir:          dir,
		ConnectTimeoutMS: 250,
	}, Options{Logger: config.NewLoggerWithWriter(io.Discard, slog.LevelError)})
	defer inW.Close()

	ev := <-evCh
	if ev.Type != protocol.IPCEventListening {
		t.Fatalf("expected listening event, got %+v", ev)
	}

	// Rogue client dials from 127.0.0.1; worker must close it immediately without accepting auth.
	dialer := net.Dialer{
		LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0},
		Timeout:   2 * time.Second,
	}
	conn, err := dialer.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ev.Port))
	if err == nil {
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		var b [1]byte
		if _, rErr := conn.Read(b[:]); rErr == nil {
			t.Fatal("expected rogue wrong-IP connection to be closed immediately")
		}
		_ = conn.Close()
	}

	// Since valid IP never connected, worker exits cleanly with ErrConnectTimeout.
	if wErr := <-errCh; !errors.Is(wErr, ErrConnectTimeout) {
		t.Fatalf("expected ErrConnectTimeout after wrong-IP rejection, got %v", wErr)
	}
}

func TestWorkerStdinCancelAndEOF(t *testing.T) {
	for _, mode := range []string{"cancel_cmd", "stdin_eof"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			_ = os.MkdirAll(filepath.Join(dir, "shared"), 0o755)
			_ = os.WriteFile(filepath.Join(dir, "shared", "a.txt"), []byte("secret"), 0o644)

			tid := model.MustNewUUID()
			token, _ := protocol.GenerateToken()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			inW, evCh, errCh := runWorkerAsync(ctx, protocol.ParentCommand{
				Type:             protocol.IPCCommandRun,
				Role:             protocol.WorkerRoleListen,
				Direction:        protocol.WorkerDirSend,
				TransferID:       tid,
				PeerAddr:         "127.0.0.1",
				Token:            token,
				FileRelPath:      "a.txt",
				Size:             6,
				DataDir:          dir,
				ConnectTimeoutMS: 10000,
			}, Options{Logger: config.NewLoggerWithWriter(io.Discard, slog.LevelError)})
			defer inW.Close()

			ev := <-evCh
			if ev.Type != protocol.IPCEventListening {
				t.Fatalf("expected listening event, got %+v", ev)
			}

			if mode == "cancel_cmd" {
				_ = protocol.WriteParentCommand(inW, protocol.ParentCommand{
					Type:       protocol.IPCCommandCancel,
					TransferID: tid,
				})
			} else {
				_ = inW.Close()
			}

			select {
			case wErr := <-errCh:
				if !errors.Is(wErr, ErrCancelled) {
					t.Fatalf("expected ErrCancelled for %s, got %v", mode, wErr)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("worker did not cancel promptly on %s", mode)
			}
		})
	}
}
