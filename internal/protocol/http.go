package protocol

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"lanshare/internal/model"
)

// Local HTTP API routes served on --ui-addr (default 127.0.0.1:8080).
const (
	RouteState          = "/api/state"
	RoutePeers          = "/api/peers"
	RoutePeerFiles      = "/api/peers/{id}/files"
	RouteOffers         = "/api/offers"
	RouteOfferAccept    = "/api/offers/{id}/accept"
	RouteOfferReject    = "/api/offers/{id}/reject"
	RouteTransfersPull  = "/api/transfers/pull"
	RouteTransfersPush  = "/api/transfers/push"
	RouteTransferCancel = "/api/transfers/{id}/cancel"
	RouteHistory        = "/api/history"
	RouteEvents         = "/api/events"
	RouteNode           = "/api/node"
	RouteBatchCancel    = "/api/transfers/batch/{batch_id}/cancel"
	RouteHistoryOpen    = "/api/history/{transfer_id}/open"
	RouteHistoryReveal  = "/api/history/{transfer_id}/reveal"
	RouteShared         = "/api/shared"
	RouteSharedReveal   = "/api/shared/reveal"
)

// Multipart form field names for POST /api/transfers/push.
const (
	MultipartFieldFile     = "file"
	MultipartFieldPeerID   = "peer_id"
	MultipartFieldPeerAddr = "peer_addr"
	// MultipartFieldPath precedes a "file" part and gives its forward-slash
	// relative path, which browsers strip from multipart filenames.
	MultipartFieldPath = "path"
)

// BatchActionResponse is returned by POST /api/transfers/batch/{batch_id}/cancel.
type BatchActionResponse struct {
	BatchID string `json:"batch_id"`
	State   string `json:"state"`
}

// HistoryFileResponse is returned by the history open and reveal routes.
type HistoryFileResponse struct {
	TransferID string `json:"transfer_id"`
	Status     string `json:"status"`
}

// SharedResponse is returned by GET /api/shared and carried in SSE "shared" events.
type SharedResponse struct {
	Files []FileMeta `json:"files"`
}

// SharedAddResponse is returned by POST /api/shared.
type SharedAddResponse struct {
	Added []FileMeta `json:"added"`
}

// SharedDeleteRequest is the body of DELETE /api/shared.
type SharedDeleteRequest struct {
	RelPath string `json:"rel_path"`
}

// SharedDeleteResponse reports a removal; Permanent means no Recycle Bin copy.
type SharedDeleteResponse struct {
	RelPath   string `json:"rel_path"`
	Permanent bool   `json:"permanent"`
}

// StatusResponse acknowledges an action that returns no data.
type StatusResponse struct {
	Status string `json:"status"`
}

// SSEEventType identifies the Server-Sent Events emitted on GET /api/events.
type SSEEventType string

const (
	SSESnapshot     SSEEventType = "snapshot"
	SSEPeers        SSEEventType = "peers"
	SSEOffer        SSEEventType = "offer"
	SSEProgress     SSEEventType = "progress"
	SSETransferDone SSEEventType = "transfer_done"
	SSEHistory      SSEEventType = "history"
	SSENode         SSEEventType = "node"
	SSEShared       SSEEventType = "shared"
	SSEPairing      SSEEventType = "pairing"
	SSETrusted      SSEEventType = "trusted"
	SSEPhones       SSEEventType = "phones"
)

// AllSSEEventTypes lists every supported SSE event type.
var AllSSEEventTypes = []SSEEventType{
	SSESnapshot,
	SSEPeers,
	SSEOffer,
	SSEProgress,
	SSETransferDone,
	SSEHistory,
	SSENode,
	SSEShared,
	SSEPairing,
	SSETrusted,
	SSEPhones,
}

// Valid reports whether t is a known SSEEventType.
func (t SSEEventType) Valid() bool {
	switch t {
	case SSESnapshot, SSEPeers, SSEOffer, SSEProgress, SSETransferDone, SSEHistory, SSENode, SSEShared,
		SSEPairing, SSETrusted, SSEPhones:
		return true
	default:
		return false
	}
}

// StateResponse is returned by GET /api/state and carried in SSE "snapshot" events.
type StateResponse struct {
	PeerID        string                `json:"peer_id"`
	Name          string                `json:"name"`
	PID           int                   `json:"pid"`
	PPID          int                   `json:"ppid"`
	TCPPort       int                   `json:"tcp_port"`
	DiscoveryPort int                   `json:"discovery_port"`
	UIAddr        string                `json:"ui_addr"`
	Peers         []model.Peer          `json:"peers"`
	Offers        []model.IncomingOffer `json:"offers"`
	Transfers     []model.TransferJob   `json:"transfers"`
	History       []model.HistoryRecord `json:"history"`
	NameIsDefault bool                  `json:"name_is_default"`
	Ghost         bool                  `json:"ghost"`
	Trusted       []model.TrustedDevice `json:"trusted"`
	Pairing       *model.Pairing        `json:"pairing,omitempty"`
	Phones        model.PhoneState      `json:"phones"`
}

// PhoneAnswerRequest is the body of POST /api/phones/{id}.
type PhoneAnswerRequest struct {
	Allow bool `json:"allow"`
}

// PairRequest is the JSON request body for POST /api/pairings.
type PairRequest struct {
	PeerID string `json:"peer_id"`
}

// PairAnswerRequest is the JSON request body for POST /api/pairings/{id}.
type PairAnswerRequest struct {
	Match bool `json:"match"`
}

// TrustedUpdateRequest is the JSON request body for POST /api/trusted/{fingerprint}.
type TrustedUpdateRequest struct {
	AutoAccept *bool `json:"auto_accept"`
}

// TrustedResponse lists the paired devices; it is also carried in SSE "trusted" events.
type TrustedResponse struct {
	Devices []model.TrustedDevice `json:"devices"`
}

// NodeUpdateRequest is the JSON request body for POST /api/node. A nil field is left unchanged.
type NodeUpdateRequest struct {
	Name  *string `json:"name,omitempty"`
	Ghost *bool   `json:"ghost,omitempty"`
}

// NodeResponse is returned by POST /api/node and carried in SSE "node" events.
type NodeResponse struct {
	Name          string `json:"name"`
	NameIsDefault bool   `json:"name_is_default"`
	Ghost         bool   `json:"ghost"`
}

// PeersResponse is returned by GET /api/peers and carried in SSE "peers" events.
type PeersResponse struct {
	Peers []model.Peer `json:"peers"`
}

// AddPeerRequest is the JSON request body for POST /api/peers.
type AddPeerRequest struct {
	Addr string `json:"addr"`
	Name string `json:"name,omitempty"`
}

// PeerFilesResponse is returned by GET /api/peers/{id}/files.
type PeerFilesResponse struct {
	PeerID   string     `json:"peer_id"`
	PeerName string     `json:"peer_name"`
	Files    []FileMeta `json:"files"`
}

// OffersResponse is returned by GET /api/offers.
type OffersResponse struct {
	Offers []model.IncomingOffer `json:"offers"`
}

// OfferDecisionResponse is returned by POST /api/offers/{id}/accept and /reject.
type OfferDecisionResponse struct {
	TransferID string             `json:"transfer_id"`
	Status     model.OfferStatus  `json:"status"`
	Job        *model.TransferJob `json:"job,omitempty"`
}

// PullTransferRequest is the JSON request body for POST /api/transfers/pull.
type PullTransferRequest struct {
	PeerID   string `json:"peer_id,omitempty"`
	PeerAddr string `json:"peer_addr,omitempty"`
	RelPath  string `json:"rel_path"`
}

// TransferActionResponse is returned by POST /api/transfers/pull, /push, and /{id}/cancel.
type TransferActionResponse struct {
	TransferID string              `json:"transfer_id"`
	State      model.TransferState `json:"state"`
	Job        *model.TransferJob  `json:"job,omitempty"`
	model.BatchInfo
}

// HistoryResponse is returned by GET /api/history.
type HistoryResponse struct {
	Records []model.HistoryRecord `json:"records"`
}

// APIErrorResponse is a consistent JSON error envelope for HTTP API failures.
type APIErrorResponse struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// SSEEvent represents a single decoded Server-Sent Event.
type SSEEvent struct {
	Event SSEEventType    `json:"event"`
	ID    string          `json:"id,omitempty"`
	Data  json.RawMessage `json:"data"`
}

// FormatSSE writes an SSE event frame ("event:", optional "id:", "data:", blank line) to w.
func FormatSSE(w io.Writer, eventType SSEEventType, id string, payload any) error {
	if !eventType.Valid() {
		return fmt.Errorf("invalid sse event type: %q", eventType)
	}
	if strings.ContainsAny(id, "\r\n") {
		return errors.New("sse id must not contain newlines")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal sse %s payload: %w", eventType, err)
	}
	var b strings.Builder
	b.WriteString("event: ")
	b.WriteString(string(eventType))
	b.WriteByte('\n')
	if id != "" {
		b.WriteString("id: ")
		b.WriteString(id)
		b.WriteByte('\n')
	}
	b.WriteString("data: ")
	b.Write(data)
	b.WriteString("\n\n")
	return writeAll(w, []byte(b.String()))
}

// ParseSSE parses a single formatted SSE event block into an SSEEvent.
func ParseSSE(raw string) (SSEEvent, error) {
	var ev SSEEvent
	var dataLines []string

	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		field, val, ok := strings.Cut(line, ":")
		if !ok {
			return SSEEvent{}, fmt.Errorf("malformed sse line: %q", line)
		}
		val = strings.TrimPrefix(val, " ")
		switch field {
		case "event":
			ev.Event = SSEEventType(val)
		case "id":
			ev.ID = val
		case "data":
			dataLines = append(dataLines, val)
		}
	}
	if err := sc.Err(); err != nil {
		return SSEEvent{}, err
	}
	if !ev.Event.Valid() {
		return SSEEvent{}, fmt.Errorf("invalid sse event type: %q", ev.Event)
	}
	if len(dataLines) == 0 {
		return SSEEvent{}, errors.New("sse event missing data line")
	}
	joined := strings.Join(dataLines, "\n")
	if !json.Valid([]byte(joined)) {
		return SSEEvent{}, fmt.Errorf("%w: sse data is not valid json", ErrMalformedJSON)
	}
	ev.Data = json.RawMessage(joined)
	return ev, nil
}
