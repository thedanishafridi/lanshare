//go:build windows

package transfer

import (
	"context"
	"fmt"
	"net"
	"sync"

	"lanshare/internal/secure"
)

// peerPin holds the device that answered a transfer first. Retries, later files of the same
// batch and the data connection must reach that same device.
type peerPin struct {
	mu          sync.Mutex
	fingerprint string
}

func (p *peerPin) get() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fingerprint
}

func (p *peerPin) learn(fingerprint string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fingerprint == "" {
		p.fingerprint = fingerprint
	}
}

// dialControl opens an encrypted control connection to peerAddr. pin may be nil for a
// one-off request.
func (s *Supervisor) dialControl(ctx context.Context, peerAddr string, pin *peerPin) (net.Conn, error) {
	raw, err := (&net.Dialer{Timeout: DefaultControlTimeout}).DialContext(ctx, "tcp", peerAddr)
	if err != nil {
		return nil, fmt.Errorf("dial peer %q: %w", peerAddr, err)
	}
	conn, err := s.cfg.Identity.Client(ctx, raw, pin.get())
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("secure connection to %q: %w", peerAddr, err)
	}
	pin.learn(secure.PeerFingerprint(conn))
	return conn, nil
}
