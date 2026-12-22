package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"lanshare/internal/desktop"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/transfer"
	"lanshare/internal/web"
)

// fakeShell records launches so tests never open a real window.
type fakeShell struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeShell) note(verb, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, verb+" "+filepath.Base(path))
	return nil
}
func (f *fakeShell) Open(p string) error       { return f.note("open", p) }
func (f *fakeShell) Reveal(p string) error     { return f.note("reveal", p) }
func (f *fakeShell) OpenFolder(p string) error { return f.note("folder", p) }
func (f *fakeShell) Delete(p string) (bool, error) {
	return true, os.Remove(p)
}

type batchPair struct {
	a, b   *Node
	shell  *fakeShell
	offers chan model.IncomingOffer
	done   chan model.TransferJob // finished receives on b
}

func startBatchPair(t *testing.T) batchPair {
	t.Helper()
	p := batchPair{
		shell:  &fakeShell{},
		offers: make(chan model.IncomingOffer, 16),
		done:   make(chan model.TransferJob, 16),
	}
	p.b = startTestNode(t, "Receiver", NodeOptions{
		Desktop: p.shell,
		// Later status changes of an offer are reported too; tests count new ones.
		OnOffer: func(o model.IncomingOffer) {
			if o.Status == model.OfferPending {
				p.offers <- o
			}
		},
		OnTransferDone: func(j model.TransferJob, _ model.HistoryRecord) {
			p.done <- j
		},
	})
	p.a = startTestNode(t, "Sender", NodeOptions{})
	return p
}

func (p batchPair) offer(t *testing.T) model.IncomingOffer {
	t.Helper()
	select {
	case o := <-p.offers:
		return o
	case <-time.After(20 * time.Second):
		t.Fatal("no offer arrived")
		return model.IncomingOffer{}
	}
}

func (p batchPair) received(t *testing.T) model.TransferJob {
	t.Helper()
	select {
	case j := <-p.done:
		return j
	case <-time.After(30 * time.Second):
		t.Fatal("a receive did not finish")
		return model.TransferJob{}
	}
}

func stage(t *testing.T, n *Node, files map[string][]byte, order ...string) []transfer.BatchSource {
	t.Helper()
	var out []transfer.BatchSource
	for i, rel := range order {
		name := string(rune('a'+i)) + "-" + filepath.Base(filepath.FromSlash(rel))
		if err := os.MkdirAll(n.Config().Dirs.Outbox, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(n.Config().Dirs.Outbox, name), files[rel], 0o644); err != nil {
			t.Fatal(err)
		}
		out = append(out, transfer.BatchSource{SourceRelPath: name, RelPath: rel})
	}
	return out
}

type batchResult struct {
	info model.BatchInfo
	err  error
}

func sendBatchAsync(p batchPair, files []transfer.BatchSource) <-chan batchResult {
	res := make(chan batchResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		_, info, err := (&nodeWebBackend{node: p.a}).StartPushBatch(ctx, "", loopbackAddr(p.b), files)
		res <- batchResult{info, err}
	}()
	return res
}

func postUI(t *testing.T, n *Node, path, contentType string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://"+n.UIAddr()+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(security.ClientHeaderName, security.ClientHeaderValue)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := (&http.Client{Timeout: 40 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func TestBatchArrivesAfterOneApprovalThenOpenAndReveal(t *testing.T) {
	p := startBatchPair(t)
	files := map[string][]byte{
		"trip/a.txt":            bytes.Repeat([]byte("alpha"), 40000),
		"trip/sub/deeper/b.bin": []byte("bravo"),
		"trip/sub/a.txt":        []byte("same name, other folder"),
		"trip/empty":            {},
		"trip/run.exe":          []byte("MZ"),
	}
	order := []string{"trip/a.txt", "trip/sub/deeper/b.bin", "trip/sub/a.txt", "trip/empty", "trip/run.exe"}

	// An existing folder of the same name must not be merged into.
	existing := filepath.Join(p.b.Config().Dirs.Downloads, "trip")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField(protocol.MultipartFieldPeerAddr, loopbackAddr(p.b))
	for _, rel := range order {
		_ = mw.WriteField(protocol.MultipartFieldPath, rel)
		w, _ := mw.CreateFormFile(protocol.MultipartFieldFile, filepath.Base(rel))
		_, _ = w.Write(files[rel])
	}
	_ = mw.Close()

	type reply struct {
		status int
		body   []byte
	}
	replies := make(chan reply, 1)
	go func() {
		status, data := postUI(t, p.a, "/api/transfers/push", mw.FormDataContentType(), &body)
		replies <- reply{status, data}
	}()

	offer := p.offer(t)
	if offer.BatchCount != len(order) || len(offer.BatchFiles) != len(order) || offer.BatchName != "trip" {
		t.Fatalf("offer = %+v", offer)
	}
	if _, err := p.b.AcceptOffer(context.Background(), offer.TransferID); err != nil {
		t.Fatalf("accept: %v", err)
	}
	var sent protocol.TransferActionResponse
	got := <-replies
	if err := json.Unmarshal(got.body, &sent); err != nil || got.status != http.StatusAccepted || sent.BatchID == "" {
		t.Fatalf("push = %d %s", got.status, got.body)
	}
	for range order {
		if j := p.received(t); j.State != model.StateCompleted || !j.Verified {
			t.Fatalf("receive = %+v", j)
		}
	}
	select {
	case o := <-p.offers:
		t.Fatalf("asked a second time: %+v", o)
	default:
	}

	if left, _ := os.ReadDir(existing); len(left) != 0 {
		t.Fatalf("existing folder was written into: %v", left)
	}
	records, err := p.b.History().List(context.Background())
	if err != nil || len(records) != len(order) {
		t.Fatalf("history = %d records, %v", len(records), err)
	}
	ids := map[string]string{}
	for _, r := range records {
		if r.BatchID != sent.BatchID || r.FilePath == "" {
			t.Fatalf("record = %+v", r)
		}
		saved := filepath.Join(p.b.Config().Dirs.Downloads, filepath.FromSlash(r.FilePath))
		data, err := os.ReadFile(saved)
		if err != nil {
			t.Fatal(err)
		}
		rel := order[r.BatchIndex-1]
		if sha256.Sum256(data) != sha256.Sum256(files[rel]) {
			t.Fatalf("%s: content differs", rel)
		}
		if motw, err := os.ReadFile(saved + ":Zone.Identifier"); err != nil || !bytes.Contains(motw, []byte("ZoneId=3")) {
			t.Fatalf("%s: mark of the web = %q %v", rel, motw, err)
		}
		ids[rel] = r.TransferID
	}

	action := func(id, verb string) (int, string) {
		status, data := postUI(t, p.b, "/api/history/"+id+"/"+verb, "", nil)
		return status, string(data)
	}
	if status, data := action(ids["trip/a.txt"], "open"); status != http.StatusOK {
		t.Fatalf("open = %d %s", status, data)
	}
	if status, data := action(ids["trip/run.exe"], "open"); status != http.StatusForbidden || !bytes.Contains([]byte(data), []byte("OPEN_BLOCKED")) {
		t.Fatalf("open exe = %d %s", status, data)
	}
	if status, data := action(ids["trip/run.exe"], "reveal"); status != http.StatusOK {
		t.Fatalf("reveal = %d %s", status, data)
	}
	if status, _ := action("nope", "open"); status != http.StatusNotFound {
		t.Fatalf("unknown id = %d", status)
	}
	if want := []string{"open a.txt", "reveal run.exe"}; !slices.Equal(p.shell.calls, want) {
		t.Fatalf("shell calls = %v", p.shell.calls)
	}
}

func makeJunction(link, target string) error {
	out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.FromSlash(link), filepath.FromSlash(target)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("mklink %s -> %s: %w: %s", link, target, err, out)
	}
	return nil
}

func TestOpenRefusesRecordsOutsideDownloads(t *testing.T) {
	shell := &fakeShell{}
	n := startTestNode(t, "Solo", NodeOptions{Desktop: shell})
	downloads := n.Config().Dirs.Downloads
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	up, err := filepath.Rel(downloads, filepath.Join(outside, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{"up": filepath.ToSlash(up), "gone": "gone.txt"}
	// A junction inside downloads that leads outside must be followed and refused.
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := makeJunction(filepath.Join(downloads, "link"), outside); err != nil {
		t.Logf("no junction on this machine: %v", err)
	} else {
		paths["junction"] = "link/secret.txt"
	}
	for id, rel := range paths {
		rec := model.HistoryRecord{TransferID: id, Direction: model.DirectionRecv, State: model.StateCompleted, FilePath: rel}
		if err := n.History().Append(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}
	backend := &nodeWebBackend{node: n}
	for id := range paths {
		for _, err := range []error{backend.OpenReceived(context.Background(), id), backend.RevealReceived(context.Background(), id)} {
			want := security.ErrPathEscape
			if id == "gone" {
				want = desktop.ErrFileMissing
			}
			if !errors.Is(err, want) && !(id == "up" && errors.Is(err, security.ErrInvalidPath)) {
				t.Fatalf("%s: err = %v, want %v", id, err, want)
			}
		}
	}
	sent := model.HistoryRecord{TransferID: "sent", Direction: model.DirectionSend, State: model.StateCompleted, FilePath: "a.txt"}
	if err := n.History().Append(context.Background(), sent); err != nil {
		t.Fatal(err)
	}
	if err := backend.OpenReceived(context.Background(), "sent"); !errors.Is(err, web.ErrNotFound) {
		t.Fatalf("outbound record: %v", err)
	}
	if len(shell.calls) != 0 {
		t.Fatalf("shell was called: %v", shell.calls)
	}
}

func TestBatchRejectAndSenderCancel(t *testing.T) {
	p := startBatchPair(t)
	files := map[string][]byte{"x/1": []byte("1"), "x/2": []byte("2")}

	res := sendBatchAsync(p, stage(t, p.a, files, "x/1", "x/2"))
	offer := p.offer(t)
	if _, err := p.b.RejectOffer(offer.TransferID, "no thanks"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	<-res

	res = sendBatchAsync(p, stage(t, p.a, files, "x/1", "x/2"))
	offer = p.offer(t)
	if err := p.a.Supervisor().CancelBatch(offer.BatchID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	<-res

	time.Sleep(500 * time.Millisecond)
	select {
	case o := <-p.offers:
		t.Fatalf("a queued file was still offered: %+v", o)
	default:
	}
	var found []string
	_ = filepath.WalkDir(p.b.Config().Dirs.Downloads, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, path)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("files written after reject and cancel: %v", found)
	}
}

func TestBatchOneFailedFileDoesNotStopTheRest(t *testing.T) {
	p := startBatchPair(t)
	files := map[string][]byte{"m/1": []byte("one"), "m/2": []byte("two"), "m/3": []byte("three")}
	sources := stage(t, p.a, files, "m/1", "m/2", "m/3")
	res := sendBatchAsync(p, sources)
	offer := p.offer(t)
	if err := os.Remove(filepath.Join(p.a.Config().Dirs.Outbox, sources[1].SourceRelPath)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.b.AcceptOffer(context.Background(), offer.TransferID); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if r := <-res; r.err != nil {
		t.Fatalf("push: %v", r.err)
	}
	for range 2 {
		if j := p.received(t); j.State != model.StateCompleted {
			t.Fatalf("receive = %+v", j)
		}
	}
	for _, rel := range []string{"m/1", "m/3"} {
		data, err := os.ReadFile(filepath.Join(p.b.Config().Dirs.Downloads, filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(data, files[rel]) {
			t.Fatalf("%s: %q %v", rel, data, err)
		}
	}
}

// rawOffer plays a hand-written sender: HELLO as peerID, then one PUSH_OFFER.
func rawOffer(t *testing.T, to *Node, peerID string, msg protocol.PushOfferMsg) <-chan transfer.OfferDecision {
	t.Helper()
	conn := dialAs(t, peerID, loopbackAddr(to))
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	hello := protocol.HelloMsg{PeerID: peerID, Name: "Raw", TCPPort: 1, Version: protocol.ProtocolVersion}
	if _, err := transfer.ExchangeHello(context.Background(), conn, hello); err != nil {
		t.Fatalf("hello: %v", err)
	}
	msg.SenderID, msg.SenderName = peerID, "Raw"
	out := make(chan transfer.OfferDecision, 1)
	go func() {
		defer close(out)
		dec, err := transfer.SendPushOffer(context.Background(), conn, msg, 10*time.Second)
		_ = conn.Close()
		if err == nil {
			out <- dec
		}
	}()
	return out
}

func fileOffer(id, rel string, size int64, batch protocol.BatchOffer) protocol.PushOfferMsg {
	return protocol.PushOfferMsg{
		TransferID: id,
		File:       protocol.FileMeta{Name: filepath.Base(rel), RelPath: rel, Size: size},
		Batch:      &batch,
	}
}

func TestBatchTokenRefusals(t *testing.T) {
	p := startBatchPair(t)
	manifest := []protocol.BatchFile{{RelPath: "d/a", Size: 3}, {RelPath: "d/b", Size: 4}}
	batchID := model.MustNewUUID()

	// Unsafe manifest paths are refused before anyone is asked.
	for _, bad := range []string{"../x", "d/../../x", `C:\x`, "d/CON", "d/a:stream", "d/dot.", "/abs"} {
		dec := <-rawOffer(t, p.b, "peer-one", fileOffer(model.MustNewUUID(), "d/a", 3, protocol.BatchOffer{
			ID:         model.MustNewUUID(),
			Files:      []protocol.BatchFile{{RelPath: "d/a", Size: 3}, {RelPath: bad, Size: 1}},
			TotalBytes: 4,
		}))
		if dec.Accepted {
			t.Fatalf("manifest with %q accepted", bad)
		}
	}
	if len(p.offers) != 0 {
		t.Fatal("an unsafe manifest reached the user")
	}

	first := rawOffer(t, p.b, "peer-one", fileOffer(model.MustNewUUID(), "d/a", 3, protocol.BatchOffer{ID: batchID, Files: manifest, TotalBytes: 7}))
	offer := p.offer(t)
	if _, err := p.b.AcceptOffer(context.Background(), offer.TransferID); err != nil {
		t.Fatalf("accept: %v", err)
	}
	dec := <-first
	if !dec.Accepted || len(dec.BatchToken) < 32 {
		t.Fatalf("first answer = %+v", dec)
	}
	token := dec.BatchToken
	good := protocol.BatchOffer{ID: batchID, Token: token}

	refused := []struct {
		name  string
		peer  string
		offer protocol.PushOfferMsg
	}{
		{"forged token", "peer-one", fileOffer(model.MustNewUUID(), "d/b", 4, protocol.BatchOffer{ID: batchID, Token: "forged"})},
		{"unknown batch", "peer-one", fileOffer(model.MustNewUUID(), "d/b", 4, protocol.BatchOffer{ID: model.MustNewUUID(), Token: token})},
		{"changed size", "peer-one", fileOffer(model.MustNewUUID(), "d/b", 5, good)},
		{"outside manifest", "peer-one", fileOffer(model.MustNewUUID(), "d/c", 4, good)},
		{"traversal", "peer-one", fileOffer(model.MustNewUUID(), "../b", 4, good)},
		{"other peer", "peer-two", fileOffer(model.MustNewUUID(), "d/b", 4, good)},
	}
	for _, c := range refused {
		// A refusal may be a REJECT or an error frame; it must never be an accept.
		if dec := <-rawOffer(t, p.b, c.peer, c.offer); dec.Accepted {
			t.Fatalf("%s: accepted", c.name)
		}
	}
	if len(p.offers) != 0 {
		t.Fatal("a refused batch file raised a new offer")
	}

	if err := p.b.Supervisor().CancelBatch(batchID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	after := <-rawOffer(t, p.b, "peer-one", fileOffer(model.MustNewUUID(), "d/b", 4, good))
	if after.Accepted || after.Reason != "BATCH_CANCELLED" {
		t.Fatalf("after cancel = %+v", after)
	}
}
