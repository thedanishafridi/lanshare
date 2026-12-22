package transfer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
)

var (
	// ErrOfferExpired indicates an incoming PUSH_OFFER timed out before a human decision.
	ErrOfferExpired = errors.New("push offer expired")
	// ErrControlDisconnected indicates the peer closed the control connection while awaiting offer decision.
	ErrControlDisconnected = errors.New("control connection closed while waiting for offer decision")
)

// OfferDecision represents the outcome of a PUSH_OFFER negotiation.
type OfferDecision struct {
	Accepted bool
	Offset   int64
	// BatchToken is returned with the first acceptance of a multi-file send.
	BatchToken string
	Reason     string
}

// OfferRegistrar registers a pending IncomingOffer and returns:
//   - decisionCh: receives a single OfferDecision when the user accepts or rejects
//   - cleanup: idempotent callback invoked if TTL expires or control connection drops
type OfferRegistrar func(offer model.IncomingOffer) (decisionCh <-chan OfferDecision, cleanup func(), err error)

// SendPushOffer sends PUSH_OFFER to a remote peer and waits for ACCEPT (with receiver Offset)
// or REJECT (with Reason) within waitTimeout.
func SendPushOffer(
	ctx context.Context,
	conn net.Conn,
	offer protocol.PushOfferMsg,
	waitTimeout time.Duration,
) (OfferDecision, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil {
		return OfferDecision{}, errors.New("nil connection")
	}
	if strings.TrimSpace(offer.TransferID) == "" {
		return OfferDecision{}, errors.New("offer transfer_id must not be empty")
	}
	if err := offer.File.Validate(); err != nil {
		return OfferDecision{}, err
	}
	if waitTimeout <= 0 {
		waitTimeout = model.DefaultOfferTTL + 5*time.Second
	}

	stopCancel := watchContextDeadline(ctx, conn)
	defer stopCancel()

	if err := setWriteDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return OfferDecision{}, err
	}
	if err := protocol.WriteJSONFrame(conn, protocol.MsgPushOffer, offer); err != nil {
		return OfferDecision{}, fmt.Errorf("write PUSH_OFFER: %w", err)
	}

	if err := setReadDeadline(ctx, conn, waitTimeout); err != nil {
		return OfferDecision{}, err
	}
	frame, err := protocol.ReadFrame(conn)
	_ = conn.SetDeadline(time.Time{})
	if err != nil {
		return OfferDecision{}, fmt.Errorf("read offer decision: %w", err)
	}

	switch frame.Type {
	case protocol.MsgAccept:
		var acc protocol.AcceptMsg
		if err := protocol.DecodeJSONPayload(frame, &acc); err != nil {
			return OfferDecision{}, err
		}
		if acc.TransferID != offer.TransferID {
			return OfferDecision{}, fmt.Errorf("ACCEPT transfer_id %q != %q", acc.TransferID, offer.TransferID)
		}
		if acc.Offset < 0 || acc.Offset > offer.File.Size {
			return OfferDecision{}, fmt.Errorf("ACCEPT offset %d out of range [0,%d]", acc.Offset, offer.File.Size)
		}
		return OfferDecision{Accepted: true, Offset: acc.Offset, BatchToken: acc.BatchToken}, nil

	case protocol.MsgReject:
		var rej protocol.RejectMsg
		if err := protocol.DecodeJSONPayload(frame, &rej); err != nil {
			return OfferDecision{}, err
		}
		return OfferDecision{Accepted: false, Reason: rej.Reason}, nil

	case protocol.MsgErr:
		var errMsg protocol.ErrMsg
		if err := protocol.DecodeJSONPayload(frame, &errMsg); err != nil {
			return OfferDecision{}, err
		}
		return OfferDecision{}, fmt.Errorf("remote PUSH_OFFER error [%s]: %s", errMsg.Code, errMsg.Message)

	default:
		return OfferDecision{}, fmt.Errorf("%w: expected ACCEPT/REJECT, got %s", ErrUnexpectedFrame, frame.Type)
	}
}

// HandlePushOffer validates an incoming PUSH_OFFER, registers it via register with ttl,
// monitors the control connection for premature disconnect while waiting for human approval,
// enforces the TTL timer, and sends ACCEPT{Offset} or REJECT{Reason} back to the sender.
func HandlePushOffer(
	ctx context.Context,
	conn net.Conn,
	offerMsg protocol.PushOfferMsg,
	ttl time.Duration,
	register OfferRegistrar,
) (OfferDecision, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil {
		return OfferDecision{}, errors.New("nil connection")
	}
	if register == nil {
		return OfferDecision{}, errors.New("offer registrar must not be nil")
	}
	if strings.TrimSpace(offerMsg.TransferID) == "" {
		return OfferDecision{}, errors.New("push offer transfer_id must not be empty")
	}
	if err := offerMsg.File.Validate(); err != nil {
		_ = writeReject(ctx, conn, offerMsg.TransferID, "INVALID_FILE_META")
		return OfferDecision{Accepted: false, Reason: "INVALID_FILE_META"}, err
	}
	if err := security.ValidateFileSize(offerMsg.File.Size, security.DefaultMaxFileSize); err != nil {
		_ = writeReject(ctx, conn, offerMsg.TransferID, "FILE_TOO_LARGE")
		return OfferDecision{Accepted: false, Reason: "FILE_TOO_LARGE"}, err
	}
	if ttl <= 0 {
		if offerMsg.TTLSeconds > 0 {
			ttl = time.Duration(offerMsg.TTLSeconds) * time.Second
		} else {
			ttl = model.DefaultOfferTTL
		}
	}

	remoteAddr := ""
	if conn.RemoteAddr() != nil {
		remoteAddr = conn.RemoteAddr().String()
	}
	incoming, err := model.NewIncomingOffer(
		offerMsg.TransferID,
		offerMsg.SenderID,
		offerMsg.SenderName,
		remoteAddr,
		offerMsg.File.Name,
		offerMsg.File.Size,
		time.Now().UTC(),
		ttl,
	)
	if err != nil {
		return OfferDecision{}, err
	}
	incoming.SHA256 = offerMsg.File.SHA256

	decisionCh, cleanup, err := register(incoming)
	if err != nil {
		_ = writeReject(ctx, conn, offerMsg.TransferID, "OFFER_REJECTED")
		return OfferDecision{Accepted: false, Reason: "OFFER_REJECTED"}, err
	}
	if cleanup == nil {
		cleanup = func() {}
	}

	// Monitor control connection for premature peer close while awaiting human decision.
	stopMonitor := make(chan struct{})
	connDropped := make(chan error, 1)
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		var b [1]byte
		for {
			select {
			case <-stopMonitor:
				return
			default:
			}
			_ = conn.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
			n, rErr := conn.Read(b[:])
			if rErr != nil {
				var netErr net.Error
				if errors.As(rErr, &netErr) && netErr.Timeout() {
					continue
				}
				connDropped <- rErr
				return
			}
			if n > 0 {
				// Unexpected extra bytes while awaiting decision; treat as protocol drop.
				connDropped <- fmt.Errorf("%w: unexpected data while waiting for offer decision", ErrUnexpectedFrame)
				return
			}
		}
	}()

	stopAndJoinMonitor := func() {
		close(stopMonitor)
		_ = conn.SetReadDeadline(time.Now())
		<-monitorDone
		_ = conn.SetReadDeadline(time.Time{})
	}

	timer := time.NewTimer(ttl)
	defer timer.Stop()

	select {
	case dec, ok := <-decisionCh:
		stopAndJoinMonitor()
		if !ok {
			cleanup()
			_ = writeReject(ctx, conn, offerMsg.TransferID, "CANCELLED")
			return OfferDecision{Accepted: false, Reason: "CANCELLED"}, nil
		}
		if dec.Accepted {
			if err := writeAccept(ctx, conn, offerMsg.TransferID, dec.Offset, dec.BatchToken); err != nil {
				return OfferDecision{}, err
			}
			return dec, nil
		}
		reason := dec.Reason
		if reason == "" {
			reason = "USER_REJECTED"
		}
		dec.Reason = reason
		if err := writeReject(ctx, conn, offerMsg.TransferID, reason); err != nil {
			return OfferDecision{}, err
		}
		return dec, nil

	case <-timer.C:
		stopAndJoinMonitor()
		cleanup()
		_ = writeReject(ctx, conn, offerMsg.TransferID, "EXPIRED")
		return OfferDecision{Accepted: false, Reason: "EXPIRED"}, ErrOfferExpired

	case dropErr := <-connDropped:
		close(stopMonitor)
		<-monitorDone
		cleanup()
		return OfferDecision{Accepted: false, Reason: "CONTROL_DISCONNECTED"}, fmt.Errorf("%w: %v", ErrControlDisconnected, dropErr)

	case <-ctx.Done():
		stopAndJoinMonitor()
		cleanup()
		_ = writeReject(ctx, conn, offerMsg.TransferID, "CANCELLED")
		return OfferDecision{Accepted: false, Reason: "CANCELLED"}, ctx.Err()
	}
}

func writeAccept(ctx context.Context, conn net.Conn, transferID string, offset int64, batchToken string) error {
	if err := setWriteDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return err
	}
	err := protocol.WriteJSONFrame(conn, protocol.MsgAccept, protocol.AcceptMsg{
		TransferID: transferID,
		Offset:     offset,
		BatchToken: batchToken,
	})
	_ = conn.SetWriteDeadline(time.Time{})
	return err
}

func writeReject(ctx context.Context, conn net.Conn, transferID, reason string) error {
	if err := setWriteDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return err
	}
	err := protocol.WriteJSONFrame(conn, protocol.MsgReject, protocol.RejectMsg{
		TransferID: transferID,
		Reason:     reason,
	})
	_ = conn.SetWriteDeadline(time.Time{})
	return err
}
