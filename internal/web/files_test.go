package web

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"lanshare/internal/desktop"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
)

type upload struct{ path, content string }

// uploadForm builds the body a browser FormData produces: a "path" field before each "file".
func uploadForm(peerID string, files ...upload) (*bytes.Buffer, string) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if peerID != "" {
		_ = mw.WriteField(protocol.MultipartFieldPeerID, peerID)
	}
	for _, f := range files {
		_ = mw.WriteField(protocol.MultipartFieldPath, f.path)
		w, _ := mw.CreateFormFile(protocol.MultipartFieldFile, filepath.Base(f.path))
		_, _ = w.Write([]byte(f.content))
	}
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func serveFiles(t *testing.T, be *fakeBackend) func(method, path, body, contentType string, client bool) *httptest.ResponseRecorder {
	t.Helper()
	srv, err := NewServer(Config{Addr: "127.0.0.1:8080", AllowedPort: 8080}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()
	return func(method, path, body, contentType string, client bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if client {
			req.Header.Set(security.ClientHeaderName, security.ClientHeaderValue)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
}

func outboxCount(t *testing.T, be *fakeBackend) int {
	t.Helper()
	entries, err := os.ReadDir(be.outboxDir)
	if err != nil {
		t.Fatalf("read outbox: %v", err)
	}
	return len(entries)
}

func TestPushManyFilesStartsOneBatch(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()
	do := serveFiles(t, be)

	body, ct := uploadForm("peer-1", upload{"trip/a.txt", "one"}, upload{"trip/sub/a.txt", "two"}, upload{"trip/empty", ""})
	rec := do(http.MethodPost, "/api/transfers/push", body.String(), ct, true)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"batch_id":"batch-1"`) {
		t.Fatalf("batch push = %d %s", rec.Code, rec.Body.String())
	}
	var rels []string
	for _, f := range be.batchFiles {
		rels = append(rels, f.RelPath)
		if _, err := os.Stat(filepath.Join(be.outboxDir, f.SourceRelPath)); err != nil {
			t.Fatalf("staged file for %s: %v", f.RelPath, err)
		}
	}
	if want := []string{"trip/a.txt", "trip/sub/a.txt", "trip/empty"}; !slices.Equal(rels, want) {
		t.Fatalf("rel paths = %v, want %v", rels, want)
	}
}

func TestUploadRefusesUnsafePathsAndLeavesNothing(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()
	do := serveFiles(t, be)

	bad := []string{"../x", "a/../../x", "/abs", `C:\x`, "a/CON", "a/b.txt:stream", "a/trail.", "a/trail ", `\\host\share\x`}
	for _, p := range bad {
		for _, route := range []string{"/api/transfers/push", "/api/shared"} {
			peer := ""
			if route == "/api/transfers/push" {
				peer = "peer-1"
			}
			body, ct := uploadForm(peer, upload{"ok.txt", "fine"}, upload{p, "bad"})
			if route == "/api/shared" {
				body, ct = uploadForm("", upload{p, "bad"})
			}
			rec := do(http.MethodPost, route, body.String(), ct, true)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_FILENAME") {
				t.Fatalf("%s path %q = %d %s", route, p, rec.Code, rec.Body.String())
			}
			if n := outboxCount(t, be); n != 0 {
				t.Fatalf("%s path %q left %d staged files", route, p, n)
			}
		}
	}
	if entries, _ := os.ReadDir(be.sharedDir); len(entries) != 0 {
		t.Fatalf("shared folder got files from refused uploads: %v", entries)
	}
}

func TestSharedAddListDeleteNeverOverwrites(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()
	do := serveFiles(t, be)

	for _, content := range []string{"first", "second"} {
		body, ct := uploadForm("", upload{"docs/n.txt", content}, upload{"empty.bin", ""})
		if rec := do(http.MethodPost, "/api/shared", body.String(), ct, true); rec.Code != http.StatusCreated {
			t.Fatalf("add = %d %s", rec.Code, rec.Body.String())
		}
	}
	rec := do(http.MethodGet, "/api/shared", "", "", false)
	var list protocol.SharedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Files) != 4 {
		t.Fatalf("list = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	first, err := os.ReadFile(filepath.Join(be.sharedDir, "docs", "n.txt"))
	if err != nil || string(first) != "first" {
		t.Fatalf("original changed: %q %v", first, err)
	}
	var second int
	for _, f := range list.Files {
		data, _ := os.ReadFile(filepath.Join(be.sharedDir, filepath.FromSlash(f.RelPath)))
		if string(data) == "second" {
			second++
		}
	}
	if second != 1 || outboxCount(t, be) != 0 {
		t.Fatalf("second copy count = %d, temp files = %d", second, outboxCount(t, be))
	}

	del := `{"rel_path":"docs/n.txt"}`
	if rec := do(http.MethodDelete, "/api/shared", del, "application/json", false); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE without client header = %d", rec.Code)
	}
	rec = do(http.MethodDelete, "/api/shared", del, "application/json", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"permanent":true`) {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodDelete, "/api/shared", `{"rel_path":"../x"}`, "application/json", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal delete = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/shared/reveal", "", "", true); rec.Code != http.StatusOK {
		t.Fatalf("reveal shared = %d", rec.Code)
	}
	if want := []string{"delete docs/n.txt", "reveal-shared"}; !slices.Equal(be.actionCalls, want) {
		t.Fatalf("actions = %v", be.actionCalls)
	}
}

func TestHistoryAndBatchActionErrors(t *testing.T) {
	be := newFakeBackend(t)
	defer be.broker.Close()
	do := serveFiles(t, be)

	cases := []struct {
		err    error
		status int
		code   string
	}{
		{nil, http.StatusOK, `"transfer_id":"t1"`},
		{ErrNotFound, http.StatusNotFound, "TRANSFER_NOT_FOUND"},
		{desktop.ErrFileMissing, http.StatusNotFound, "FILE_MISSING"},
		{desktop.ErrOpenBlocked, http.StatusForbidden, "OPEN_BLOCKED"},
		{security.ErrPathEscape, http.StatusForbidden, "PATH_REFUSED"},
	}
	for _, c := range cases {
		be.actionErr = c.err
		for _, action := range []string{"open", "reveal"} {
			rec := do(http.MethodPost, "/api/history/t1/"+action, "", "", true)
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.code) {
				t.Fatalf("%s with %v = %d %s", action, c.err, rec.Code, rec.Body.String())
			}
		}
	}
	be.actionErr = nil
	for _, path := range []string{"/api/history/t1/open", "/api/history/t1/reveal", "/api/transfers/batch/b1/cancel", "/api/shared/reveal"} {
		if rec := do(http.MethodPost, path, "", "", false); rec.Code != http.StatusForbidden {
			t.Fatalf("%s without client header = %d", path, rec.Code)
		}
	}
	if rec := do(http.MethodPost, "/api/transfers/batch/b1/cancel", "", "", true); rec.Code != http.StatusOK {
		t.Fatalf("batch cancel = %d %s", rec.Code, rec.Body.String())
	}
}
