package app

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
	"lanshare/internal/storage"
	"lanshare/internal/transfer"
)

var (
	testDevicesMu sync.Mutex
	testDevices   = map[string]*secure.Identity{}
)

// testDevice is a stand-in device: the same label always gives the same key.
func testDevice(label string) *secure.Identity {
	testDevicesMu.Lock()
	defer testDevicesMu.Unlock()
	if id := testDevices[label]; id != nil {
		return id
	}
	id, err := secure.New()
	if err != nil {
		panic(err)
	}
	testDevices[label] = id
	return id
}

// dialAs opens an encrypted control connection as the labelled device.
func dialAs(t *testing.T, label, addr string) net.Conn {
	t.Helper()
	raw, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	conn, err := testDevice(label).Client(context.Background(), raw, "")
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// recorder passes TCP through to target and keeps both directions.
type recorder struct {
	addr string
	mu   sync.Mutex
	buf  bytes.Buffer
}

func (r *recorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

func (r *recorder) has(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Contains(r.buf.Bytes(), []byte(s))
}

func (r *recorder) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Len()
}

func record(t *testing.T, target string) *recorder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	r := &recorder{addr: ln.Addr().String()}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer out.Close()
				go func() { _, _ = io.Copy(io.MultiWriter(out, r), in); _ = out.Close() }()
				_, _ = io.Copy(io.MultiWriter(in, r), out)
			}()
		}
	}()
	return r
}

func TestListeningInReadsNoNames(t *testing.T) {
	a, b := startTestNode(t, "Secretive", NodeOptions{}), startTestNode(t, "Reader", NodeOptions{})
	if err := os.WriteFile(filepath.Join(a.Config().Dirs.Shared, "exam-answers.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wire := record(t, loopbackAddr(a))
	list, err := b.ListPeerFiles(context.Background(), wire.addr)
	if err != nil || len(list.Files) != 1 {
		t.Fatalf("list through the recorder = %+v, %v", list, err)
	}
	if wire.len() == 0 {
		t.Fatal("the recorder saw nothing")
	}
	for _, s := range []string{"exam-answers", "Secretive", "Reader"} {
		if wire.has(s) {
			t.Fatalf("%q is readable on the wire", s)
		}
	}
}

func TestUnencryptedPeerGetsNothing(t *testing.T) {
	a := startTestNode(t, "Alpha", NodeOptions{})
	conn, err := net.Dial("tcp", loopbackAddr(a))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	hello := protocol.HelloMsg{PeerID: "old", Name: "Old", TCPPort: 1, Version: protocol.ProtocolVersion}
	if _, err := transfer.ExchangeHello(context.Background(), conn, hello); err == nil {
		t.Fatal("a plaintext HELLO was answered")
	}
}

// Another device that learns a transfer ID must still ask before it can continue the file.
func TestStrangerCannotContinueSomeoneElsesTransfer(t *testing.T) {
	b := startTestNode(t, "Receiver", NodeOptions{})
	tid := model.MustNewUUID()
	writePartFixture(t, b.Config().Dirs.Downloads, "deck.bin", []byte("half"), storage.PartMeta{
		TransferID: tid, Size: 8, ModTimeUnix: 1700000000, BytesWritten: 4,
		Peer: testDevice("friend").Fingerprint(),
	})
	offer := protocol.PushOfferMsg{TransferID: tid, TTLSeconds: 5, File: protocol.FileMeta{
		Name: "deck.bin", RelPath: "deck.bin", Size: 8, ModTimeUnix: 1700000000,
	}}

	answer := rawOffer(t, b, "stranger", offer)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := b.Store().GetOffer(tid); ok {
			break
		}
		select {
		case dec := <-answer:
			t.Fatalf("stranger was answered without a prompt: %+v", dec)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("no prompt appeared")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := b.Supervisor().RejectOffer(tid, ""); err != nil {
		t.Fatal(err)
	}
	if dec := <-answer; dec.Accepted {
		t.Fatal("rejected stranger was accepted")
	}

	if dec := <-rawOffer(t, b, "friend", offer); !dec.Accepted || dec.Offset != 4 {
		t.Fatalf("the device that began the transfer couldn't resume it: %+v", dec)
	}
}
