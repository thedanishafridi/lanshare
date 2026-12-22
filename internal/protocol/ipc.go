package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// IPCCommandType identifies a parent-to-worker command sent over stdin.
type IPCCommandType string

const (
	IPCCommandRun    IPCCommandType = "run"
	IPCCommandCancel IPCCommandType = "cancel"
)

// WorkerRole defines whether the child worker listens on :0 or dials a redirected peer.
type WorkerRole string

const (
	WorkerRoleListen WorkerRole = "listen"
	WorkerRoleDial   WorkerRole = "dial"
)

// Valid reports whether r is a valid WorkerRole.
func (r WorkerRole) Valid() bool {
	return r == WorkerRoleListen || r == WorkerRoleDial
}

// WorkerDirection defines whether the child worker sends or receives file data.
type WorkerDirection string

const (
	WorkerDirSend    WorkerDirection = "send"
	WorkerDirReceive WorkerDirection = "receive"
)

// Valid reports whether d is a valid WorkerDirection.
func (d WorkerDirection) Valid() bool {
	return d == WorkerDirSend || d == WorkerDirReceive
}

// ParentCommand is a single JSON line sent from parent to child worker over stdin.
type ParentCommand struct {
	Type             IPCCommandType  `json:"type"`
	Role             WorkerRole      `json:"role,omitempty"`
	Direction        WorkerDirection `json:"direction,omitempty"`
	TransferID       string          `json:"transfer_id"`
	Offset           int64           `json:"offset"`
	PeerAddr         string          `json:"peer_addr,omitempty"`
	Token            string          `json:"token,omitempty"`
	FileRelPath      string          `json:"file_rel_path,omitempty"`
	Size             int64           `json:"size,omitempty"`
	ModTimeUnix      int64           `json:"mod_time_unix,omitempty"`
	ExpectedSHA256   string          `json:"expected_sha256,omitempty"`
	DataDir          string          `json:"data_dir,omitempty"`
	ConnectTimeoutMS int             `json:"connect_timeout_ms,omitempty"`
	ChunkSize        int             `json:"chunk_size,omitempty"`
	// DestRelPath places a received file in a subfolder of downloads (batch sends).
	DestRelPath string `json:"dest_rel_path,omitempty"`
	// Identity is this device's private key. It travels only on the worker's stdin pipe.
	Identity string `json:"identity,omitempty"`
	// PeerFingerprint is the only device the data connection may be with.
	PeerFingerprint string `json:"peer_fingerprint,omitempty"`
}

// Validate checks required fields for ParentCommand based on Type.
func (c ParentCommand) Validate() error {
	if strings.TrimSpace(c.TransferID) == "" {
		return errors.New("ipc command transfer_id must not be empty")
	}
	switch c.Type {
	case IPCCommandRun:
		if !c.Role.Valid() {
			return fmt.Errorf("invalid worker role: %q", c.Role)
		}
		if !c.Direction.Valid() {
			return fmt.Errorf("invalid worker direction: %q", c.Direction)
		}
		if c.Offset < 0 {
			return fmt.Errorf("offset cannot be negative: %d", c.Offset)
		}
		if c.Size < 0 {
			return fmt.Errorf("size cannot be negative: %d", c.Size)
		}
		if strings.TrimSpace(c.Token) == "" {
			return errors.New("run command token must not be empty")
		}
		if strings.TrimSpace(c.PeerAddr) == "" {
			return errors.New("run command peer_addr must not be empty")
		}
		if strings.TrimSpace(c.FileRelPath) == "" {
			return errors.New("run command file_rel_path must not be empty")
		}
		return nil
	case IPCCommandCancel:
		return nil
	default:
		return fmt.Errorf("invalid parent ipc command type: %q", c.Type)
	}
}

// WorkerEventType identifies a child-to-parent event sent over stdout.
type WorkerEventType string

const (
	IPCEventListening WorkerEventType = "listening"
	IPCEventProgress  WorkerEventType = "progress"
	IPCEventCompleted WorkerEventType = "completed"
	IPCEventFailed    WorkerEventType = "failed"
)

// WorkerEvent is a single JSON line emitted from child worker to parent over stdout.
type WorkerEvent struct {
	Type       WorkerEventType `json:"type"`
	TransferID string          `json:"transfer_id"`
	WorkerPID  int             `json:"worker_pid,omitempty"`
	Port       int             `json:"port,omitempty"`
	BytesDone  int64           `json:"bytes_done,omitempty"`
	TotalBytes int64           `json:"total_bytes,omitempty"`
	SpeedBPS   float64         `json:"speed_bps,omitempty"`
	ETASeconds float64         `json:"eta_seconds,omitempty"`
	SHA256     string          `json:"sha256,omitempty"`
	Error      string          `json:"error,omitempty"`
	// FinalRelPath is where a receive worker committed the file, relative to downloads.
	FinalRelPath string `json:"final_rel_path,omitempty"`
}

// Validate checks required fields for WorkerEvent based on Type.
func (e WorkerEvent) Validate() error {
	if strings.TrimSpace(e.TransferID) == "" {
		return errors.New("worker event transfer_id must not be empty")
	}
	switch e.Type {
	case IPCEventListening:
		if e.Port < 1 || e.Port > 65535 {
			return fmt.Errorf("listening event port %d out of range [1,65535]", e.Port)
		}
		return nil
	case IPCEventProgress:
		if e.WorkerPID <= 0 {
			return fmt.Errorf("progress event worker_pid must be positive, got %d", e.WorkerPID)
		}
		if e.BytesDone < 0 || e.TotalBytes < 0 {
			return fmt.Errorf("progress bytes cannot be negative: done=%d total=%d", e.BytesDone, e.TotalBytes)
		}
		return nil
	case IPCEventCompleted:
		if strings.TrimSpace(e.SHA256) == "" {
			return errors.New("completed event sha256 must not be empty")
		}
		return nil
	case IPCEventFailed:
		if strings.TrimSpace(e.Error) == "" {
			return errors.New("failed event error must not be empty")
		}
		return nil
	default:
		return fmt.Errorf("invalid worker event type: %q", e.Type)
	}
}

// WriteParentCommand validates and writes a ParentCommand as a single NDJSON line.
func WriteParentCommand(w io.Writer, cmd ParentCommand) error {
	if err := cmd.Validate(); err != nil {
		return err
	}
	return writeNDJSON(w, cmd)
}

// DecodeParentCommand strictly decodes and validates a single NDJSON line into ParentCommand.
func DecodeParentCommand(line []byte) (ParentCommand, error) {
	var cmd ParentCommand
	if err := decodeStrictJSONLine(line, &cmd); err != nil {
		return ParentCommand{}, err
	}
	if err := cmd.Validate(); err != nil {
		return ParentCommand{}, err
	}
	return cmd, nil
}

// WriteWorkerEvent validates and writes a WorkerEvent as a single NDJSON line.
func WriteWorkerEvent(w io.Writer, ev WorkerEvent) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	return writeNDJSON(w, ev)
}

// DecodeWorkerEvent strictly decodes and validates a single NDJSON line into WorkerEvent.
func DecodeWorkerEvent(line []byte) (WorkerEvent, error) {
	var ev WorkerEvent
	if err := decodeStrictJSONLine(line, &ev); err != nil {
		return WorkerEvent{}, err
	}
	if err := ev.Validate(); err != nil {
		return WorkerEvent{}, err
	}
	return ev, nil
}

func writeNDJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal ndjson: %w", err)
	}
	data = append(data, '\n')
	return writeAll(w, data)
}

func decodeStrictJSONLine(line []byte, dst any) error {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return fmt.Errorf("%w: empty json line", ErrMalformedJSON)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedJSON, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: trailing data in json line", ErrMalformedJSON)
	}
	return nil
}
