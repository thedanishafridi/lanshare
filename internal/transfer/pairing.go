//go:build windows

package transfer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
)

// Pairing shows the same six digits on both screens. The digits come from both devices' keys,
// so somebody relaying the connection with keys of their own makes the two codes differ. Each
// side commits to its random number before seeing the other's, so nobody can search for a
// matching code; a relay gets one guess in a million per attempt that a person starts.

// PairingTTL is how long both people have to compare the code.
const PairingTTL = 2 * time.Minute

var (
	// ErrPairingBusy means a pairing is already on screen here or on the other device.
	ErrPairingBusy = errors.New("a pairing is already in progress")
	// ErrPairingNotFound means the pairing is over or never was.
	ErrPairingNotFound = errors.New("pairing not found")
)

type pairing struct {
	info   model.Pairing
	answer chan bool // the local user's decision
}

// PairingSnapshot is the pairing on screen, if any.
func (s *Supervisor) PairingSnapshot() *model.Pairing {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pairing == nil || s.pairing.info.Code == "" {
		return nil
	}
	info := s.pairing.info
	return &info
}

// StartPairing contacts peerAddr and returns once both screens can show the code.
func (s *Supervisor) StartPairing(ctx context.Context, peerAddr string) (model.Pairing, error) {
	p, err := s.reservePairing(false)
	if err != nil {
		return model.Pairing{}, err
	}
	conn, err := s.dialControl(ctx, peerAddr, nil)
	if err != nil {
		s.releasePairing(p)
		return model.Pairing{}, err
	}
	fail := func(err error) (model.Pairing, error) {
		_ = conn.Close()
		s.releasePairing(p)
		return model.Pairing{}, err
	}
	remote, err := s.helloPeer(ctx, conn, peerAddr)
	if err != nil {
		return fail(err)
	}
	_ = conn.SetDeadline(time.Now().Add(DefaultControlTimeout))

	mine, err := newNonce()
	if err != nil {
		return fail(err)
	}
	if err := sendPair(conn, protocol.PairCommit, commitment(mine)); err != nil {
		return fail(err)
	}
	theirs, err := readPair(conn, protocol.PairNonce)
	if err != nil {
		return fail(err)
	}
	if err := sendPair(conn, protocol.PairReveal, mine); err != nil {
		return fail(err)
	}
	info := s.showPairing(p, conn, remote, pairingCode(s.cfg.Identity.Fingerprint(), secure.PeerFingerprint(conn), mine, theirs))
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer conn.Close()
		s.finishPairing(s.baseContext(context.Background()), conn, p)
	}()
	return info, nil
}

// handleIncomingPairing answers a device that asked to pair.
func (s *Supervisor) handleIncomingPairing(ctx context.Context, conn net.Conn, remote protocol.HelloMsg, first protocol.PairMsg) {
	if first.Step != protocol.PairCommit {
		return
	}
	p, err := s.reservePairing(true)
	if err != nil {
		_ = sendPair(conn, protocol.PairBusy, "")
		return
	}
	abandon := func() { s.releasePairing(p) }
	_ = conn.SetDeadline(time.Now().Add(DefaultControlTimeout))
	mine, err := newNonce()
	if err != nil {
		abandon()
		return
	}
	if err := sendPair(conn, protocol.PairNonce, mine); err != nil {
		abandon()
		return
	}
	theirs, err := readPair(conn, protocol.PairReveal)
	if err != nil || subtle.ConstantTimeCompare([]byte(commitment(theirs)), []byte(first.Value)) != 1 {
		s.cfg.Logger.Warn("pairing refused: the other device changed its number", "peer", remote.Name)
		abandon()
		return
	}
	s.showPairing(p, conn, remote, pairingCode(secure.PeerFingerprint(conn), s.cfg.Identity.Fingerprint(), theirs, mine))
	s.finishPairing(ctx, conn, p)
}

// AnswerPairing records whether the local user saw matching codes.
func (s *Supervisor) AnswerPairing(id string, match bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pairing == nil || s.pairing.info.ID != id || s.pairing.info.Code == "" {
		return ErrPairingNotFound
	}
	select {
	case s.pairing.answer <- match:
	default: // an answer is already on its way
	}
	return nil
}

func (s *Supervisor) reservePairing(incoming bool) (*pairing, error) {
	id, err := model.NewUUID()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pairing != nil {
		return nil, ErrPairingBusy
	}
	// Room for "yes" followed by a change of mind.
	s.pairing = &pairing{info: model.Pairing{ID: id, Incoming: incoming}, answer: make(chan bool, 2)}
	return s.pairing, nil
}

func (s *Supervisor) releasePairing(p *pairing) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pairing == p {
		s.pairing = nil
	}
}

func (s *Supervisor) showPairing(p *pairing, conn net.Conn, remote protocol.HelloMsg, code string) model.Pairing {
	return s.updatePairing(p, func(info *model.Pairing) {
		info.PeerID, info.PeerName = remote.PeerID, remote.Name
		info.Fingerprint = secure.PeerFingerprint(conn)
		info.Code, info.State = code, model.PairingCompare
		info.ExpiresAt = time.Now().UTC().Add(PairingTTL)
	})
}

func (s *Supervisor) updatePairing(p *pairing, fn func(*model.Pairing)) model.Pairing {
	s.mu.Lock()
	fn(&p.info)
	info := p.info
	s.mu.Unlock()
	if s.cfg.OnPairing != nil {
		s.cfg.OnPairing(info)
	}
	return info
}

// finishPairing waits for a yes from both people. Trust is stored only then.
func (s *Supervisor) finishPairing(ctx context.Context, conn net.Conn, p *pairing) {
	ctx, cancel := context.WithDeadline(ctx, p.info.ExpiresAt)
	defer cancel()
	_ = conn.SetDeadline(p.info.ExpiresAt.Add(time.Second))

	type heard struct {
		msg protocol.PairMsg
		err error
	}
	remote := make(chan heard, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			msg, err := readPairAny(conn)
			select {
			case remote <- heard{msg, err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	end := func(reason string) {
		s.releasePairing(p)
		s.updatePairing(p, func(info *model.Pairing) {
			if info.State, info.Reason = model.PairingFailed, reason; reason == "" {
				info.State = model.PairingPaired
			}
		})
	}
	var yesHere, yesThere bool
	for !yesHere || !yesThere {
		select {
		case match := <-p.answer:
			if !match {
				_ = sendPair(conn, protocol.PairCancel, "")
				end(model.PairingDeclined)
				return
			}
			if yesHere {
				continue
			}
			if err := sendPair(conn, protocol.PairConfirm, ""); err != nil {
				end(model.PairingLost)
				return
			}
			yesHere = true
			if !yesThere {
				s.updatePairing(p, func(info *model.Pairing) { info.State = model.PairingConfirmed })
			}
		case h := <-remote:
			switch {
			case h.err != nil:
				end(model.PairingLost)
				return
			case h.msg.Step == protocol.PairConfirm:
				yesThere = true
			default:
				end(model.PairingDeclined)
				return
			}
		case <-ctx.Done():
			_ = sendPair(conn, protocol.PairCancel, "")
			end(model.PairingExpired)
			return
		}
	}

	err := s.cfg.Trust.Put(model.TrustedDevice{
		Fingerprint: p.info.Fingerprint,
		Name:        p.info.PeerName,
		PeerID:      p.info.PeerID,
		AutoAccept:  true,
		PairedAt:    time.Now().UTC(),
	})
	if err != nil {
		s.cfg.Logger.Error("save paired device", "err", err)
		end(model.PairingNotSaved)
		return
	}
	end("")
}

// pairingCode orders its inputs by role, so both ends compute the same six digits.
func pairingCode(starterKey, answererKey, starterNonce, answererNonce string) string {
	h := sha256.New()
	fmt.Fprintf(h, "lanshare pairing code v1|%s|%s|%s|%s", starterKey, answererKey, starterNonce, answererNonce)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(h.Sum(nil))%1_000_000)
}

func commitment(nonce string) string {
	sum := sha256.Sum256([]byte("lanshare pairing commit v1|" + nonce))
	return hex.EncodeToString(sum[:])
}

func newNonce() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func sendPair(conn net.Conn, step protocol.PairStep, value string) error {
	return protocol.WriteJSONFrame(conn, protocol.MsgPair, protocol.PairMsg{Step: step, Value: value})
}

func readPairAny(conn net.Conn) (protocol.PairMsg, error) {
	frame, err := protocol.ReadFrame(conn)
	if err != nil {
		return protocol.PairMsg{}, err
	}
	if frame.Type != protocol.MsgPair {
		return protocol.PairMsg{}, fmt.Errorf("expected PAIR, got %s", frame.Type)
	}
	var msg protocol.PairMsg
	return msg, protocol.DecodeJSONPayload(frame, &msg)
}

func readPair(conn net.Conn, want protocol.PairStep) (string, error) {
	msg, err := readPairAny(conn)
	switch {
	case err != nil:
		return "", err
	case msg.Step == protocol.PairBusy:
		return "", ErrPairingBusy
	case msg.Step != want || len(msg.Value) != 64:
		return "", fmt.Errorf("unexpected pairing step %q", msg.Step)
	}
	return msg.Value, nil
}
