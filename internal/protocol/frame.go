package protocol

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	// FrameHeaderSize is 4 (magic) + 1 (version) + 1 (type) + 4 (length) bytes.
	FrameHeaderSize = 10

	// MaxControlPayloadSize caps non-chunk JSON frame payloads at 1 MiB.
	MaxControlPayloadSize = 1 << 20

	// MaxChunkPayloadSize caps CHUNK frame payloads (8-byte offset + data) at 1 MiB + 8 bytes.
	MaxChunkPayloadSize = (1 << 20) + 8

	// DefaultChunkSize is the default streaming file chunk size (64 KiB).
	DefaultChunkSize = 64 << 10
)

// FrameMagic identifies LANShare TCP frames on the wire.
var FrameMagic = [4]byte{'L', 'N', 'S', 'H'}

var (
	ErrInvalidMagic       = errors.New("invalid frame magic")
	ErrUnsupportedVersion = errors.New("unsupported protocol version")
	ErrInvalidMsgType     = errors.New("invalid message type")
	ErrFrameTooLarge      = errors.New("frame payload exceeds maximum size")
	ErrTruncatedFrame     = errors.New("truncated frame")
	ErrMalformedJSON      = errors.New("malformed json payload")
	ErrInvalidChunk       = errors.New("invalid chunk payload")
)

// MsgType identifies the wire message carried in a TCP frame.
type MsgType uint8

const (
	MsgHello      MsgType = 1
	MsgListReq    MsgType = 2
	MsgListResp   MsgType = 3
	MsgPullReq    MsgType = 4
	MsgPushOffer  MsgType = 5
	MsgAccept     MsgType = 6
	MsgReject     MsgType = 7
	MsgRedirect   MsgType = 8
	MsgTokenAuth  MsgType = 9
	MsgChunk      MsgType = 10
	MsgHashReport MsgType = 11
	MsgAck        MsgType = 12
	MsgErr        MsgType = 13
	MsgPair       MsgType = 14
)

var msgTypeNames = map[MsgType]string{
	MsgHello:      "HELLO",
	MsgListReq:    "LIST_REQ",
	MsgListResp:   "LIST_RESP",
	MsgPullReq:    "PULL_REQ",
	MsgPushOffer:  "PUSH_OFFER",
	MsgAccept:     "ACCEPT",
	MsgReject:     "REJECT",
	MsgRedirect:   "REDIRECT",
	MsgTokenAuth:  "TOKEN_AUTH",
	MsgChunk:      "CHUNK",
	MsgHashReport: "HASH_REPORT",
	MsgAck:        "ACK",
	MsgErr:        "ERR",
	MsgPair:       "PAIR",
}

// AllMsgTypes lists every valid TCP wire MsgType.
var AllMsgTypes = []MsgType{
	MsgHello,
	MsgListReq,
	MsgListResp,
	MsgPullReq,
	MsgPushOffer,
	MsgAccept,
	MsgReject,
	MsgRedirect,
	MsgTokenAuth,
	MsgChunk,
	MsgHashReport,
	MsgAck,
	MsgErr,
	MsgPair,
}

// Valid reports whether t is a recognized MsgType.
func (t MsgType) Valid() bool {
	_, ok := msgTypeNames[t]
	return ok
}

// String returns the canonical wire name for t.
func (t MsgType) String() string {
	if name, ok := msgTypeNames[t]; ok {
		return name
	}
	return fmt.Sprintf("UNKNOWN(%d)", uint8(t))
}

// MaxPayloadSize returns the maximum allowed payload byte length for t.
func (t MsgType) MaxPayloadSize() uint32 {
	if t == MsgChunk {
		return MaxChunkPayloadSize
	}
	return MaxControlPayloadSize
}

// Frame is a decoded binary envelope read from a TCP control or data stream.
type Frame struct {
	Version uint8
	Type    MsgType
	Payload []byte
}

// WriteFrame writes a length-prefixed binary frame to w.
func WriteFrame(w io.Writer, msgType MsgType, payload []byte) error {
	if !msgType.Valid() {
		return fmt.Errorf("%w: %d", ErrInvalidMsgType, uint8(msgType))
	}
	if uint64(len(payload)) > uint64(msgType.MaxPayloadSize()) {
		return fmt.Errorf("%w: %d bytes for %s", ErrFrameTooLarge, len(payload), msgType)
	}

	var hdr [FrameHeaderSize]byte
	copy(hdr[0:4], FrameMagic[:])
	hdr[4] = ProtocolVersion
	hdr[5] = uint8(msgType)
	binary.BigEndian.PutUint32(hdr[6:10], uint32(len(payload)))

	if err := writeAll(w, hdr[:]); err != nil {
		return fmt.Errorf("write frame header: %w", err)
	}
	if len(payload) > 0 {
		if err := writeAll(w, payload); err != nil {
			return fmt.Errorf("write frame payload: %w", err)
		}
	}
	return nil
}

// ReadFrame reads and validates a single binary frame from r.
// Returns io.EOF cleanly if r ends before any header byte is read, or
// ErrTruncatedFrame if r ends mid-header or mid-payload.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [FrameHeaderSize]byte
	n, err := io.ReadFull(r, hdr[:])
	if err != nil {
		if errors.Is(err, io.EOF) && n == 0 {
			return Frame{}, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return Frame{}, fmt.Errorf("%w: header (%d/%d bytes)", ErrTruncatedFrame, n, FrameHeaderSize)
		}
		return Frame{}, fmt.Errorf("read frame header: %w", err)
	}

	if !bytes.Equal(hdr[0:4], FrameMagic[:]) {
		return Frame{}, fmt.Errorf("%w: got %x", ErrInvalidMagic, hdr[0:4])
	}
	version := hdr[4]
	if version != ProtocolVersion {
		return Frame{}, fmt.Errorf("%w: got %d, want %d", ErrUnsupportedVersion, version, ProtocolVersion)
	}
	msgType := MsgType(hdr[5])
	if !msgType.Valid() {
		return Frame{}, fmt.Errorf("%w: %d", ErrInvalidMsgType, hdr[5])
	}
	length := binary.BigEndian.Uint32(hdr[6:10])
	if length > msgType.MaxPayloadSize() {
		return Frame{}, fmt.Errorf("%w: %d bytes for %s", ErrFrameTooLarge, length, msgType)
	}

	payload := make([]byte, length)
	if length > 0 {
		readN, err := io.ReadFull(r, payload)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
				return Frame{}, fmt.Errorf("%w: payload (%d/%d bytes)", ErrTruncatedFrame, readN, length)
			}
			return Frame{}, fmt.Errorf("read frame payload: %w", err)
		}
	}

	return Frame{
		Version: version,
		Type:    msgType,
		Payload: payload,
	}, nil
}

// WriteJSONFrame marshals v as JSON and writes it as a TCP frame of type msgType.
func WriteJSONFrame(w io.Writer, msgType MsgType, v any) error {
	if !msgType.Valid() {
		return fmt.Errorf("%w: %d", ErrInvalidMsgType, uint8(msgType))
	}
	if msgType == MsgChunk {
		return fmt.Errorf("use WriteChunkFrame for binary CHUNK frames")
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s payload: %w", msgType, err)
	}
	return WriteFrame(w, msgType, data)
}

// DecodeJSONPayload strictly decodes a JSON frame payload into dst.
func DecodeJSONPayload(frame Frame, dst any) error {
	if len(frame.Payload) == 0 {
		return fmt.Errorf("%w: empty payload for %s", ErrMalformedJSON, frame.Type)
	}
	dec := json.NewDecoder(bytes.NewReader(frame.Payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrMalformedJSON, frame.Type, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: trailing data in %s", ErrMalformedJSON, frame.Type)
	}
	return nil
}

// ChunkPayload represents the decoded binary contents of a CHUNK frame.
type ChunkPayload struct {
	Offset int64
	Data   []byte
}

// WriteChunkFrame encodes [8-byte BigEndian Offset][raw chunk bytes] into a CHUNK frame.
func WriteChunkFrame(w io.Writer, offset int64, data []byte) error {
	if offset < 0 {
		return fmt.Errorf("%w: negative offset %d", ErrInvalidChunk, offset)
	}
	buf := make([]byte, 8+len(data))
	binary.BigEndian.PutUint64(buf[0:8], uint64(offset))
	copy(buf[8:], data)
	return WriteFrame(w, MsgChunk, buf)
}

// DecodeChunkPayload decodes a CHUNK frame's binary payload into Offset + Data.
func DecodeChunkPayload(frame Frame) (ChunkPayload, error) {
	if frame.Type != MsgChunk {
		return ChunkPayload{}, fmt.Errorf("%w: expected CHUNK, got %s", ErrInvalidChunk, frame.Type)
	}
	if len(frame.Payload) < 8 {
		return ChunkPayload{}, fmt.Errorf("%w: payload shorter than 8-byte offset header (%d bytes)", ErrInvalidChunk, len(frame.Payload))
	}
	rawOffset := binary.BigEndian.Uint64(frame.Payload[0:8])
	if rawOffset > uint64(^uint64(0)>>1) {
		return ChunkPayload{}, fmt.Errorf("%w: offset overflows int64", ErrInvalidChunk)
	}
	return ChunkPayload{
		Offset: int64(rawOffset),
		Data:   frame.Payload[8:],
	}, nil
}

// GenerateToken returns a cryptographically random 32-byte hex one-time redirect token.
func GenerateToken() (string, error) {
	var b [32]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", fmt.Errorf("generate one-time token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
