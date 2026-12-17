package transfer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/storage"
)

const (
	// DefaultControlTimeout bounds HELLO and LIST_REQ/LIST_RESP exchanges.
	DefaultControlTimeout = 10 * time.Second
)

// ExchangeHello performs a bidirectional HELLO handshake (PeerID, Name, TCPPort, Version).
// Writing runs concurrently with reading so it works safely over both TCP sockets and
// synchronous unbuffered net.Pipe connections.
func ExchangeHello(ctx context.Context, conn net.Conn, local protocol.HelloMsg) (protocol.HelloMsg, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil {
		return protocol.HelloMsg{}, errors.New("nil connection")
	}
	if local.Version == 0 {
		local.Version = protocol.ProtocolVersion
	}
	if err := validateHello(local); err != nil {
		return protocol.HelloMsg{}, fmt.Errorf("invalid local HELLO: %w", err)
	}

	stopCancel := watchContextDeadline(ctx, conn)
	defer stopCancel()

	writeErrCh := make(chan error, 1)
	go func() {
		if err := setWriteDeadline(ctx, conn, DefaultControlTimeout); err != nil {
			writeErrCh <- err
			return
		}
		writeErrCh <- protocol.WriteJSONFrame(conn, protocol.MsgHello, local)
	}()

	if err := setReadDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		<-writeErrCh
		return protocol.HelloMsg{}, err
	}
	frame, readErr := protocol.ReadFrame(conn)
	writeErr := <-writeErrCh
	_ = conn.SetDeadline(time.Time{})

	if writeErr != nil {
		return protocol.HelloMsg{}, fmt.Errorf("write HELLO: %w", writeErr)
	}
	if readErr != nil {
		return protocol.HelloMsg{}, fmt.Errorf("read HELLO: %w", readErr)
	}
	if frame.Type == protocol.MsgErr {
		var errMsg protocol.ErrMsg
		if err := protocol.DecodeJSONPayload(frame, &errMsg); err == nil {
			return protocol.HelloMsg{}, fmt.Errorf("peer rejected HELLO [%s]: %s", errMsg.Code, errMsg.Message)
		}
	}
	if frame.Type != protocol.MsgHello {
		return protocol.HelloMsg{}, fmt.Errorf("%w: expected HELLO, got %s", ErrUnexpectedFrame, frame.Type)
	}

	var remote protocol.HelloMsg
	if err := protocol.DecodeJSONPayload(frame, &remote); err != nil {
		return protocol.HelloMsg{}, err
	}
	if err := validateHello(remote); err != nil {
		return protocol.HelloMsg{}, fmt.Errorf("invalid remote HELLO: %w", err)
	}
	return remote, nil
}

// RequestFileList sends LIST_REQ over conn, decodes LIST_RESP, and validates all returned
// file paths through internal/security.SanitizeListing (relative forward-slash paths only).
func RequestFileList(ctx context.Context, conn net.Conn) (protocol.ListRespMsg, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil {
		return protocol.ListRespMsg{}, errors.New("nil connection")
	}

	stopCancel := watchContextDeadline(ctx, conn)
	defer stopCancel()

	if err := setWriteDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return protocol.ListRespMsg{}, err
	}
	if err := protocol.WriteJSONFrame(conn, protocol.MsgListReq, protocol.ListReqMsg{}); err != nil {
		return protocol.ListRespMsg{}, fmt.Errorf("write LIST_REQ: %w", err)
	}

	if err := setReadDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return protocol.ListRespMsg{}, err
	}
	frame, err := protocol.ReadFrame(conn)
	_ = conn.SetDeadline(time.Time{})
	if err != nil {
		return protocol.ListRespMsg{}, fmt.Errorf("read LIST_RESP: %w", err)
	}

	switch frame.Type {
	case protocol.MsgListResp:
		var resp protocol.ListRespMsg
		if err := protocol.DecodeJSONPayload(frame, &resp); err != nil {
			return protocol.ListRespMsg{}, err
		}
		sanitized, err := security.SanitizeListing(resp.Files)
		if err != nil {
			return protocol.ListRespMsg{}, fmt.Errorf("unsafe remote file listing: %w", err)
		}
		resp.Files = sanitized
		return resp, nil
	case protocol.MsgErr:
		var errMsg protocol.ErrMsg
		if err := protocol.DecodeJSONPayload(frame, &errMsg); err != nil {
			return protocol.ListRespMsg{}, err
		}
		return protocol.ListRespMsg{}, fmt.Errorf("remote LIST_REQ failed [%s]: %s", errMsg.Code, errMsg.Message)
	default:
		return protocol.ListRespMsg{}, fmt.Errorf("%w: expected LIST_RESP, got %s", ErrUnexpectedFrame, frame.Type)
	}
}

// ServeListResponse indexes sharedRoot via SharedIndexer (relative paths validated via
// internal/security) and sends LIST_RESP over conn.
func ServeListResponse(ctx context.Context, conn net.Conn, peerID, peerName string, indexer *storage.SharedIndexer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if conn == nil {
		return errors.New("nil connection")
	}
	if indexer == nil {
		return errors.New("nil shared indexer")
	}

	stopCancel := watchContextDeadline(ctx, conn)
	defer stopCancel()

	files, err := indexer.List()
	if err != nil {
		_ = setWriteDeadline(ctx, conn, DefaultControlTimeout)
		_ = protocol.WriteJSONFrame(conn, protocol.MsgErr, protocol.ErrMsg{
			Code:    "LIST_FAILED",
			Message: err.Error(),
		})
		return err
	}
	sanitized, err := security.SanitizeListing(files)
	if err != nil {
		return err
	}

	if err := setWriteDeadline(ctx, conn, DefaultControlTimeout); err != nil {
		return err
	}
	err = protocol.WriteJSONFrame(conn, protocol.MsgListResp, protocol.ListRespMsg{
		PeerID:   peerID,
		PeerName: peerName,
		Files:    sanitized,
	})
	_ = conn.SetDeadline(time.Time{})
	return err
}

func validateHello(m protocol.HelloMsg) error {
	if strings.TrimSpace(m.PeerID) == "" {
		return errors.New("peer_id must not be empty")
	}
	if strings.TrimSpace(m.Name) == "" {
		return errors.New("name must not be empty")
	}
	if m.TCPPort < 1 || m.TCPPort > 65535 {
		return fmt.Errorf("tcp_port %d out of range [1,65535]", m.TCPPort)
	}
	if m.Version != protocol.ProtocolVersion {
		return fmt.Errorf("%w: %d", protocol.ErrUnsupportedVersion, m.Version)
	}
	return nil
}
