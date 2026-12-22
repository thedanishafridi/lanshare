package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"lanshare/internal/desktop"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/transfer"
)

// ErrNotFound is returned by a Backend when the named transfer or file does not exist.
var ErrNotFound = errors.New("not found")

// uploadBody caps an upload and times it out when the client stops sending. A client
// that stops would otherwise hold the handler and a staged file forever.
func (s *Server) uploadBody(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes)
	// The deadline is deliberately not cleared on return: the server resets the connection
	// deadline itself before it reads the next request, and clearing it earlier stops Go 1.26
	// from delivering the 408 to the stalled client.
	r.Body = &idleDeadlineBody{ReadCloser: r.Body, rc: http.NewResponseController(w), idle: s.cfg.UploadIdleTimeout}
}

func writeBodyError(w http.ResponseWriter, err error, code string) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", "upload exceeds maximum allowed size")
		return
	}
	if writeUploadStalled(w, err) {
		return
	}
	writeAPIError(w, http.StatusBadRequest, code, err.Error())
}

// partPath validates the relative path that applies to a file part: the preceding
// "path" field, or else the part's own filename.
func partPath(field string, part *multipart.Part) (string, error) {
	if field == "" {
		return security.SanitizeFilename(part.FileName())
	}
	return security.ValidateListingRelPath(field)
}

func (s *Server) handleCancelBatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("batch_id")
	if err := s.backend.CancelBatch(id); err != nil {
		if errors.Is(err, transfer.ErrBatchNotFound) {
			writeAPIError(w, http.StatusNotFound, "BATCH_NOT_FOUND", err.Error())
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "CANCEL_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.BatchActionResponse{BatchID: id, State: "cancelled"})
}

func (s *Server) handleHistoryOpen(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("transfer_id")
	s.finishFileAction(w, s.backend.OpenReceived(r.Context(), id),
		protocol.HistoryFileResponse{TransferID: id, Status: "opened"})
}

func (s *Server) handleHistoryReveal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("transfer_id")
	s.finishFileAction(w, s.backend.RevealReceived(r.Context(), id),
		protocol.HistoryFileResponse{TransferID: id, Status: "revealed"})
}

func (s *Server) finishFileAction(w http.ResponseWriter, err error, ok any) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, ok)
	case errors.Is(err, ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "TRANSFER_NOT_FOUND", "no completed incoming transfer with that id")
	case errors.Is(err, desktop.ErrFileMissing):
		writeAPIError(w, http.StatusNotFound, "FILE_MISSING", desktop.ErrFileMissing.Error())
	case errors.Is(err, desktop.ErrOpenBlocked):
		writeAPIError(w, http.StatusForbidden, "OPEN_BLOCKED", desktop.ErrOpenBlocked.Error())
	case errors.Is(err, security.ErrPathEscape), errors.Is(err, security.ErrInvalidPath):
		writeAPIError(w, http.StatusForbidden, "PATH_REFUSED", "the recorded file is not inside the downloads folder")
	default:
		s.logger.Warn("file action failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "OPEN_FAILED", "Windows could not open the file")
	}
}

func (s *Server) handleListShared(w http.ResponseWriter, _ *http.Request) {
	files, err := s.backend.ListShared()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "STORAGE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.SharedResponse{Files: files})
}

func (s *Server) publishShared() {
	files, err := s.backend.ListShared()
	if err != nil {
		s.logger.Warn("list shared files", "err", err)
		return
	}
	s.backend.Broker().PublishShared(files)
}

func (s *Server) handleAddShared(w http.ResponseWriter, r *http.Request) {
	s.uploadBody(w, r)
	mr, err := r.MultipartReader()
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_MULTIPART", "expected multipart/form-data: "+err.Error())
		return
	}
	// Uploads are written beside the shared folder, never inside it, so peers
	// cannot list or pull half a file.
	tmpDir := s.backend.OutboxDir()
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "STORAGE_ERROR", err.Error())
		return
	}

	added := []protocol.FileMeta{}
	// Files stored before a later one fails stay, so announce them either way.
	defer func() {
		if len(added) > 0 {
			s.publishShared()
		}
	}()

	var rel string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeBodyError(w, err, "MULTIPART_READ_ERROR")
			return
		}
		switch part.FormName() {
		case protocol.MultipartFieldPath:
			rel, err = readRawFormValue(part)
			if err != nil {
				writeFormValueError(w, err)
				return
			}
		case protocol.MultipartFieldFile:
			if len(added) >= transfer.MaxBatchFiles {
				writeAPIError(w, http.StatusBadRequest, "TOO_MANY_FILES", fmt.Sprintf("at most %d files at once", transfer.MaxBatchFiles))
				return
			}
			want, err := partPath(rel, part)
			rel = ""
			if err != nil {
				writeAPIError(w, http.StatusBadRequest, "INVALID_FILENAME", err.Error())
				return
			}
			meta, err := s.storeShared(tmpDir, want, part)
			if err != nil {
				var maxBytesErr *http.MaxBytesError
				switch {
				case errors.As(err, &maxBytesErr), errors.Is(err, os.ErrDeadlineExceeded):
					writeBodyError(w, err, "STORAGE_ERROR")
				case errors.Is(err, security.ErrPathEscape), errors.Is(err, security.ErrInvalidPath):
					writeAPIError(w, http.StatusBadRequest, "INVALID_FILENAME", err.Error())
				default:
					writeAPIError(w, http.StatusInternalServerError, "STORAGE_ERROR", err.Error())
				}
				return
			}
			added = append(added, meta)
		default:
			if _, err := io.Copy(io.Discard, part); err != nil {
				writeFormValueError(w, err)
				return
			}
		}
		_ = part.Close()
	}
	if len(added) == 0 {
		writeAPIError(w, http.StatusBadRequest, "MISSING_FILE", "multipart upload missing 'file' field")
		return
	}
	writeJSON(w, http.StatusCreated, protocol.SharedAddResponse{Added: added})
}

// storeShared streams src to a temp file and moves it to rel under the shared
// folder, picking a free name instead of replacing anything.
func (s *Server) storeShared(tmpDir, rel string, src io.Reader) (protocol.FileMeta, error) {
	var meta protocol.FileMeta
	tmp, err := os.CreateTemp(tmpDir, "shared-upload-*.tmp")
	if err != nil {
		return meta, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = io.Copy(tmp, src)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return meta, err
	}

	target, err := security.ResolveSafeFilePath(s.backend.SharedDir(), rel)
	if err != nil {
		return meta, err
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return meta, err
	}
	from, err := windows.UTF16PtrFromString(tmp.Name())
	if err != nil {
		return meta, err
	}
	var final string
	// Retried because another upload can take the free name first.
	for attempt := 0; ; attempt++ {
		final, err = security.ResolveConflictPath(dir, filepath.Base(target), security.ConflictRename)
		if err != nil {
			return meta, err
		}
		to, err := windows.UTF16PtrFromString(final)
		if err != nil {
			return meta, err
		}
		err = windows.MoveFile(from, to) // fails when the target exists
		if err == nil {
			break
		}
		if attempt >= 5 || !errors.Is(err, fs.ErrExist) {
			return meta, fmt.Errorf("store shared file: %w", err)
		}
	}
	info, err := os.Stat(final)
	if err != nil {
		return meta, err
	}
	name := filepath.Base(final)
	if parent := path.Dir(rel); parent != "." {
		rel = parent + "/" + name
	} else {
		rel = name
	}
	return protocol.FileMeta{
		Name:        name,
		RelPath:     strings.TrimPrefix(rel, "./"),
		Size:        info.Size(),
		ModTimeUnix: info.ModTime().Unix(),
	}, nil
}

func (s *Server) handleDeleteShared(w http.ResponseWriter, r *http.Request) {
	var req protocol.SharedDeleteRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid json body: "+err.Error())
		return
	}
	rel, err := security.ValidateListingRelPath(req.RelPath)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "INVALID_FILENAME", err.Error())
		return
	}
	permanent, err := s.backend.DeleteShared(rel)
	switch {
	case errors.Is(err, ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "FILE_MISSING", "that shared file is no longer there")
	case errors.Is(err, security.ErrPathEscape), errors.Is(err, security.ErrInvalidPath):
		writeAPIError(w, http.StatusBadRequest, "INVALID_FILENAME", err.Error())
	case err != nil:
		s.logger.Warn("delete shared file", "rel_path", rel, "err", err)
		writeAPIError(w, http.StatusInternalServerError, "DELETE_FAILED", err.Error())
	default:
		s.publishShared()
		writeJSON(w, http.StatusOK, protocol.SharedDeleteResponse{RelPath: rel, Permanent: permanent})
	}
}

func (s *Server) handleRevealShared(w http.ResponseWriter, _ *http.Request) {
	if err := s.backend.RevealShared(); err != nil {
		s.logger.Warn("open shared folder", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "OPEN_FAILED", "Windows could not open the folder")
		return
	}
	writeJSON(w, http.StatusOK, protocol.StatusResponse{Status: "ok"})
}
