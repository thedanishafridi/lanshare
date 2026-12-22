package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lanshare/internal/model"
)

const iPhoneUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15"

// testPhone is a phone's browser: it keeps cookies and sends what phone.js sends.
type testPhone struct {
	t    *testing.T
	http *http.Client
	base string
}

func (p *testPhone) do(method, path string, body io.Reader, edit ...func(*http.Request)) (int, string) {
	p.t.Helper()
	req, err := http.NewRequest(method, p.base+path, body)
	if err != nil {
		return 0, err.Error()
	}
	req.Header.Set("User-Agent", iPhoneUA)
	req.Header.Set("X-LANShare-Phone", "1")
	for _, fn := range edit {
		fn(req)
	}
	res, err := p.http.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer func() { _ = res.Body.Close() }()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data)
}

func (p *testPhone) join(code string) (int, string) {
	return p.do("POST", "/join", strings.NewReader(fmt.Sprintf(`{"code":%q}`, code)))
}

// scan shows a code on n and returns a phone at its address plus the code.
func scan(t *testing.T, n *Node) (*testPhone, string) {
	t.Helper()
	st, err := n.phoneGate().Invite()
	if err != nil {
		t.Fatal(err)
	}
	base, code, ok := strings.Cut(st.Invite.URL, "/#")
	if !ok {
		t.Fatalf("no code in %q", st.Invite.URL)
	}
	jar, _ := cookiejar.New(nil)
	return &testPhone{t: t, http: &http.Client{Jar: jar, Timeout: 20 * time.Second}, base: base}, code
}

// answerPhone answers the next phone that asks.
func answerPhone(t *testing.T, n *Node, allow bool) {
	t.Helper()
	go func() {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if a := n.phoneState().Asking; a != nil {
				_ = n.phoneGate().Answer(a.ID, allow)
				return
			}
		}
	}()
}

func connectPhone(t *testing.T, n *Node) *testPhone {
	t.Helper()
	p, code := scan(t, n)
	answerPhone(t, n, true)
	if status, body := p.join(code); status != http.StatusOK || !strings.Contains(body, `"computer":"Receiver"`) {
		t.Fatalf("join = %d %s", status, body)
	}
	return p
}

func (p *testPhone) offer(files ...model.BatchFile) (status int, id string) {
	p.t.Helper()
	body, _ := json.Marshal(map[string]any{"files": files})
	status, reply := p.do("POST", "/send", bytes.NewReader(body))
	var got struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(reply), &got)
	return status, got.ID
}

func TestPhoneSendsAndTakesFiles(t *testing.T) {
	pair := startBatchPair(t)
	n := pair.b
	if err := os.WriteFile(filepath.Join(n.cfg.Dirs.Shared, "menu.html"), []byte("<script>1</script>"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := connectPhone(t, n)
	if got := n.phoneState().Phones; len(got) != 1 || got[0].Name != "iPhone" {
		t.Fatalf("phones = %+v", got)
	}

	var header http.Header
	status, body := p.do("GET", "/shared/menu.html", nil)
	if status != http.StatusOK || body != "<script>1</script>" {
		t.Fatalf("download = %d %q", status, body)
	}
	if res, err := p.http.Get(p.base + "/shared/menu.html"); err == nil {
		header = res.Header
		_ = res.Body.Close()
	}
	if !strings.HasPrefix(header.Get("Content-Disposition"), "attachment") || header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("a shared page would open instead of download: %v", header)
	}

	// Two photos with the same name, the way iPhones send them, through the usual dialog.
	one, two := bytes.Repeat([]byte("a"), 9<<20), []byte("second")
	go func() {
		o := pair.offer(t)
		if o.SenderName != "iPhone" || o.BatchCount != 2 {
			t.Errorf("offer = %+v", o)
		}
		_, _ = n.Supervisor().AcceptOffer(context.Background(), o.TransferID)
	}()
	status, id := p.offer(model.BatchFile{Name: "image.jpg", Size: int64(len(one))}, model.BatchFile{Name: "image.jpg", Size: int64(len(two))})
	if status != http.StatusOK {
		t.Fatalf("offer = %d", status)
	}
	for i, data := range [][]byte{one, two} {
		if status, body := p.do("PUT", fmt.Sprintf("/send/%s/%d", id, i), bytes.NewReader(data)); status != http.StatusNoContent {
			t.Fatalf("file %d = %d %s", i, status, body)
		}
		job := pair.received(t)
		if job.State != model.StateCompleted || job.Verified {
			t.Fatalf("job %d = %+v, want completed and not marked verified", i, job)
		}
		if got, err := os.ReadFile(filepath.Join(n.cfg.Dirs.Downloads, job.FilePath)); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("file %d on disk differs (%d bytes, %v)", i, len(got), err)
		}
	}
	if status, _ := p.do("PUT", "/send/"+id+"/0", bytes.NewReader(one)); status == http.StatusNoContent {
		t.Fatal("a file was accepted twice")
	}
	recs, err := n.history.List(context.Background())
	if err != nil || len(recs) != 2 {
		t.Fatalf("history = %d records, %v", len(recs), err)
	}
}

func TestPhoneCodeWorksOnceAndNeedsAYes(t *testing.T) {
	n := startTestNode(t, "Receiver", NodeOptions{})

	p, code := scan(t, n)
	if status, _ := p.join("AAAAAAAAAAAAAAAAAAAAAA"); status != http.StatusGone {
		t.Fatalf("wrong code = %d", status)
	}
	answerPhone(t, n, false)
	if status, _ := p.join(code); status != http.StatusForbidden {
		t.Fatalf("declined = %d", status)
	}
	if status, _ := p.do("GET", "/session", nil); status == http.StatusOK {
		t.Fatal("a declined phone got a session")
	}

	p, code = scan(t, n)
	answerPhone(t, n, true)
	if status, _ := p.join(code); status != http.StatusOK {
		t.Fatalf("allowed = %d", status)
	}
	if status, _ := p.join(code); status != http.StatusGone {
		t.Fatalf("second use of a code = %d", status)
	}

	// A new code replaces the old one, and guessing takes it away.
	other, old := scan(t, n)
	_, fresh := scan(t, n)
	if status, _ := other.join(old); status != http.StatusGone {
		t.Fatalf("replaced code = %d", status)
	}
	for range 10 {
		other.join("guess")
	}
	if status, _ := other.join(fresh); status != http.StatusGone {
		t.Fatalf("code after ten guesses = %d", status)
	}
}

func TestPhoneEntranceRefusesStrangers(t *testing.T) {
	n := startTestNode(t, "Receiver", NodeOptions{})
	if err := os.WriteFile(filepath.Join(n.cfg.Dirs.Root, "secret.txt"), []byte("no"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := connectPhone(t, n)

	stranger := &testPhone{t: t, http: &http.Client{Timeout: 5 * time.Second}, base: p.base}
	for _, path := range []string{"/session", "/shared/secret.txt"} {
		if status, _ := stranger.do("GET", path, nil); status != http.StatusUnauthorized {
			t.Errorf("GET %s without a session = %d", path, status)
		}
	}
	for _, path := range []string{"/shared/..%2fsecret.txt", "/shared/..%5csecret.txt", "/shared/%2e%2e/secret.txt", "/shared/C:%5cWindows%5cwin.ini"} {
		if status, body := p.do("GET", path, nil); status == http.StatusOK && !strings.Contains(body, "<!doctype") {
			t.Errorf("GET %s = %d %q", path, status, body)
		}
	}
	// None of the control UI's routes exist here.
	for _, path := range []string{"/api/state", "/api/events", "/api/history"} {
		if status, _ := p.do("GET", path, nil); status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, status)
		}
	}
	if status, _ := p.do("GET", "/session", nil, func(r *http.Request) { r.Host = "evil.example" }); status != http.StatusForbidden {
		t.Errorf("another Host = %d", status)
	}
	if status, _ := p.do("POST", "/leave", nil, func(r *http.Request) { r.Header.Del("X-LANShare-Phone") }); status != http.StatusForbidden {
		t.Errorf("post without the header = %d", status)
	}
}

func TestPhoneUploadStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(n *Node, job model.TransferJob)
		want model.TransferState
	}{
		{"cancelled here", func(n *Node, j model.TransferJob) { n.CancelTransfer(j.TransferID) }, model.StateCancelled},
		{"disconnected", func(n *Node, _ model.TransferJob) { _ = n.phoneGate().Disconnect(n.phoneState().Phones[0].ID) }, model.StateFailed},
		{"ghost mode", func(n *Node, _ model.TransferJob) { _ = n.SetGhost(true) }, model.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := startBatchPair(t)
			n := pair.b
			p := connectPhone(t, n)
			go func() { _, _ = n.Supervisor().AcceptOffer(context.Background(), pair.offer(t).TransferID) }()
			status, id := p.offer(model.BatchFile{Name: "clip.mov", Size: 50 << 20})
			if status != http.StatusOK {
				t.Fatalf("offer = %d", status)
			}
			// The body stops halfway and stays open, so only the interrupt can end the read.
			r, w := io.Pipe()
			defer func() { _ = w.Close() }()
			go func() { _, _ = w.Write(make([]byte, 6<<20)) }()
			go p.do("PUT", "/send/"+id+"/0", r, func(req *http.Request) { req.ContentLength = 50 << 20 })
			var job model.TransferJob
			eventually(t, "the upload to start", func() bool {
				for _, j := range n.Store().TransfersSnapshot() {
					job = j
				}
				return job.BytesTransferred > 0
			})
			began := time.Now()
			tc.stop(n, job)
			if got := pair.received(t); got.State != tc.want {
				t.Fatalf("state = %s (%s), want %s", got.State, got.Error, tc.want)
			}
			if took := time.Since(began); took > 5*time.Second {
				t.Fatalf("stopping took %s", took)
			}
			left, _ := filepath.Glob(filepath.Join(n.cfg.Dirs.Downloads, "clip.mov*"))
			if len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

func TestPhoneEntranceClosesWhenUnused(t *testing.T) {
	n := startTestNode(t, "Receiver", NodeOptions{})
	p, _ := scan(t, n)
	if status, _ := p.do("GET", "/", nil); status != http.StatusOK {
		t.Fatalf("page = %d", status)
	}
	n.phoneGate().EndInvite()
	p.http.CloseIdleConnections()
	eventually(t, "the entrance to close", func() bool {
		status, _ := p.do("GET", "/", nil)
		return status == 0
	})
	if err := n.SetGhost(true); err != nil {
		t.Fatal(err)
	}
	if _, err := n.phoneGate().Invite(); err == nil {
		t.Fatal("ghost mode let a phone be invited")
	}
}
