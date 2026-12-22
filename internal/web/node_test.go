package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpdateNodeAPI(t *testing.T) {
	be := newFakeBackend(t)
	srv, err := NewServer(Config{AllowedPort: 8080}, be)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()
	post := func(body string, csrf bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/node", strings.NewReader(body))
		req.Host = "127.0.0.1:8080"
		if csrf {
			req.Header.Set("X-LANShare-Client", "1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{"ghost":true}`, false); rec.Code != http.StatusForbidden {
		t.Fatalf("POST without X-LANShare-Client = %d, want 403", rec.Code)
	}
	for _, tc := range []struct{ body, code string }{
		{``, "BAD_REQUEST"},
		{`{}`, "BAD_REQUEST"},
		{`{"ghost":"yes"}`, "BAD_REQUEST"},
		{`{"ghost":true,"theme":"dark"}`, "BAD_REQUEST"},
		{`{"ghost":true}{"ghost":false}`, "BAD_REQUEST"},
		{`{"name":"` + strings.Repeat("a", 64<<10) + `"}`, "BAD_REQUEST"},
		{`{"name":"   ","ghost":true}`, "INVALID_NAME"},
		{`{"name":"a\nb"}`, "INVALID_NAME"},
		{`{"name":"` + strings.Repeat("a", 41) + `"}`, "INVALID_NAME"},
	} {
		rec := post(tc.body, true)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("body %.40q: status %d %s, want 400 %s", tc.body, rec.Code, rec.Body, tc.code)
		}
	}
	if be.nodeUpdates != 0 {
		t.Fatalf("rejected requests applied %d updates", be.nodeUpdates)
	}

	rec := post(`{"name":" Lab PC ","ghost":true}`, true)
	want := `{"name":"Lab PC","name_is_default":false,"ghost":true}`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("status %d body %s, want 200 %s", rec.Code, rec.Body, want)
	}
}
