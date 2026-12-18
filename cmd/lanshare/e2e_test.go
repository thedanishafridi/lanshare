package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lanshare/internal/app"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
)

var (
	e2eBinPath string
	e2eTmpDir  string
)

// TestMain builds the real lanshare binary once into a temp directory and cleans it up on exit.
func TestMain(m *testing.M) {
	var err error
	e2eTmpDir, err = os.MkdirTemp("", "lanshare-e2e-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "TestMain MkdirTemp failed: %v\n", err)
		os.Exit(1)
	}

	e2eBinPath = filepath.Join(e2eTmpDir, "lanshare-test.exe")
	buildCmd := exec.Command("go", "build", "-o", e2eBinPath, ".")
	if out, buildErr := buildCmd.CombinedOutput(); buildErr != nil {
		fmt.Fprintf(os.Stderr, "TestMain go build failed: %v\n%s\n", buildErr, string(out))
		_ = os.RemoveAll(e2eTmpDir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(e2eTmpDir)
	os.Exit(code)
}

type runningBinaryNode struct {
	name    string
	dataDir string
	cmd     *exec.Cmd
	rt      app.RuntimeInfo
	stderr  bytes.Buffer
}

func startBinaryNode(t *testing.T, name string, peers ...string) *runningBinaryNode {
	t.Helper()
	dataDir := t.TempDir()

	args := []string{
		"--port", "0",
		"--discovery-port", "0",
		"--ui-addr", "127.0.0.1:0",
		"--data-dir", dataDir,
		"--name", name,
	}
	for _, p := range peers {
		args = append(args, "--peer", p)
	}

	cmd := exec.Command(e2eBinPath, args...)
	cmd.Env = append(os.Environ(),
		"LANSHARE_BIND_HOST=127.0.0.1",
		"LANSHARE_DISABLE_IFACE_BROADCAST=1",
	)

	node := &runningBinaryNode{
		name:    name,
		dataDir: dataDir,
		cmd:     cmd,
	}
	cmd.Stderr = &node.stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s binary: %v", name, err)
	}

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	runtimeFile := filepath.Join(dataDir, "runtime.json")
	pollUntil(t, 10*time.Second, 25*time.Millisecond, fmt.Sprintf("%s runtime.json ready", name), func() bool {
		raw, err := os.ReadFile(runtimeFile)
		if err != nil {
			return false
		}
		var rt app.RuntimeInfo
		if err := json.Unmarshal(raw, &rt); err != nil {
			return false
		}
		if rt.TCPPort <= 0 || rt.UIAddr == "" || rt.PeerID == "" {
			return false
		}
		node.rt = rt
		return true
	})

	return node
}

func pollUntil(t *testing.T, timeout, interval time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for: %s", timeout, desc)
		}
		<-ticker.C
	}
}

// testHTTPClient bounds every non-streaming request so a hung node fails the test
// instead of blocking it until the package timeout. SSE requests use their own context.
var testHTTPClient = &http.Client{Timeout: 60 * time.Second}

func getState(t *testing.T, uiAddr string) protocol.StateResponse {
	t.Helper()
	resp, err := testHTTPClient.Get("http://" + uiAddr + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state (%s): %v", uiAddr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /api/state status=%d body=%s", resp.StatusCode, string(b))
	}
	var st protocol.StateResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	return st
}

func getHistory(t *testing.T, uiAddr string) []model.HistoryRecord {
	t.Helper()
	resp, err := testHTTPClient.Get("http://" + uiAddr + "/api/history")
	if err != nil {
		t.Fatalf("GET /api/history (%s): %v", uiAddr, err)
	}
	defer resp.Body.Close()
	var hr protocol.HistoryResponse
	if err := json.NewDecoder(resp.Body).Decode(&hr); err != nil {
		t.Fatalf("decode /api/history: %v", err)
	}
	return hr.Records
}

func postJSON(t *testing.T, url string, payload any) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal json: %v", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		t.Fatalf("NewRequest(%s): %v", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-LANShare-Client", "1")
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	rawBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, rawBody
}

func postMultipartPush(t *testing.T, uiAddr, peerID, peerAddr, fileName string, content []byte) (int, protocol.TransferActionResponse) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField(protocol.MultipartFieldPeerID, peerID)
	_ = mw.WriteField(protocol.MultipartFieldPeerAddr, peerAddr)
	pw, err := mw.CreateFormFile(protocol.MultipartFieldFile, fileName)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := pw.Write(content); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, "http://"+uiAddr+"/api/transfers/push", &buf)
	if err != nil {
		t.Fatalf("NewRequest(push): %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-LANShare-Client", "1")
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/transfers/push: %v", err)
	}
	defer resp.Body.Close()
	var out protocol.TransferActionResponse
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestE2ETwoCompiledNodesPullPushAcceptRejectAndSSE(t *testing.T) {
	nodeB := startBinaryNode(t, "E2E-Node-B")
	addrB := fmt.Sprintf("127.0.0.1:%d", nodeB.rt.TCPPort)

	// Stage shared file on Node B before listing & pulling.
	pullPayload := bytes.Repeat([]byte("e2e-pull-payload-0123456789abcdef"), 5500) // ~181 KiB
	wantPullSHA := sha256HexBytes(pullPayload)
	sharedPath := filepath.Join(nodeB.dataDir, "shared", "docs", "hello.bin")
	if err := os.MkdirAll(filepath.Dir(sharedPath), 0o755); err != nil {
		t.Fatalf("mkdir shared/docs: %v", err)
	}
	if err := os.WriteFile(sharedPath, pullPayload, 0o644); err != nil {
		t.Fatalf("write shared hello.bin: %v", err)
	}

	// Start Node A linked directly to Node B via --peer.
	nodeA := startBinaryNode(t, "E2E-Node-A", addrB)

	// 1. Open SSE stream on Node A (/api/events without custom headers) and verify initial snapshot.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, "http://"+nodeA.rt.UIAddr+"/api/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", sseResp.StatusCode)
	}

	sseEventsCh := make(chan protocol.SSEEvent, 64)
	go func() {
		defer close(sseEventsCh)
		r := bufio.NewReader(sseResp.Body)
		var sb strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if line == "\n" || line == "\r\n" {
				if sb.Len() > 0 {
					if ev, parseErr := protocol.ParseSSE(sb.String()); parseErr == nil {
						sseEventsCh <- ev
					}
					sb.Reset()
				}
				continue
			}
			sb.WriteString(line)
		}
	}()

	select {
	case ev := <-sseEventsCh:
		if ev.Event != protocol.SSESnapshot {
			t.Fatalf("first SSE event = %q, want snapshot", ev.Event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial SSE snapshot")
	}

	// 2. Verify /api/state lists the --peer target and browse Node B's shared/ via HELLO + LIST_REQ/LIST_RESP.
	stA := getState(t, nodeA.rt.UIAddr)
	if len(stA.Peers) != 1 {
		t.Fatalf("expected 1 manual peer on Node A, got %+v", stA.Peers)
	}
	peerB := stA.Peers[0]

	filesResp, err := testHTTPClient.Get("http://" + nodeA.rt.UIAddr + "/api/peers/" + peerB.ID + "/files")
	if err != nil {
		t.Fatalf("GET /api/peers/{id}/files: %v", err)
	}
	var pf protocol.PeerFilesResponse
	_ = json.NewDecoder(filesResp.Body).Decode(&pf)
	_ = filesResp.Body.Close()
	if filesResp.StatusCode != http.StatusOK || pf.PeerName != "E2E-Node-B" || len(pf.Files) != 1 || pf.Files[0].RelPath != "docs/hello.bin" {
		t.Fatalf("unexpected file listing via HELLO+LIST: status=%d resp=%+v", filesResp.StatusCode, pf)
	}

	// 3. PULL docs/hello.bin from Node B -> verify SHA-256, WorkerPID, /api/history, and SSE transfer_done.
	pullResp, pullBody := postJSON(t, "http://"+nodeA.rt.UIAddr+"/api/transfers/pull", protocol.PullTransferRequest{
		PeerID:   peerB.ID,
		PeerAddr: addrB,
		RelPath:  "docs/hello.bin",
	})
	if pullResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/transfers/pull status=%d body=%s", pullResp.StatusCode, string(pullBody))
	}
	var pullAction protocol.TransferActionResponse
	_ = json.Unmarshal(pullBody, &pullAction)

	pollUntil(t, 15*time.Second, 50*time.Millisecond, "PULL completed in Node A history", func() bool {
		for _, rec := range getHistory(t, nodeA.rt.UIAddr) {
			if rec.TransferID == pullAction.TransferID && rec.State == model.StateCompleted {
				if !rec.Verified || rec.SHA256 != wantPullSHA || rec.WorkerPID <= 0 {
					t.Errorf("PULL history record missing integrity/PID: %+v", rec)
				}
				return true
			}
		}
		return false
	})

	gotPullBytes, err := os.ReadFile(filepath.Join(nodeA.dataDir, "downloads", "hello.bin"))
	if err != nil || !bytes.Equal(gotPullBytes, pullPayload) {
		t.Fatalf("downloaded PULL file mismatch (err=%v)", err)
	}

	// Confirm SSE stream delivered transfer_done for the completed PULL.
	gotSSEDone := false
	sseDeadline := time.After(5 * time.Second)
	for !gotSSEDone {
		select {
		case ev := <-sseEventsCh:
			if ev.Event == protocol.SSETransferDone && strings.Contains(string(ev.Data), pullAction.TransferID) {
				gotSSEDone = true
			}
		case <-sseDeadline:
			t.Fatal("timed out waiting for SSE transfer_done event")
		}
	}

	// 4. PUSH + REJECT: Node A offers reject_me.bin, Node B rejects via POST /api/offers/{id}/reject.
	rejectDone := make(chan struct{})
	go func() {
		defer close(rejectDone)
		code, _ := postMultipartPush(t, nodeA.rt.UIAddr, peerB.ID, addrB, "reject_me.bin", []byte("please reject this"))
		if code == http.StatusAccepted {
			t.Errorf("expected rejected push not to return 202 Accepted")
		}
	}()

	var rejectOfferID string
	pollUntil(t, 10*time.Second, 40*time.Millisecond, "incoming reject_me.bin offer on Node B", func() bool {
		stB := getState(t, nodeB.rt.UIAddr)
		for _, o := range stB.Offers {
			if o.FileName == "reject_me.bin" && o.Status == model.OfferPending {
				rejectOfferID = o.TransferID
				return true
			}
		}
		return false
	})

	rejResp, rejBody := postJSON(t, "http://"+nodeB.rt.UIAddr+"/api/offers/"+rejectOfferID+"/reject", nil)
	if rejResp.StatusCode != http.StatusOK {
		t.Fatalf("POST reject status=%d body=%s", rejResp.StatusCode, string(rejBody))
	}
	<-rejectDone

	pollUntil(t, 10*time.Second, 50*time.Millisecond, "rejected PUSH recorded as cancelled on Node A", func() bool {
		for _, rec := range getHistory(t, nodeA.rt.UIAddr) {
			if rec.FileName == "reject_me.bin" && rec.State == model.StateCancelled {
				return true
			}
		}
		return false
	})

	// 5. PUSH + ACCEPT: Node A offers accept_me.bin (~160 KiB), Node B accepts via POST /api/offers/{id}/accept.
	pushPayload := bytes.Repeat([]byte("e2e-push-accept-payload-9876543210"), 4800)
	wantPushSHA := sha256HexBytes(pushPayload)

	pushResultCh := make(chan protocol.TransferActionResponse, 1)
	go func() {
		code, res := postMultipartPush(t, nodeA.rt.UIAddr, peerB.ID, addrB, "accept_me.bin", pushPayload)
		if code != http.StatusAccepted {
			t.Errorf("expected 202 Accepted on accepted push, got %d", code)
		}
		pushResultCh <- res
	}()

	var acceptOfferID string
	pollUntil(t, 10*time.Second, 40*time.Millisecond, "incoming accept_me.bin offer on Node B", func() bool {
		stB := getState(t, nodeB.rt.UIAddr)
		for _, o := range stB.Offers {
			if o.FileName == "accept_me.bin" && o.Status == model.OfferPending {
				acceptOfferID = o.TransferID
				return true
			}
		}
		return false
	})

	accResp, accBody := postJSON(t, "http://"+nodeB.rt.UIAddr+"/api/offers/"+acceptOfferID+"/accept", nil)
	if accResp.StatusCode != http.StatusOK {
		t.Fatalf("POST accept status=%d body=%s", accResp.StatusCode, string(accBody))
	}
	pushAction := <-pushResultCh

	pollUntil(t, 15*time.Second, 50*time.Millisecond, "PUSH completed on Node A and Node B", func() bool {
		var aOK, bOK bool
		for _, rec := range getHistory(t, nodeA.rt.UIAddr) {
			if rec.TransferID == pushAction.TransferID && rec.State == model.StateCompleted && rec.SHA256 == wantPushSHA {
				aOK = true
			}
		}
		for _, rec := range getHistory(t, nodeB.rt.UIAddr) {
			if rec.TransferID == acceptOfferID && rec.State == model.StateCompleted && rec.Verified && rec.SHA256 == wantPushSHA {
				bOK = true
			}
		}
		return aOK && bOK
	})

	gotPushBytes, err := os.ReadFile(filepath.Join(nodeB.dataDir, "downloads", "accept_me.bin"))
	if err != nil || !bytes.Equal(gotPushBytes, pushPayload) {
		t.Fatalf("received PUSH file mismatch (err=%v)", err)
	}
}

func TestE2EFaultInjectionKillSenderWorkerRetryResumeAndVerifySHA256(t *testing.T) {
	nodeB := startBinaryNode(t, "Fault-Sender-B")
	addrB := fmt.Sprintf("127.0.0.1:%d", nodeB.rt.TCPPort)
	nodeA := startBinaryNode(t, "Fault-Receiver-A", addrB)

	// 16 MiB (256 x 64 KiB chunks) ensures enough streaming duration on local loopback
	// to deterministically observe streamed bytes + active sender WorkerPID and kill it mid-flight.
	const fileSize = 16 << 20
	payload := make([]byte, fileSize)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}
	wantSHA := sha256HexBytes(payload)

	sharedFile := filepath.Join(nodeB.dataDir, "shared", "fault_stream.bin")
	if err := os.WriteFile(sharedFile, payload, 0o644); err != nil {
		t.Fatalf("write shared fault_stream.bin: %v", err)
	}

	stA := getState(t, nodeA.rt.UIAddr)
	if len(stA.Peers) != 1 {
		t.Fatalf("expected 1 peer on Node A, got %+v", stA.Peers)
	}
	peerB := stA.Peers[0]

	// Start PULL on Node A.
	pullResp, pullBody := postJSON(t, "http://"+nodeA.rt.UIAddr+"/api/transfers/pull", protocol.PullTransferRequest{
		PeerID:   peerB.ID,
		PeerAddr: addrB,
		RelPath:  "fault_stream.bin",
	})
	if pullResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST pull status=%d body=%s", pullResp.StatusCode, string(pullBody))
	}
	var pullAction protocol.TransferActionResponse
	_ = json.Unmarshal(pullBody, &pullAction)
	tid := pullAction.TransferID

	// Poll /api/state until real bytes have streamed into .part AND we have Node B's active sender WorkerPID.
	var killedSenderPID int
	var bytesAtKill int64
	pollUntil(t, 15*time.Second, 15*time.Millisecond, "bytes streamed and active sender WorkerPID visible in /api/state", func() bool {
		aState := getState(t, nodeA.rt.UIAddr)
		var streamed int64
		for _, j := range aState.Transfers {
			if j.TransferID == tid {
				streamed = j.BytesTransferred
				if j.State == model.StateCompleted {
					t.Fatalf("transfer finished before fault injection could kill sender worker (size=%d)", fileSize)
				}
			}
		}
		if streamed <= 0 {
			return false
		}

		bState := getState(t, nodeB.rt.UIAddr)
		for _, j := range bState.Transfers {
			if j.TransferID == tid && j.Direction == model.DirectionSend && j.WorkerPID > 0 && !j.State.IsTerminal() {
				killedSenderPID = j.WorkerPID
				bytesAtKill = streamed
				return true
			}
		}
		return false
	})

	// Fault injection: abruptly kill Node B's active sender worker OS process!
	proc, err := os.FindProcess(killedSenderPID)
	if err != nil {
		t.Fatalf("FindProcess(senderPID=%d): %v", killedSenderPID, err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("Kill(senderPID=%d): %v", killedSenderPID, err)
	}
	t.Logf("killed active sender worker PID=%d after %d/%d bytes streamed", killedSenderPID, bytesAtKill, fileSize)

	// Verify parent reaps non-zero exit, retries with backoff, resumes from .part offset,
	// and completes the SAME TransferID with matching final SHA-256!
	// The kill-retry-backoff-resume cycle takes 24-28 s on a laptop; 90 s keeps a slow CI runner from flaking.
	pollUntil(t, 90*time.Second, 100*time.Millisecond, "retried+resumed transfer completes with verified SHA-256", func() bool {
		for _, rec := range getHistory(t, nodeA.rt.UIAddr) {
			if rec.TransferID == tid && rec.State == model.StateCompleted {
				if !rec.Verified || rec.SHA256 != wantSHA {
					t.Errorf("completed history record failed SHA-256 check: %+v (want %s)", rec, wantSHA)
				}
				return true
			}
		}
		return false
	})

	// Confirm Node B reaped the killed sender worker and completed the resumed attempt with a NEW WorkerPID.
	pollUntil(t, 10*time.Second, 50*time.Millisecond, "Node B records completed resumed transfer with new WorkerPID", func() bool {
		var sawCompletedNewPID bool
		for _, rec := range getHistory(t, nodeB.rt.UIAddr) {
			if rec.TransferID == tid && rec.State == model.StateCompleted && rec.WorkerPID > 0 && rec.WorkerPID != killedSenderPID {
				sawCompletedNewPID = true
			}
		}
		return sawCompletedNewPID
	})

	// Confirm final file integrity on disk and zero leftover .part/.meta.json artifacts.
	finalPath := filepath.Join(nodeA.dataDir, "downloads", "fault_stream.bin")
	gotBytes, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("read final fault_stream.bin: %v", err)
	}
	if len(gotBytes) != len(payload) || sha256HexBytes(gotBytes) != wantSHA {
		t.Fatalf("final file integrity mismatch: len=%d (want %d) sha=%s (want %s)", len(gotBytes), len(payload), sha256HexBytes(gotBytes), wantSHA)
	}
	if _, err := os.Stat(finalPath + ".part"); !os.IsNotExist(err) {
		t.Fatalf("expected .part to be cleaned up after atomic rename")
	}
	if _, err := os.Stat(finalPath + ".meta.json"); !os.IsNotExist(err) {
		t.Fatalf("expected .meta.json to be cleaned up after atomic rename")
	}
}
