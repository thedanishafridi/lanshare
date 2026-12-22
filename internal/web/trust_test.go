package web

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"lanshare/internal/phone"
	"lanshare/internal/secure"
	"lanshare/internal/security"
	"lanshare/internal/transfer"
)

func TestPairingAndPhoneRoutes(t *testing.T) {
	for _, tc := range []struct {
		method, path, body string
		fail               error
		want               int
		call               string
	}{
		{"POST", "/api/pairings", `{"peer_id":"peer-1"}`, nil, 201, "pair peer-1"},
		{"POST", "/api/pairings", `{}`, nil, 400, ""},
		{"POST", "/api/pairings", `{"peer_id":"peer-1"}`, transfer.ErrPairingBusy, 409, "pair peer-1"},
		{"POST", "/api/pairings/pair-1", `{"match":true}`, nil, 204, "answer pair-1 true"},
		{"POST", "/api/pairings/pair-1", `{"match":"yes"}`, nil, 400, ""},
		{"POST", "/api/trusted/abc", `{"auto_accept":false}`, nil, 204, "auto abc false"},
		{"POST", "/api/trusted/abc", `{}`, nil, 400, ""},
		{"DELETE", "/api/trusted/abc", ``, nil, 204, "untrust abc"},
		{"DELETE", "/api/trusted/abc", ``, secure.ErrNotTrusted, 404, "untrust abc"},
		{"POST", "/api/phones", ``, nil, 201, "invite"},
		{"POST", "/api/phones", ``, phone.ErrGhost, 409, "invite"},
		{"POST", "/api/phones", ``, phone.ErrNoNetwork, 503, "invite"},
		{"DELETE", "/api/phones", ``, nil, 204, "end invite"},
		{"POST", "/api/phones/p1", `{"allow":true}`, nil, 204, "phone p1 true"},
		{"POST", "/api/phones/p1", `{}`, nil, 204, "phone p1 false"},
		{"DELETE", "/api/phones/p1", ``, phone.ErrNotFound, 404, "disconnect p1"},
	} {
		t.Run(tc.method+" "+tc.path+" "+tc.body, func(t *testing.T) {
			be := newFakeBackend(t)
			defer be.broker.Close()
			be.actionErr = tc.fail
			srv, err := NewServer(Config{Addr: "127.0.0.1:8080", AllowedPort: 8080}, be)
			if err != nil {
				t.Fatal(err)
			}
			send := func(header bool) int {
				req := httptest.NewRequest(tc.method, "http://127.0.0.1:8080"+tc.path, strings.NewReader(tc.body))
				req.Header.Set("Origin", "http://127.0.0.1:8080")
				req.Header.Set("Content-Type", "application/json")
				if header {
					req.Header.Set(security.ClientHeaderName, security.ClientHeaderValue)
				}
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				return rec.Code
			}
			// Another site's page can't send the header, so it can't pair or let a phone in.
			if got := send(false); got != http.StatusForbidden || len(be.actionCalls) != 0 {
				t.Fatalf("without the header = %d, calls %v", got, be.actionCalls)
			}
			if got := send(true); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
			var want []string
			if tc.call != "" {
				want = []string{tc.call}
			}
			if !slices.Equal(be.actionCalls, want) {
				t.Fatalf("calls = %v, want %v", be.actionCalls, want)
			}
		})
	}
}
