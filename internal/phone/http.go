package phone

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/transfer"
)

//go:embed static/*
var static embed.FS

const (
	cookieName   = "lanshare_phone"
	clientHeader = "X-LANShare-Phone"
	idleLimit    = 30 * time.Second // between two reads of an upload
)

var (
	errCodeOld  = errors.New("this code no longer works")
	errBusy     = errors.New("another phone is joining")
	errDeclined = errors.New("not allowed on the computer")
)

func (g *Gate) handler() http.Handler {
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // the embedded folder is part of the program
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("POST /join", g.handleJoin)
	mux.HandleFunc("GET /session", g.withSession(g.handleSession))
	mux.HandleFunc("POST /leave", g.withSession(g.handleLeave))
	mux.HandleFunc("GET /shared/{path...}", g.withSession(g.handleDownload))
	mux.HandleFunc("POST /send", g.withSession(g.handleOffer))
	mux.HandleFunc("DELETE /send", g.withSession(g.handleEndUpload))
	mux.HandleFunc("PUT /send/{id}/{index}", g.withSession(g.handleUpload))
	return g.guard(mux)
}

// guard applies to every request. The Host check stops a web page elsewhere from reaching
// this address under its own name; the header check stops it from posting here.
func (g *Gate) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		host := g.host
		g.mu.Unlock()
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if r.Host != host {
			writeError(w, http.StatusForbidden, "wrong address")
			return
		}
		if g.cfg.Ghost() {
			writeError(w, http.StatusForbidden, "this computer is hidden right now")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(clientHeader) != "1" {
			writeError(w, http.StatusForbidden, "missing header")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withSession runs next only for a phone that was let in, and ends it when the session ends.
func (g *Gate) withSession(next func(http.ResponseWriter, *http.Request, *session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(cookieName)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "not connected")
			return
		}
		s, done := g.find(cookie.Value)
		if s == nil {
			writeError(w, http.StatusUnauthorized, "not connected")
			return
		}
		defer done()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		rc := http.NewResponseController(w)
		stop := context.AfterFunc(s.ctx, func() {
			cancel()
			_ = rc.SetReadDeadline(time.Now())
			_ = rc.SetWriteDeadline(time.Now().Add(time.Second))
		})
		defer stop()
		next(w, r.WithContext(ctx), s)
	}
}

func (g *Gate) handleJoin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	addr, _, _ := net.SplitHostPort(r.RemoteAddr)
	s, err := g.join(r.Context(), req.Code, phoneName(r.UserAgent()), addr)
	switch {
	case errors.Is(err, errCodeOld):
		writeError(w, http.StatusGone, err.Error())
	case errors.Is(err, errBusy):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeError(w, http.StatusForbidden, err.Error())
	default:
		// No Secure flag: the link is plain HTTP and the browser would drop the cookie.
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		g.handleSession(w, r, s)
	}
}

type sessionReply struct {
	Computer string              `json:"computer"`
	Phone    string              `json:"phone"`
	Files    []protocol.FileMeta `json:"files"`
}

func (g *Gate) handleSession(w http.ResponseWriter, _ *http.Request, s *session) {
	files, err := g.cfg.List()
	if err != nil {
		g.cfg.Logger.Warn("list shared files for a phone", "err", err)
		writeError(w, http.StatusInternalServerError, "could not read the shared files")
		return
	}
	if files == nil {
		files = []protocol.FileMeta{}
	}
	writeJSON(w, http.StatusOK, sessionReply{Computer: g.cfg.Name(), Phone: s.phone.Name, Files: files})
}

func (g *Gate) handleLeave(w http.ResponseWriter, _ *http.Request, s *session) {
	w.WriteHeader(http.StatusNoContent)
	_ = g.Disconnect(s.phone.ID)
}

func (g *Gate) handleDownload(w http.ResponseWriter, r *http.Request, s *session) {
	rel, err := security.ValidateListingRelPath(r.PathValue("path"))
	if err != nil {
		writeError(w, http.StatusNotFound, "that file is gone")
		return
	}
	full, err := security.ResolveSafeFilePath(g.cfg.SharedDir, rel)
	if err != nil {
		writeError(w, http.StatusNotFound, "that file is gone")
		return
	}
	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "that file is gone")
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "that file is gone")
		return
	}
	// Always a download, never a page: a shared HTML file must not run with this session.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)}))
	g.cfg.Logger.Info("phone downloads a shared file", "phone", s.phone.Name, "file", rel)
	http.ServeContent(w, r, "", info.ModTime(), f)
}

func (g *Gate) handleOffer(w http.ResponseWriter, r *http.Request, s *session) {
	var req struct {
		Files []model.BatchFile `json:"files"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	g.mu.Lock()
	busy := s.uploadID != ""
	if !busy {
		s.uploadID = "asking"
	}
	g.mu.Unlock()
	if busy {
		writeError(w, http.StatusConflict, "files are already on their way")
		return
	}

	files := make([]protocol.BatchFile, len(req.Files))
	for i, f := range req.Files {
		files[i] = protocol.BatchFile{RelPath: f.Name, Size: f.Size}
	}
	from := transfer.UploadSender{ID: "phone-" + s.phone.ID, Name: s.phone.Name, Addr: s.addr}
	up, err := g.cfg.Offer(r.Context(), from, files)
	g.mu.Lock()
	s.upload, s.uploadID = up, ""
	if err == nil {
		s.uploadID = randomCode()
	}
	id := s.uploadID
	g.mu.Unlock()
	switch {
	case errors.Is(err, transfer.ErrBatchInvalid):
		writeError(w, http.StatusBadRequest, "one of these files has a name or size that can't be sent")
	case errors.Is(err, transfer.ErrUploadRefused), errors.Is(err, context.Canceled):
		writeError(w, http.StatusForbidden, "not accepted on the computer")
	case err != nil:
		g.cfg.Logger.Warn("phone offer failed", "err", err)
		writeError(w, http.StatusInternalServerError, "the computer could not take the files")
	default:
		context.AfterFunc(s.ctx, up.Close)
		writeJSON(w, http.StatusOK, map[string]string{"id": id})
	}
}

func (g *Gate) handleEndUpload(w http.ResponseWriter, _ *http.Request, s *session) {
	g.mu.Lock()
	up := s.upload
	if up != nil {
		s.upload, s.uploadID = nil, ""
	}
	g.mu.Unlock()
	if up != nil {
		up.Close()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gate) handleUpload(w http.ResponseWriter, r *http.Request, s *session) {
	g.mu.Lock()
	up, id := s.upload, s.uploadID
	g.mu.Unlock()
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || up == nil || id != r.PathValue("id") {
		writeError(w, http.StatusNotFound, "these files are no longer expected")
		return
	}
	rc := http.NewResponseController(w)
	body := &idleBody{r: r.Body, rc: rc}
	err = up.Receive(r.Context(), index, body, body.interrupt)
	switch {
	case errors.Is(err, transfer.ErrUploadCancelled):
		writeError(w, http.StatusConflict, "cancelled on the computer")
	case errors.Is(err, transfer.ErrBatchNotFound):
		writeError(w, http.StatusNotFound, "these files are no longer expected")
	case err != nil:
		g.cfg.Logger.Warn("phone upload failed", "err", err)
		writeError(w, http.StatusInternalServerError, "the file did not arrive")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// idleBody gives up on a phone that stops sending. The flag is checked after the deadline
// is extended, so a read that was just starting cannot undo an interrupt.
type idleBody struct {
	r       io.Reader
	rc      *http.ResponseController
	stopped atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(idleLimit))
	if b.stopped.Load() {
		return 0, os.ErrDeadlineExceeded
	}
	return b.r.Read(p)
}

func (b *idleBody) interrupt() {
	b.stopped.Store(true)
	_ = b.rc.SetReadDeadline(time.Now())
}

func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "bad request")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func sortPhones(list []model.Phone) {
	slices.SortFunc(list, func(a, b model.Phone) int {
		return cmp.Or(a.ConnectedAt.Compare(b.ConnectedAt), cmp.Compare(a.ID, b.ID))
	})
}
