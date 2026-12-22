//go:build windows

package secure

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newID(t *testing.T) *Identity {
	t.Helper()
	id, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// tap records every byte that crosses the wire.
type tap struct {
	net.Conn
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *tap) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.buf.Write(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func pair(t *testing.T, server, client *Identity, serverPin, clientPin string) (sConn, cConn net.Conn, wire *tap, sErr, cErr error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		raw, err := ln.Accept()
		if err != nil {
			sErr = err
			return
		}
		t.Cleanup(func() { raw.Close() })
		c, err := server.Server(context.Background(), raw, serverPin)
		if err != nil {
			raw.Close()
			sErr = err
			return
		}
		sConn = c
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	wire = &tap{Conn: raw}
	c, err := client.Client(context.Background(), wire, clientPin)
	if err != nil {
		raw.Close()
		cErr = err
	} else {
		cConn = c
	}
	<-done
	return sConn, cConn, wire, sErr, cErr
}

func TestBothEndsLearnTheOtherAndTheWireIsUnreadable(t *testing.T) {
	a, b := newID(t), newID(t)
	s, c, wire, sErr, cErr := pair(t, a, b, b.Fingerprint(), a.Fingerprint())
	if sErr != nil || cErr != nil {
		t.Fatal(sErr, cErr)
	}
	if PeerFingerprint(s) != b.Fingerprint() || PeerFingerprint(c) != a.Fingerprint() {
		t.Fatal("fingerprints don't name the other end")
	}
	secret := bytes.Repeat([]byte("exam-answers "), 100)
	go func() { _, _ = c.Write(secret) }()
	got := make([]byte, len(secret))
	if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, secret) {
		t.Fatal("message didn't arrive", err)
	}
	wire.mu.Lock()
	defer wire.mu.Unlock()
	if bytes.Contains(wire.buf.Bytes(), []byte("exam-answers")) {
		t.Fatal("plaintext on the wire")
	}
}

func TestWrongDeviceIsRefusedByEitherEnd(t *testing.T) {
	a, b, stranger := newID(t), newID(t), newID(t)
	if _, _, _, _, cErr := pair(t, a, b, "", stranger.Fingerprint()); !errors.Is(cErr, ErrWrongDevice) {
		t.Fatalf("client accepted the wrong server: %v", cErr)
	}
	if _, _, _, sErr, _ := pair(t, a, b, stranger.Fingerprint(), ""); !errors.Is(sErr, ErrWrongDevice) {
		t.Fatalf("server accepted the wrong client: %v", sErr)
	}
}

func TestPlaintextPeerIsRefused(t *testing.T) {
	l, r := net.Pipe()
	defer l.Close()
	defer r.Close()
	go func() {
		_, _ = r.Write([]byte("LANS plain old frame, not TLS"))
		_, _ = io.Copy(io.Discard, r)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := newID(t).Server(ctx, l, ""); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("got %v", err)
	}
}

func TestIdentitySurvivesRestartAndIsNotStoredReadable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.key")
	first, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint() != again.Fingerprint() {
		t.Fatal("a restart changed the device's identity")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("PRIVATE KEY")) {
		t.Fatal("the private key is stored in the clear")
	}
	if err := os.WriteFile(path, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreate(path); err == nil {
		t.Fatal("a damaged key was silently replaced")
	}
}
