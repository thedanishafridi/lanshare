package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/progress"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/storage"
	"lanshare/internal/transfer"
)

//go:embed static/*
var staticAssets embed.FS

const (
	// DefaultMaxUploadBytes caps multipart POST /api/transfers/push uploads. It derives from
	// security.DefaultMaxFileSize (the limit receivers enforce) plus room for the multipart
	// envelope, so the UI never accepts a file the peer would reject, or refuses one it allows.
	DefaultMaxUploadBytes int64 = security.DefaultMaxFileSize + multipartOverheadBytes

	multipartOverheadBytes int64 = 1 << 20

	// DefaultUploadIdleTimeout is how long a push upload may go without delivering a body
	// byte before the read fails. It is an idle limit, not a total one, because a 10 GiB
	// upload legitimately runs for a long time; each successful read re-arms it.
	DefaultUploadIdleTimeout = 30 * time.Second

	sseKeepAliveInterval = 20 * time.Second
)

// Backend decouples the HTTP/SSE web layer from internal/app.Node.
type Backend interface {
	StateSnapshot(ctx context.Context) protocol.StateResponse
	PeersSnapshot() []model.Peer
	AddManualPeer(addr, name string) (model.Peer, error)
	ListPeerFiles(ctx context.Context, peerID string) (protocol.PeerFilesResponse, error)
	OffersSnapshot() []model.IncomingOffer
	AcceptOffer(ctx context.Context, transferID string) (model.IncomingOffer, error)
	RejectOffer(transferID, reason string) (model.IncomingOffer, error)
	StartPull(ctx context.Context, peerID, peerAddr, relPath string) (model.TransferJob, error)
	StartPush(ctx context.Context, peerID, peerAddr, stagedRelPath string) (model.TransferJob, error)
	CancelTransfer(transferID string) (model.TransferJob, bool)
	ListHistory(ctx context.Context) ([]model.HistoryRecord, error)
	Broker() *progress.Broker
	OutboxDir() string
	// UpdateNode renames this node and/or sets ghost mode; nil fields are unchanged.
	UpdateNode(name *string, ghost *bool) (protocol.NodeResponse, error)

	// StartPushBatch sends staged files as one offer; it removes them when the batch ends.
	StartPushBatch(ctx context.Context, peerID, peerAddr string, files []transfer.BatchSource) (model.TransferJob, model.BatchInfo, error)
	CancelBatch(batchID string) error
	OpenReceived(ctx context.Context, transferID string) error
	RevealReceived(ctx context.Context, transferID string) error
	SharedDir() string
	ListShared() ([]protocol.FileMeta, error)
	DeleteShared(relPath string) (permanent bool, err error)
	RevealShared() error

	// StartPairing returns once both screens can show the code.
	StartPairing(ctx context.Context, peerID string) (model.Pairing, error)
	AnswerPairing(id string, match bool) error
	SetAutoAccept(fingerprint string, on bool) error
	RemoveTrusted(fingerprint string) error

	// InvitePhone shows a new code for a phone to scan and returns the new state.
	InvitePhone() (model.PhoneState, error)
	EndPhoneInvite()
	AnswerPhone(id string, allow bool) error
	DisconnectPhone(id string) error
}

// Config configures the local HTTP/SSE web UI server.
type Config struct {
	Addr           string
	AllowedPort    int
	MaxUploadBytes int64
	// UploadIdleTimeout bounds the gap between body reads on a push upload; zero uses
	// DefaultUploadIdleTimeout.
	UploadIdleTimeout time.Duration
	Logger            *slog.Logger
}

// Server serves the embedded vanilla Web UI and local REST/SSE API on loopback.
type Server struct {
	cfg     Config
	backend Backend
	logger  *slog.Logger

	mu          sync.Mutex
	allowedPort int
	boundAddr   string
	listener    net.Listener
	httpServer  *http.Server
	started     bool
	stopped     bool
}

// NewServer constructs a web UI Server wired to backend.
func NewServer(cfg Config, backend Backend) (*Server, error) {
	if backend == nil {
		return nil, errors.New("web server requires non-nil Backend")
	}
	if strings.TrimSpace(cfg.Addr) == "" {
		cfg.Addr = "127.0.0.1:8080"
	}
	if cfg.MaxUploadBytes <= 0 {
		cfg.MaxUploadBytes = DefaultMaxUploadBytes
	}
	if cfg.UploadIdleTimeout <= 0 {
		cfg.UploadIdleTimeout = DefaultUploadIdleTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Server{
		cfg:         cfg,
		backend:     backend,
		logger:      cfg.Logger,
		allowedPort: cfg.AllowedPort,
	}, nil
}

// Addr returns the actual bound address (e.g. "127.0.0.1:8080") after Start.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.boundAddr
}

// Handler builds the http.Handler serving embedded static files and security-guarded /api/* routes.
func (s *Server) Handler() http.Handler {
	apiMux := http.NewServeMux()
	apiMux.HandleFunc("GET /api/state", s.handleGetState)
	apiMux.HandleFunc("GET /api/peers", s.handleGetPeers)
	apiMux.HandleFunc("POST /api/peers", s.handleAddPeer)
	apiMux.HandleFunc("GET /api/peers/{id}/files", s.handleGetPeerFiles)
	apiMux.HandleFunc("GET /api/offers", s.handleGetOffers)
	apiMux.HandleFunc("POST /api/offers/{id}/accept", s.handleAcceptOffer)
	apiMux.HandleFunc("POST /api/offers/{id}/reject", s.handleRejectOffer)
	apiMux.HandleFunc("POST /api/transfers/pull", s.handlePullTransfer)
	apiMux.HandleFunc("POST /api/transfers/push", s.handlePushTransfer)
	apiMux.HandleFunc("POST /api/transfers/{id}/cancel", s.handleCancelTransfer)
	apiMux.HandleFunc("GET /api/history", s.handleGetHistory)
	apiMux.HandleFunc("GET /api/events", s.handleEventsSSE)
	apiMux.HandleFunc("POST /api/node", s.handleUpdateNode)
	apiMux.HandleFunc("POST /api/transfers/batch/{batch_id}/cancel", s.handleCancelBatch)
	apiMux.HandleFunc("POST /api/history/{transfer_id}/open", s.handleHistoryOpen)
	apiMux.HandleFunc("POST /api/history/{transfer_id}/reveal", s.handleHistoryReveal)
	apiMux.HandleFunc("GET /api/shared", s.handleListShared)
	apiMux.HandleFunc("POST /api/shared", s.handleAddShared)
	apiMux.HandleFunc("DELETE /api/shared", s.handleDeleteShared)
	apiMux.HandleFunc("POST /api/shared/reveal", s.handleRevealShared)
	apiMux.HandleFunc("POST /api/pairings", s.handleStartPairing)
	apiMux.HandleFunc("POST /api/pairings/{id}", s.handleAnswerPairing)
	apiMux.HandleFunc("POST /api/trusted/{fingerprint}", s.handleUpdateTrusted)
	apiMux.HandleFunc("DELETE /api/trusted/{fingerprint}", s.handleRemoveTrusted)
	apiMux.HandleFunc("POST /api/phones", s.handleInvitePhone)
	apiMux.HandleFunc("DELETE /api/phones", s.handleEndInvite)
	apiMux.HandleFunc("POST /api/phones/{id}", s.handleAnswerPhone)
	apiMux.HandleFunc("DELETE /api/phones/{id}", s.handleDisconnectPhone)

	// Wrap all /api/* routes with loopback Host/Origin checks and X-LANShare-Client: 1 on POST and DELETE.
	guardedAPI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		port := s.allowedPort
		s.mu.Unlock()
		security.LocalHTTPMiddleware(port, apiMux).ServeHTTP(w, r)
	})

	staticFS, err := fs.Sub(staticAssets, "static")
	if err != nil {
		panic(fmt.Errorf("embed static fs: %w", err))
	}
	fileServer := http.FileServer(http.FS(staticFS))

	rootMux := http.NewServeMux()
	rootMux.Handle("/api/", guardedAPI)
	rootMux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		port := s.allowedPort
		s.mu.Unlock()
		if err := security.ValidateLocalRequest(r, port); err != nil {
			writeAPIError(w, http.StatusForbidden, "FORBIDDEN", err.Error())
			return
		}
		fileServer.ServeHTTP(w, r)
	}))

	return rootMux
}

// Start binds the TCP listener on cfg.Addr (default 127.0.0.1:8080) and begins serving.
func (s *Server) Start() error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("web server already started")
	}
	s.started = true
	s.mu.Unlock()

	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen web ui %q: %w", s.cfg.Addr, err)
	}

	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return fmt.Errorf("unexpected web listener addr type %T", ln.Addr())
	}

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	s.mu.Lock()
	s.listener = ln
	s.boundAddr = ln.Addr().String()
	s.allowedPort = tcpAddr.Port
	s.httpServer = srv
	s.mu.Unlock()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.logger.Warn("web ui server exited with error", "addr", s.boundAddr, "err", serveErr)
		}
	}()

	s.logger.Info("web ui server listening", "ui_addr", s.boundAddr)
	return nil
}

// Stop gracefully shuts down the HTTP server within ctx.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	srv := s.httpServer
	s.mu.Unlock()

	if srv == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
	}
	return srv.Shutdown(ctx)
}

func (s *Server) handleGetState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.backend.StateSnapshot(r.Context()))
}

func (s *Server) handleGetPeers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, protocol.PeersResponse{
		Peers: s.backend.PeersSnapshot(),
	})
}

func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	var req protocol.NodeUpdateRequest
	if err := dec.Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid json body: "+err.Error())
		return
	}
	if _, err := dec.Token(); err != io.EOF {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid json body: data after the object")
		return
	}
	if req.Name == nil && req.Ghost == nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "name or ghost is required")
		return
	}
	node, err := s.backend.UpdateNode(req.Name, req.Ghost)
	switch {
	case errors.Is(err, config.ErrInvalidName):
		writeAPIError(w, http.StatusBadRequest, "INVALID_NAME", err.Error())
	case err != nil:
		s.logger.Error("node update failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "SETTINGS_ERROR", "could not save settings")
	default:
		writeJSON(w, http.StatusOK, node)
	}
}

func (s *Server) handleAddPeer(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req protocol.AddPeerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid json body: "+err.Error())
		return
	}
	peer, err := s.backend.AddManualPeer(req.Addr, req.Name)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "INVALID_PEER", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, peer)
}

func (s *Server) handleGetPeerFiles(w http.ResponseWriter, r *http.Request) {
	peerID := strings.TrimSpace(r.PathValue("id"))
	if peerID == "" {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "missing peer id")
		return
	}
	resp, err := s.backend.ListPeerFiles(r.Context(), peerID)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetOffers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, protocol.OffersResponse{
		Offers: s.backend.OffersSnapshot(),
	})
}

func (s *Server) handleAcceptOffer(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "missing offer id")
		return
	}
	offer, err := s.backend.AcceptOffer(r.Context(), id)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "OFFER_NOT_FOUND", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.OfferDecisionResponse{
		TransferID: offer.TransferID,
		Status:     model.OfferAccepted,
	})
}

func (s *Server) handleRejectOffer(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "missing offer id")
		return
	}
	offer, err := s.backend.RejectOffer(id, "USER_REJECTED")
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "OFFER_NOT_FOUND", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.OfferDecisionResponse{
		TransferID: offer.TransferID,
		Status:     model.OfferRejected,
	})
}

func (s *Server) handlePullTransfer(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req protocol.PullTransferRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid json body: "+err.Error())
		return
	}
	job, err := s.backend.StartPull(r.Context(), req.PeerID, req.PeerAddr, req.RelPath)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "PULL_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, protocol.TransferActionResponse{
		TransferID: job.TransferID,
		State:      job.State,
		Job:        &job,
	})
}

func (s *Server) handlePushTransfer(w http.ResponseWriter, r *http.Request) {
	s.uploadBody(w, r)

	mr, err := r.MultipartReader()
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_MULTIPART", "expected multipart/form-data: "+err.Error())
		return
	}

	outboxDir := s.backend.OutboxDir()
	if err := os.MkdirAll(outboxDir, 0o755); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "STORAGE_ERROR", err.Error())
		return
	}

	// Files are staged flat in outbox/; rels holds where each one goes on the peer.
	var peerID, peerAddr, rel string
	var staged []transfer.BatchSource
	var stagedPaths []string
	nested := false
	cleanupStaged := func() {
		for _, p := range stagedPaths {
			_ = os.Remove(p)
		}
	}

	for {
		part, nextErr := mr.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			cleanupStaged()
			var maxBytesErr *http.MaxBytesError
			if errors.As(nextErr, &maxBytesErr) {
				writeAPIError(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", "upload exceeds maximum allowed size")
				return
			}
			if writeUploadStalled(w, nextErr) {
				return
			}
			writeAPIError(w, http.StatusBadRequest, "MULTIPART_READ_ERROR", nextErr.Error())
			return
		}

		switch part.FormName() {
		case protocol.MultipartFieldPeerID:
			v, readErr := readFormValue(part)
			_ = part.Close()
			if readErr != nil {
				cleanupStaged()
				writeFormValueError(w, readErr)
				return
			}
			peerID = v

		case protocol.MultipartFieldPeerAddr:
			v, readErr := readFormValue(part)
			_ = part.Close()
			if readErr != nil {
				cleanupStaged()
				writeFormValueError(w, readErr)
				return
			}
			peerAddr = v

		case protocol.MultipartFieldPath:
			v, readErr := readRawFormValue(part)
			_ = part.Close()
			if readErr != nil {
				cleanupStaged()
				writeFormValueError(w, readErr)
				return
			}
			rel = v

		case protocol.MultipartFieldFile:
			if len(staged) >= transfer.MaxBatchFiles {
				cleanupStaged()
				writeAPIError(w, http.StatusBadRequest, "TOO_MANY_FILES", fmt.Sprintf("at most %d files in one send", transfer.MaxBatchFiles))
				return
			}
			want, pathErr := partPath(rel, part)
			rel = ""
			if pathErr != nil {
				_ = part.Close()
				cleanupStaged()
				writeAPIError(w, http.StatusBadRequest, "INVALID_FILENAME", pathErr.Error())
				return
			}
			nested = nested || strings.Contains(want, "/")
			safeName, sanErr := security.SanitizeFilename(part.FileName())
			if sanErr != nil {
				_ = part.Close()
				cleanupStaged()
				writeAPIError(w, http.StatusBadRequest, "INVALID_FILENAME", sanErr.Error())
				return
			}
			destPath, confErr := security.ResolveConflictPath(outboxDir, safeName, security.ConflictRename)
			if confErr != nil {
				_ = part.Close()
				cleanupStaged()
				writeAPIError(w, http.StatusBadRequest, "OUTBOX_PATH_ERROR", confErr.Error())
				return
			}
			lock, lockErr := storage.AcquireFileLock(r.Context(), storage.LockPathFor(destPath), true)
			if lockErr != nil {
				_ = part.Close()
				cleanupStaged()
				writeAPIError(w, http.StatusInternalServerError, "LOCK_ERROR", lockErr.Error())
				return
			}

			outFile, createErr := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if createErr != nil {
				_ = lock.Unlock()
				_ = part.Close()
				cleanupStaged()
				writeAPIError(w, http.StatusInternalServerError, "OUTBOX_CREATE_ERROR", createErr.Error())
				return
			}

			_, copyErr := io.Copy(outFile, part)
			syncErr := outFile.Sync()
			closeErr := outFile.Close()
			_ = lock.Unlock()
			_ = part.Close()

			if copyErr != nil || syncErr != nil || closeErr != nil {
				_ = os.Remove(destPath)
				var maxBytesErr *http.MaxBytesError
				if errors.As(copyErr, &maxBytesErr) {
					writeAPIError(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", "upload exceeds maximum allowed size")
					return
				}
				if writeUploadStalled(w, copyErr) {
					return
				}
				errMsg := "failed to stage upload to outbox"
				if copyErr != nil {
					errMsg = copyErr.Error()
				}
				writeAPIError(w, http.StatusInternalServerError, "OUTBOX_WRITE_ERROR", errMsg)
				return
			}

			stagedPaths = append(stagedPaths, destPath)
			staged = append(staged, transfer.BatchSource{SourceRelPath: filepath.Base(destPath), RelPath: want})

		default:
			_, drainErr := io.Copy(io.Discard, part)
			_ = part.Close()
			if drainErr != nil {
				cleanupStaged()
				writeFormValueError(w, drainErr)
				return
			}
		}
	}

	if len(staged) == 0 {
		writeAPIError(w, http.StatusBadRequest, "MISSING_FILE", "multipart upload missing 'file' field")
		return
	}
	if peerID == "" && peerAddr == "" {
		cleanupStaged()
		writeAPIError(w, http.StatusBadRequest, "MISSING_PEER", "must specify peer_id or peer_addr")
		return
	}

	if len(staged) > 1 || nested {
		job, info, err := s.backend.StartPushBatch(r.Context(), peerID, peerAddr, staged)
		if err != nil {
			cleanupStaged()
			code := "PUSH_FAILED"
			if errors.Is(err, transfer.ErrBatchInvalid) {
				code = "BATCH_INVALID"
			}
			writeAPIError(w, http.StatusBadRequest, code, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, protocol.TransferActionResponse{
			TransferID: job.TransferID,
			State:      job.State,
			Job:        &job,
			BatchInfo:  info,
		})
		return
	}

	job, err := s.backend.StartPush(r.Context(), peerID, peerAddr, staged[0].SourceRelPath)
	if err != nil {
		cleanupStaged()
		writeAPIError(w, http.StatusBadRequest, "PUSH_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, protocol.TransferActionResponse{
		TransferID: job.TransferID,
		State:      job.State,
		Job:        &job,
	})
}

func (s *Server) handleCancelTransfer(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "missing transfer id")
		return
	}
	job, ok := s.backend.CancelTransfer(id)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "TRANSFER_NOT_FOUND", "transfer not found")
		return
	}
	writeJSON(w, http.StatusOK, protocol.TransferActionResponse{
		TransferID: job.TransferID,
		State:      job.State,
		Job:        &job,
	})
}

func (s *Server) handleGetHistory(w http.ResponseWriter, r *http.Request) {
	recs, err := s.backend.ListHistory(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "HISTORY_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.HistoryResponse{Records: recs})
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAPIError(w, http.StatusInternalServerError, "SSE_UNSUPPORTED", "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Subscribe BEFORE building snapshot so live events occurring mid-snapshot are not lost.
	broker := s.backend.Broker()
	sub := broker.Subscribe(r.Context())
	defer sub.Close()

	snapshot := s.backend.StateSnapshot(r.Context())
	if err := protocol.FormatSSE(w, protocol.SSESnapshot, "0", snapshot); err != nil {
		return
	}
	flusher.Flush()

	keepAlive := time.NewTicker(sseKeepAliveInterval)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-sub.Events():
			if !open {
				return
			}
			if err := writePreEncodedSSE(w, ev); err != nil {
				return
			}
			flusher.Flush()
		case <-keepAlive.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writePreEncodedSSE(w io.Writer, ev progress.Event) error {
	var b strings.Builder
	b.WriteString("event: ")
	b.WriteString(string(ev.Type))
	b.WriteByte('\n')
	if ev.ID != "" {
		b.WriteString("id: ")
		b.WriteString(ev.ID)
		b.WriteByte('\n')
	}
	b.WriteString("data: ")
	b.Write(ev.Data)
	b.WriteString("\n\n")
	_, err := io.WriteString(w, b.String())
	return err
}

const maxFormValueBytes = 1024

var errFormValueTooLong = errors.New("multipart form value too long")

// readFormValue reads a small text field, rejecting values over maxFormValueBytes
// instead of silently truncating them.
func readFormValue(r io.Reader) (string, error) {
	v, err := readRawFormValue(r)
	return strings.TrimSpace(v), err
}

// readRawFormValue keeps surrounding spaces, so a path ending in one is refused
// rather than quietly changed.
func readRawFormValue(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxFormValueBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxFormValueBytes {
		return "", errFormValueTooLong
	}
	return string(b), nil
}

func writeFormValueError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", "upload exceeds maximum allowed size")
		return
	}
	if writeUploadStalled(w, err) {
		return
	}
	writeAPIError(w, http.StatusBadRequest, "MULTIPART_READ_ERROR", err.Error())
}

// idleDeadlineBody re-arms the connection read deadline before each Read so only a
// stalled upload times out, never a long but steady one. Servers that cannot set a
// deadline (for example httptest recorders) simply run without one.
type idleDeadlineBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	idle time.Duration
}

func (b *idleDeadlineBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(b.idle))
	return b.ReadCloser.Read(p)
}

// writeUploadStalled answers 408 when err is the idle read deadline firing.
func writeUploadStalled(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		return false
	}
	writeAPIError(w, http.StatusRequestTimeout, "UPLOAD_STALLED", "upload stalled: no data received before the idle timeout")
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The status line is already sent, so the only useful action on failure is a log line;
	// it usually means the browser went away mid-response.
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("write JSON response failed", "status", status, "err", err)
	}
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, protocol.APIErrorResponse{
		Code:  code,
		Error: msg,
	})
}
