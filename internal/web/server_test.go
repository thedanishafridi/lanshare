package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/progress"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/transfer"
)

type fakeBackend struct {
	mu        sync.Mutex
	outboxDir string
	broker    *progress.Broker
	peers     []model.Peer
	offers    []model.IncomingOffer
	transfers []model.TransferJob
	history   []model.HistoryRecord
	files     []protocol.FileMeta

	lastPullReq  string
	lastPushFile string
	pushErr      error
	cancelledID  string
	nodeUpdates  int

	sharedDir   string
	batchFiles  []transfer.BatchSource
	actionErr   error
	actionCalls []string
}

func (f *fakeBackend) action(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actionCalls = append(f.actionCalls, call)
	return f.actionErr
}

func (f *fakeBackend) StartPushBatch(_ context.Context, _, _ string, files []transfer.BatchSource) (model.TransferJob, model.BatchInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batchFiles = files
	info := model.BatchInfo{BatchID: "batch-1", BatchCount: len(files), BatchName: "trip"}
	return model.TransferJob{TransferID: "batch-push-1", State: model.StateQueued, BatchInfo: info}, info, f.pushErr
}

func (f *fakeBackend) CancelBatch(id string) error { return f.action("cancel " + id) }
func (f *fakeBackend) OpenReceived(_ context.Context, id string) error {
	return f.action("open " + id)
}
func (f *fakeBackend) RevealReceived(_ context.Context, id string) error {
	return f.action("reveal " + id)
}
func (f *fakeBackend) SharedDir() string { return f.sharedDir }
func (f *fakeBackend) ListShared() ([]protocol.FileMeta, error) {
	return security.ListSharedFiles(f.sharedDir)
}
func (f *fakeBackend) DeleteShared(rel string) (bool, error) { return true, f.action("delete " + rel) }
func (f *fakeBackend) RevealShared() error                   { return f.action("reveal-shared") }

func (f *fakeBackend) StartPairing(_ context.Context, id string) (model.Pairing, error) {
	return model.Pairing{ID: "pair-1", Code: "012345", State: model.PairingCompare}, f.action("pair " + id)
}
func (f *fakeBackend) AnswerPairing(id string, match bool) error {
	return f.action(fmt.Sprintf("answer %s %v", id, match))
}
func (f *fakeBackend) SetAutoAccept(fp string, on bool) error {
	return f.action(fmt.Sprintf("auto %s %v", fp, on))
}
func (f *fakeBackend) RemoveTrusted(fp string) error { return f.action("untrust " + fp) }

func (f *fakeBackend) InvitePhone() (model.PhoneState, error) {
	return model.PhoneState{Phones: []model.Phone{}}, f.action("invite")
}
func (f *fakeBackend) EndPhoneInvite() { _ = f.action("end invite") }
func (f *fakeBackend) AnswerPhone(id string, allow bool) error {
	return f.action(fmt.Sprintf("phone %s %t", id, allow))
}
func (f *fakeBackend) DisconnectPhone(id string) error { return f.action("disconnect " + id) }

func (f *fakeBackend) UpdateNode(name *string, ghost *bool) (protocol.NodeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := protocol.NodeResponse{Name: "Alice"}
	if name != nil {
		valid, err := config.ValidateName(*name)
		if err != nil {
			return protocol.NodeResponse{}, err
		}
		resp.Name = valid
	}
	if ghost != nil {
		resp.Ghost = *ghost
	}
	f.nodeUpdates++
	return resp, nil
}

func newFakeBackend(t *testing.T) *fakeBackend {
	t.Helper()
	outbox := filepath.Join(t.TempDir(), "outbox")
	if err := os.MkdirAll(outbox, 0o755); err != nil {
		t.Fatalf("mkdir outbox: %v", err)
	}
	return &fakeBackend{
		outboxDir: outbox,
		sharedDir: t.TempDir(),
		broker:    progress.NewBroker(progress.Config{}),
		peers: []model.Peer{
			{ID: "peer-1", Name: "Bob", IP: "127.0.0.1", Port: 9100},
		},
		offers: []model.IncomingOffer{
			{
				TransferID: "offer-1",
				SenderID:   "peer-1",
				SenderName: "Bob",
				FileName:   "deck.pdf",
				FileSize:   4096,
				ExpiresAt:  time.Now().UTC().Add(time.Minute),
				Status:     model.OfferPending,
			},
		},
		files: []protocol.FileMeta{
			{Name: "readme.txt", RelPath: "docs/readme.txt", Size: 128, ModTimeUnix: 1765990000},
		},
		history: []model.HistoryRecord{
			{TransferID: "hist-1", FileName: "done.bin", FileSize: 512, State: model.StateCompleted, Verified: true, WorkerPID: 4321},
		},
	}
}

func (f *fakeBackend) StateSnapshot(ctx context.Context) protocol.StateResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	return protocol.StateResponse{
		PeerID:        "self-peer",
		Name:          "Alice",
		PID:           os.Getpid(),
		PPID:          os.Getppid(),
		TCPPort:       9000,
		DiscoveryPort: 9999,
		UIAddr:        "127.0.0.1:8080",
		Peers:         append([]model.Peer(nil), f.peers...),
		Offers:        append([]model.IncomingOffer(nil), f.offers...),
		Transfers:     append([]model.TransferJob(nil), f.transfers...),
		History:       append([]model.HistoryRecord(nil), f.history...),
	}
}

func (f *fakeBackend) PeersSnapshot() []model.Peer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Peer(nil), f.peers...)
}

func (f *fakeBackend) AddManualPeer(addr, name string) (model.Peer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := model.Peer{ID: "manual-" + addr, Name: name, IP: "192.168.1.50", Port: 9000, Manual: true}
	f.peers = append(f.peers, p)
	return p, nil
}

func (f *fakeBackend) ListPeerFiles(ctx context.Context, peerID string) (protocol.PeerFilesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return protocol.PeerFilesResponse{PeerID: peerID, PeerName: "Bob", Files: f.files}, nil
}

func (f *fakeBackend) OffersSnapshot() []model.IncomingOffer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.IncomingOffer(nil), f.offers...)
}

func (f *fakeBackend) AcceptOffer(ctx context.Context, transferID string) (model.IncomingOffer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.offers {
		if o.TransferID == transferID {
			o.Status = model.OfferAccepted
			return o, nil
		}
	}
	return model.IncomingOffer{}, errors.New("not found")
}

func (f *fakeBackend) RejectOffer(transferID, reason string) (model.IncomingOffer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.offers {
		if o.TransferID == transferID {
			o.Status = model.OfferRejected
			return o, nil
		}
	}
	return model.IncomingOffer{}, errors.New("not found")
}

func (f *fakeBackend) StartPull(ctx context.Context, peerID, peerAddr, relPath string) (model.TransferJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastPullReq = relPath
	job := model.TransferJob{
		TransferID: "pull-1",
		Direction:  model.DirectionRecv,
		Kind:       model.KindPull,
		FileName:   filepath.Base(relPath),
		State:      model.StateHandshaking,
		WorkerPID:  5555,
	}
	f.transfers = append(f.transfers, job)
	return job, nil
}

func (f *fakeBackend) StartPush(ctx context.Context, peerID, peerAddr, stagedRelPath string) (model.TransferJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastPushFile = stagedRelPath
	if f.pushErr != nil {
		return model.TransferJob{}, f.pushErr
	}
	job := model.TransferJob{
		TransferID: "push-1",
		Direction:  model.DirectionSend,
		Kind:       model.KindPush,
		FileName:   stagedRelPath,
		State:      model.StateAwaitingAccept,
		WorkerPID:  5556,
	}
	f.transfers = append(f.transfers, job)
	return job, nil
}

func (f *fakeBackend) CancelTransfer(transferID string) (model.TransferJob, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelledID = transferID
	return model.TransferJob{TransferID: transferID, State: model.StateCancelled}, true
}

func (f *fakeBackend) ListHistory(ctx context.Context) ([]model.HistoryRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.HistoryRecord(nil), f.history...), nil
}

func (f *fakeBackend) Broker() *progress.Broker { return f.broker }
func (f *fakeBackend) OutboxDir() string        { return f.outboxDir }

func TestWebStaticAssetsOfflineAndSecurityHeaders(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()

	srv, err := NewServer(Config{Addr: "127.0.0.1:8080", AllowedPort: 8080}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. Embedded static UI assets serve 200 OK with zero external CDNs or fonts.
	for _, path := range []string{"/", "/styles.css", "/bee.js", "/app.js"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil)
		req.Host = "127.0.0.1:8080"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "https://") || strings.Contains(body, "fonts.googleapis") || strings.Contains(body, "cdn.") {
			t.Fatalf("static asset %s must not reference external CDN/fonts", path)
		}
	}

	// 2. Non-loopback Host rejected (403).
	badHost := httptest.NewRequest(http.MethodGet, "http://192.168.1.9:8080/api/state", nil)
	badHost.Host = "192.168.1.9:8080"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, badHost)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback Host status = %d, want 403", rec.Code)
	}

	// 3. Cross-origin Origin rejected (403).
	badOrigin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/peers", strings.NewReader(`{"addr":"127.0.0.1:9001"}`))
	badOrigin.Host = "127.0.0.1:8080"
	badOrigin.Header.Set("Origin", "http://evil.example")
	badOrigin.Header.Set(security.ClientHeaderName, security.ClientHeaderValue)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST status = %d, want 403", rec.Code)
	}

	// 4. Mutating POST without X-LANShare-Client: 1 rejected (403).
	noHdr := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/peers", strings.NewReader(`{"addr":"127.0.0.1:9001"}`))
	noHdr.Host = "127.0.0.1:8080"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, noHdr)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST missing X-LANShare-Client status = %d, want 403", rec.Code)
	}
}

func TestWebAllAPIEndpointsAndStreamingMultipartPush(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()

	srv, err := NewServer(Config{
		Addr:           "127.0.0.1:8080",
		AllowedPort:    8080,
		MaxUploadBytes: 4096, // small limit to test MaxBytesReader enforcement
	}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	doReq := func(method, path string, body io.Reader, contentType string, withClientHdr bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, body)
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if withClientHdr {
			req.Header.Set(security.ClientHeaderName, security.ClientHeaderValue)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// GET /api/state
	rec := doReq(http.MethodGet, "/api/state", nil, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d, want 200", rec.Code)
	}
	var st protocol.StateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.PeerID != "self-peer" {
		t.Fatalf("unexpected /api/state response: %+v err=%v", st, err)
	}

	// GET /api/peers & POST /api/peers
	if rec := doReq(http.MethodGet, "/api/peers", nil, "", false); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/peers = %d", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/peers", strings.NewReader(`{"addr":"192.168.1.50:9000","name":"Lab"}`), "application/json", true); rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/peers = %d: %s", rec.Code, rec.Body.String())
	}

	// GET /api/peers/{id}/files
	if rec := doReq(http.MethodGet, "/api/peers/peer-1/files", nil, "", false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "docs/readme.txt") {
		t.Fatalf("GET /api/peers/peer-1/files = %d body=%s", rec.Code, rec.Body.String())
	}

	// GET /api/offers, POST accept & reject
	if rec := doReq(http.MethodGet, "/api/offers", nil, "", false); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/offers = %d", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/offers/offer-1/accept", nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("POST accept = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPost, "/api/offers/offer-1/reject", nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("POST reject = %d: %s", rec.Code, rec.Body.String())
	}

	// POST /api/transfers/pull
	rec = doReq(http.MethodPost, "/api/transfers/pull", strings.NewReader(`{"peer_id":"peer-1","rel_path":"docs/readme.txt"}`), "application/json", true)
	if rec.Code != http.StatusAccepted || be.lastPullReq != "docs/readme.txt" {
		t.Fatalf("POST pull = %d lastPull=%q body=%s", rec.Code, be.lastPullReq, rec.Body.String())
	}

	// POST /api/transfers/push (streaming multipart into outbox/)
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField(protocol.MultipartFieldPeerID, "peer-1")
	partW, err := mw.CreateFormFile(protocol.MultipartFieldFile, "hello.txt")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = partW.Write([]byte("streaming multipart content into outbox"))
	_ = mw.Close()

	rec = doReq(http.MethodPost, "/api/transfers/push", &mpBuf, mw.FormDataContentType(), true)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST push = %d body=%s", rec.Code, rec.Body.String())
	}
	stagedBytes, err := os.ReadFile(filepath.Join(be.outboxDir, be.lastPushFile))
	if err != nil || string(stagedBytes) != "streaming multipart content into outbox" {
		t.Fatalf("expected staged file in outbox/, got %q err=%v", string(stagedBytes), err)
	}

	// Oversized multipart upload rejected by http.MaxBytesReader (413).
	var bigBuf bytes.Buffer
	bigW := multipart.NewWriter(&bigBuf)
	_ = bigW.WriteField(protocol.MultipartFieldPeerID, "peer-1")
	bigPart, _ := bigW.CreateFormFile(protocol.MultipartFieldFile, "huge.bin")
	_, _ = bigPart.Write(bytes.Repeat([]byte("A"), 8192))
	_ = bigW.Close()

	rec = doReq(http.MethodPost, "/api/transfers/push", &bigBuf, bigW.FormDataContentType(), true)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST push status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}

	// POST /api/transfers/{id}/cancel
	rec = doReq(http.MethodPost, "/api/transfers/pull-1/cancel", nil, "", true)
	if rec.Code != http.StatusOK || be.cancelledID != "pull-1" {
		t.Fatalf("POST cancel = %d cancelledID=%q", rec.Code, be.cancelledID)
	}

	// GET /api/history
	rec = doReq(http.MethodGet, "/api/history", nil, "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "done.bin") {
		t.Fatalf("GET /api/history = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWebSSESnapshotAndLiveEvents(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()

	srv, err := NewServer(Config{Addr: "127.0.0.1:0"}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Browser EventSource sends GET /api/events WITHOUT X-LANShare-Client header.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/events status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	readSSEBlock := func(r *bufio.Reader) (protocol.SSEEvent, error) {
		var sb strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return protocol.SSEEvent{}, err
			}
			if line == "\n" || line == "\r\n" {
				if sb.Len() > 0 {
					return protocol.ParseSSE(sb.String())
				}
				continue
			}
			sb.WriteString(line)
		}
	}

	reader := bufio.NewReader(resp.Body)

	// 1. Initial snapshot event.
	ev1, err := readSSEBlock(reader)
	if err != nil {
		t.Fatalf("read snapshot SSE: %v", err)
	}
	if ev1.Event != protocol.SSESnapshot {
		t.Fatalf("first SSE event = %q, want snapshot", ev1.Event)
	}

	// 2. Live progress and terminal transfer_done events pushed through Broker.
	be.broker.PublishProgress(model.ProgressEvent{
		TransferID:       "live-1",
		WorkerPID:        7777,
		State:            model.StateTransferring,
		BytesTransferred: 500,
		TotalBytes:       1000,
	})
	be.broker.PublishTransferDone(model.TransferJob{
		TransferID: "live-1",
		State:      model.StateCompleted,
		WorkerPID:  7777,
		Verified:   true,
	})

	ev2, err := readSSEBlock(reader)
	if err != nil || ev2.Event != protocol.SSEProgress {
		t.Fatalf("second SSE event = %+v (err=%v), want progress", ev2, err)
	}
	ev3, err := readSSEBlock(reader)
	if err != nil || ev3.Event != protocol.SSETransferDone {
		t.Fatalf("third SSE event = %+v (err=%v), want transfer_done", ev3, err)
	}

	// Closing client request cleans up subscription promptly.
	cancel()
	_ = resp.Body.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && be.broker.SubscriberCount() > 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if got := be.broker.SubscriberCount(); got != 0 {
		t.Fatalf("expected 0 SSE subscribers after disconnect, got %d", got)
	}
}

// The UI upload cap must come from the same limit receivers enforce, not a second number.
func TestDefaultMaxUploadBytesDerivesFromSecurityFileLimit(t *testing.T) {
	if DefaultMaxUploadBytes < security.DefaultMaxFileSize {
		t.Fatalf("upload cap %d is below the receiver file limit %d", DefaultMaxUploadBytes, security.DefaultMaxFileSize)
	}
	if over := DefaultMaxUploadBytes - security.DefaultMaxFileSize; over > 4<<20 {
		t.Fatalf("upload cap exceeds the file limit by %d bytes, want only multipart overhead", over)
	}
}

func TestReadFormValueRejectsOversizeAndSurfacesReadErrors(t *testing.T) {
	if v, err := readFormValue(strings.NewReader("  peer-1 \n")); err != nil || v != "peer-1" {
		t.Fatalf("readFormValue short = %q, %v", v, err)
	}
	if _, err := readFormValue(strings.NewReader(strings.Repeat("x", maxFormValueBytes+1))); !errors.Is(err, errFormValueTooLong) {
		t.Fatalf("readFormValue oversize err = %v, want errFormValueTooLong", err)
	}
	boom := errors.New("connection reset")
	if _, err := readFormValue(io.MultiReader(strings.NewReader("peer"), errReader{boom})); !errors.Is(err, boom) {
		t.Fatalf("readFormValue read error = %v, want %v", err, boom)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestPushRejectsOversizedPeerIDInsteadOfTruncating(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()
	srv, err := NewServer(Config{Addr: "127.0.0.1:8080", AllowedPort: 8080}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField(protocol.MultipartFieldPeerID, strings.Repeat("p", maxFormValueBytes+10))
	fw, _ := mw.CreateFormFile(protocol.MultipartFieldFile, "a.txt")
	_, _ = fw.Write([]byte("data"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/transfers/push", &buf)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(security.ClientHeaderName, security.ClientHeaderValue)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized peer_id status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
}

func TestStalledPushUploadTimesOutInsteadOfHoldingTheHandler(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()
	srv, err := NewServer(Config{Addr: "127.0.0.1:8080", AllowedPort: 8080, UploadIdleTimeout: 300 * time.Millisecond}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// Promise 1 MB, send a few bytes of the file part, then go silent.
	head := "POST /api/transfers/push HTTP/1.1\r\n" +
		"Host: 127.0.0.1:8080\r\n" +
		"Origin: http://127.0.0.1:8080\r\n" +
		security.ClientHeaderName + ": " + security.ClientHeaderValue + "\r\n" +
		"Content-Type: multipart/form-data; boundary=xyz\r\n" +
		"Content-Length: 1000000\r\n\r\n" +
		"--xyz\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.txt\"\r\n\r\nabc"
	if _, err := conn.Write([]byte(head)); err != nil {
		t.Fatalf("write: %v", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("handler never answered the stalled upload: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 408 (%s)", resp.StatusCode, body)
	}
}

func TestPushCleansUpOutboxOnStartPushError(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()
	be.pushErr = errors.New("USER_REJECTED")

	srv, err := NewServer(Config{Addr: "127.0.0.1:8080", AllowedPort: 8080}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField(protocol.MultipartFieldPeerID, "peer-1")
	fw, _ := mw.CreateFormFile(protocol.MultipartFieldFile, "slides.pptx")
	_, _ = fw.Write([]byte("slide-deck-bytes"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/transfers/push", &buf)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(security.ClientHeaderName, security.ClientHeaderValue)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	entries, err := os.ReadDir(be.outboxDir)
	if err != nil {
		t.Fatalf("ReadDir outbox: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected outbox to be cleaned up on StartPush error, found %d files", len(entries))
	}
}
