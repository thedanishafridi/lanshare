//go:build windows

// Package secure gives every node a long-lived key and runs all peer connections over
// TLS 1.3 with a certificate on both ends. There is no certificate authority on a LAN, so a
// certificate proves only "the same device as before": callers compare fingerprints.
package secure

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	// ErrWrongDevice means the peer proved a different key than the one expected.
	ErrWrongDevice = errors.New("a different device answered than the one expected")
	// ErrNotEncrypted means the peer didn't complete a TLS handshake.
	ErrNotEncrypted = errors.New("no encrypted connection (the other device may run an older LANShare)")
)

// handshakeTimeout bounds a handshake whose context carries no closer deadline.
const handshakeTimeout = 5 * time.Second

// Identity is a node's private key and self-signed certificate.
type Identity struct {
	cert        tls.Certificate
	fingerprint string
}

// Fingerprint is the hex SHA-256 of the public key.
func (id *Identity) Fingerprint() string { return id.fingerprint }

// New makes a fresh identity.
func New() (*Identity, error) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate device key: %w", err)
	}
	// The names and dates carry no meaning, and a name here would leak who this is.
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "lanshare"},
		NotBefore:    time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		return nil, fmt.Errorf("create device certificate: %w", err)
	}
	return newIdentity(der, key)
}

func newIdentity(der []byte, key ed25519.PrivateKey) (*Identity, error) {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse device certificate: %w", err)
	}
	pub, ok := leaf.PublicKey.(ed25519.PublicKey)
	if !ok || !pub.Equal(key.Public()) {
		return nil, errors.New("device certificate doesn't match its key")
	}
	return &Identity{
		cert:        tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		fingerprint: fingerprint(leaf),
	}, nil
}

// Export returns the private identity for the worker's stdin pipe. Never log it.
func (id *Identity) Export() (string, error) {
	key, err := x509.MarshalPKCS8PrivateKey(id.cert.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("encode device key: %w", err)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	return string(append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: id.cert.Certificate[0]})...)), nil
}

// Import reads what Export wrote.
func Import(text string) (*Identity, error) {
	var der []byte
	var key ed25519.PrivateKey
	for block, rest := pem.Decode([]byte(text)); block != nil; block, rest = pem.Decode(rest) {
		switch block.Type {
		case "CERTIFICATE":
			der = block.Bytes
		case "PRIVATE KEY":
			parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, errors.New("device key can't be parsed")
			}
			key, _ = parsed.(ed25519.PrivateKey)
		}
	}
	if der == nil || key == nil {
		return nil, errors.New("device identity is incomplete")
	}
	return newIdentity(der, key)
}

// LoadOrCreate reads the identity at path, or makes one on first run. The file is encrypted
// to the signed-in Windows account, so a copy of the data folder doesn't carry the key along.
func LoadOrCreate(path string) (*Identity, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		text, err := unprotect(raw)
		if err != nil {
			return nil, fmt.Errorf("this Windows account can't read the device key %q; delete the file to make a new one, then pair your devices again: %w", path, err)
		}
		id, err := Import(string(text))
		if err != nil {
			return nil, fmt.Errorf("corrupt device key %q: %w", path, err)
		}
		return id, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read device key: %w", err)
	}

	id, err := New()
	if err != nil {
		return nil, err
	}
	text, err := id.Export()
	if err != nil {
		return nil, err
	}
	blob, err := protect([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("encrypt device key: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o600); err != nil {
		return nil, fmt.Errorf("save device key: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, fmt.Errorf("save device key: %w", err)
	}
	return id, nil
}

func (id *Identity) config(pin string) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{id.cert},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		// No authority signs LAN certificates. TLS still proves the peer holds the key of the
		// certificate it shows, and VerifyConnection decides whether that key is acceptable.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			got, err := peerKey(cs)
			if err != nil {
				return err
			}
			if pin != "" && subtle.ConstantTimeCompare([]byte(got), []byte(pin)) != 1 {
				return ErrWrongDevice
			}
			return nil
		},
	}
}

// Client secures an outbound connection. A non-empty pin is the only fingerprint accepted.
func (id *Identity) Client(ctx context.Context, conn net.Conn, pin string) (*tls.Conn, error) {
	return shake(ctx, tls.Client(conn, id.config(pin)))
}

// Server secures an inbound connection. A non-empty pin is the only fingerprint accepted.
func (id *Identity) Server(ctx context.Context, conn net.Conn, pin string) (*tls.Conn, error) {
	return shake(ctx, tls.Server(conn, id.config(pin)))
}

func shake(ctx context.Context, conn *tls.Conn) (*tls.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := conn.HandshakeContext(ctx); err != nil {
		if errors.Is(err, ErrWrongDevice) {
			return nil, ErrWrongDevice
		}
		return nil, fmt.Errorf("%w: %v", ErrNotEncrypted, err)
	}
	return conn, nil
}

// PeerFingerprint is the key the other end of conn proved, or "" when conn isn't secured.
func PeerFingerprint(conn net.Conn) string {
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return ""
	}
	got, err := peerKey(tc.ConnectionState())
	if err != nil {
		return ""
	}
	return got
}

func peerKey(cs tls.ConnectionState) (string, error) {
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("peer sent no certificate")
	}
	leaf := cs.PeerCertificates[0]
	if _, ok := leaf.PublicKey.(ed25519.PublicKey); !ok {
		return "", errors.New("peer certificate isn't a LANShare key")
	}
	return fingerprint(leaf), nil
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

func protect(plain []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func unprotect(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("the file is empty")
	}
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func takeBlob(b windows.DataBlob) []byte {
	out := append([]byte(nil), unsafe.Slice(b.Data, b.Size)...)
	_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	return out
}
