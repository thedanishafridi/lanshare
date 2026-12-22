package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"lanshare/internal/model"
)

func TestDiscoveryBeaconRoundTripAndValidation(t *testing.T) {
	in := DiscoveryBeacon{
		PeerID:        model.MustNewUUID(),
		Name:          "Alice-Laptop",
		TCPPort:       9000,
		Version:       ProtocolVersion,
		TimestampUnix: 1765980000,
	}

	raw, err := EncodeBeacon(in)
	if err != nil {
		t.Fatalf("EncodeBeacon() error: %v", err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "http") {
		t.Fatalf("discovery beacon must not contain http_port, got: %s", string(raw))
	}

	out, err := DecodeBeacon(raw)
	if err != nil {
		t.Fatalf("DecodeBeacon() error: %v", err)
	}
	if out != in {
		t.Fatalf("decoded beacon = %+v, want %+v", out, in)
	}

	badCases := []struct {
		name string
		raw  []byte
	}{
		{"empty", nil},
		{"malformed_json", []byte(`{"peer_id": "abc"`)},
		{"unknown_http_port_field", []byte(`{"peer_id":"p1","name":"n","tcp_port":9000,"http_port":8080,"version":2,"timestamp_unix":100}`)},
		{"trailing_garbage", append(raw, []byte(" {}")...)},
		{"unencrypted_version_1", []byte(`{"peer_id":"p1","name":"n","tcp_port":9000,"version":1,"timestamp_unix":100}`)},
		{"bad_port_zero", []byte(`{"peer_id":"p1","name":"n","tcp_port":0,"version":2,"timestamp_unix":100}`)},
		{"missing_name", []byte(`{"peer_id":"p1","name":"","tcp_port":9000,"version":2,"timestamp_unix":100}`)},
		{"zero_timestamp", []byte(`{"peer_id":"p1","name":"n","tcp_port":9000,"version":2,"timestamp_unix":0}`)},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeBeacon(tc.raw); !errors.Is(err, ErrInvalidBeacon) {
				t.Fatalf("DecodeBeacon(%s) err = %v, want ErrInvalidBeacon", tc.name, err)
			}
		})
	}
}

func TestTCPFramesAllMessageTypesRoundTrip(t *testing.T) {
	tid := model.MustNewUUID()
	token, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken() error: %v", err)
	}
	if len(token) != 64 {
		t.Fatalf("token length = %d, want 64 hex chars", len(token))
	}

	meta := FileMeta{
		Name:        "report.pdf",
		RelPath:     "docs/report.pdf",
		Size:        1048576,
		ModTimeUnix: 1765980100,
		SHA256:      "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
	}
	if err := meta.Validate(); err != nil {
		t.Fatalf("FileMeta.Validate() error: %v", err)
	}

	var buf bytes.Buffer

	if err := WriteJSONFrame(&buf, MsgHello, HelloMsg{PeerID: "p1", Name: "Alice", TCPPort: 9000, Version: ProtocolVersion}); err != nil {
		t.Fatalf("write HELLO: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgListReq, ListReqMsg{}); err != nil {
		t.Fatalf("write LIST_REQ: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgListResp, ListRespMsg{PeerID: "p2", PeerName: "Bob", Files: []FileMeta{meta}}); err != nil {
		t.Fatalf("write LIST_RESP: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgPullReq, PullReqMsg{TransferID: tid, RelPath: meta.RelPath, Offset: 4096}); err != nil {
		t.Fatalf("write PULL_REQ: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgPushOffer, PushOfferMsg{TransferID: tid, SenderID: "p1", SenderName: "Alice", File: meta, TTLSeconds: 60}); err != nil {
		t.Fatalf("write PUSH_OFFER: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgAccept, AcceptMsg{TransferID: tid, Offset: 8192}); err != nil {
		t.Fatalf("write ACCEPT: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgReject, RejectMsg{TransferID: tid, Reason: "USER_REJECTED"}); err != nil {
		t.Fatalf("write REJECT: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgRedirect, RedirectMsg{TransferID: tid, Port: 54321, Token: token, Offset: 4096, File: meta}); err != nil {
		t.Fatalf("write REDIRECT: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgTokenAuth, TokenAuthMsg{TransferID: tid, Token: token}); err != nil {
		t.Fatalf("write TOKEN_AUTH: %v", err)
	}
	if err := WriteChunkFrame(&buf, 4096, []byte("hello chunk bytes")); err != nil {
		t.Fatalf("write CHUNK: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgHashReport, HashReportMsg{TransferID: tid, SHA256: meta.SHA256, TotalBytes: meta.Size}); err != nil {
		t.Fatalf("write HASH_REPORT: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgAck, AckMsg{TransferID: tid, OK: true, Message: "verified"}); err != nil {
		t.Fatalf("write ACK: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgErr, ErrMsg{TransferID: tid, Code: "HASH_MISMATCH", Message: "checksum mismatch"}); err != nil {
		t.Fatalf("write ERR: %v", err)
	}
	if err := WriteJSONFrame(&buf, MsgPair, PairMsg{Step: PairCommit, Value: "ab"}); err != nil {
		t.Fatalf("write PAIR: %v", err)
	}

	seen := make(map[MsgType]bool, len(AllMsgTypes))
	for _, wantType := range AllMsgTypes {
		frame, err := ReadFrame(&buf)
		if err != nil {
			t.Fatalf("ReadFrame(%s) error: %v", wantType, err)
		}
		if frame.Type != wantType || frame.Version != ProtocolVersion {
			t.Fatalf("got frame (%s, v%d), want (%s, v%d)", frame.Type, frame.Version, wantType, ProtocolVersion)
		}
		seen[frame.Type] = true

		switch frame.Type {
		case MsgHello:
			var m HelloMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.PeerID != "p1" || m.TCPPort != 9000 {
				t.Fatalf("HELLO decode mismatch: %+v, err=%v", m, err)
			}
		case MsgListReq:
			var m ListReqMsg
			if err := DecodeJSONPayload(frame, &m); err != nil {
				t.Fatalf("LIST_REQ decode error: %v", err)
			}
		case MsgListResp:
			var m ListRespMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || len(m.Files) != 1 || m.Files[0] != meta {
				t.Fatalf("LIST_RESP decode mismatch: %+v, err=%v", m, err)
			}
		case MsgPullReq:
			var m PullReqMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.TransferID != tid || m.Offset != 4096 {
				t.Fatalf("PULL_REQ decode mismatch: %+v, err=%v", m, err)
			}
		case MsgPushOffer:
			var m PushOfferMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.TransferID != tid || m.File != meta || m.TTLSeconds != 60 {
				t.Fatalf("PUSH_OFFER decode mismatch: %+v, err=%v", m, err)
			}
		case MsgAccept:
			var m AcceptMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.TransferID != tid || m.Offset != 8192 {
				t.Fatalf("ACCEPT decode mismatch: %+v, err=%v", m, err)
			}
		case MsgReject:
			var m RejectMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.Reason != "USER_REJECTED" {
				t.Fatalf("REJECT decode mismatch: %+v, err=%v", m, err)
			}
		case MsgRedirect:
			var m RedirectMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.Port != 54321 || m.Token != token || m.TransferID != tid {
				t.Fatalf("REDIRECT decode mismatch: %+v, err=%v", m, err)
			}
		case MsgTokenAuth:
			var m TokenAuthMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.Token != token || m.TransferID != tid {
				t.Fatalf("TOKEN_AUTH decode mismatch: %+v, err=%v", m, err)
			}
		case MsgChunk:
			ch, err := DecodeChunkPayload(frame)
			if err != nil || ch.Offset != 4096 || string(ch.Data) != "hello chunk bytes" {
				t.Fatalf("CHUNK decode mismatch: %+v, err=%v", ch, err)
			}
		case MsgHashReport:
			var m HashReportMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.SHA256 != meta.SHA256 || m.TotalBytes != meta.Size {
				t.Fatalf("HASH_REPORT decode mismatch: %+v, err=%v", m, err)
			}
		case MsgAck:
			var m AckMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || !m.OK {
				t.Fatalf("ACK decode mismatch: %+v, err=%v", m, err)
			}
		case MsgErr:
			var m ErrMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.Code != "HASH_MISMATCH" {
				t.Fatalf("ERR decode mismatch: %+v, err=%v", m, err)
			}
		case MsgPair:
			var m PairMsg
			if err := DecodeJSONPayload(frame, &m); err != nil || m.Step != PairCommit || m.Value != "ab" {
				t.Fatalf("PAIR decode mismatch: %+v, err=%v", m, err)
			}
		}
	}

	if len(seen) != len(AllMsgTypes) {
		t.Fatalf("tested %d msg types, want %d", len(seen), len(AllMsgTypes))
	}
	if _, err := ReadFrame(&buf); !errors.Is(err, io.EOF) {
		t.Fatalf("expected clean io.EOF after all frames, got %v", err)
	}
}

func TestReadFrameErrorsTruncatedInvalidTypeAndMalformedJSON(t *testing.T) {
	// 1. Truncated header (5 of 10 bytes).
	if _, err := ReadFrame(bytes.NewReader([]byte{'L', 'N', 'S', 'H', 1})); !errors.Is(err, ErrTruncatedFrame) {
		t.Fatalf("truncated header err = %v, want ErrTruncatedFrame", err)
	}

	// 2. Truncated payload (header claims 20 bytes, only 4 available).
	var truncPayload bytes.Buffer
	var hdr [FrameHeaderSize]byte
	copy(hdr[0:4], FrameMagic[:])
	hdr[4] = ProtocolVersion
	hdr[5] = uint8(MsgHello)
	binary.BigEndian.PutUint32(hdr[6:10], 20)
	truncPayload.Write(hdr[:])
	truncPayload.WriteString("abcd")
	if _, err := ReadFrame(&truncPayload); !errors.Is(err, ErrTruncatedFrame) {
		t.Fatalf("truncated payload err = %v, want ErrTruncatedFrame", err)
	}

	// 3. Invalid magic bytes.
	badMagic := hdr
	copy(badMagic[0:4], []byte("NOPE"))
	if _, err := ReadFrame(bytes.NewReader(badMagic[:])); !errors.Is(err, ErrInvalidMagic) {
		t.Fatalf("bad magic err = %v, want ErrInvalidMagic", err)
	}

	// 4. Unsupported version.
	badVer := hdr
	badVer[4] = 99
	if _, err := ReadFrame(bytes.NewReader(badVer[:])); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("bad version err = %v, want ErrUnsupportedVersion", err)
	}

	// 5. Invalid message type on read & write.
	badType := hdr
	badType[5] = 250
	if _, err := ReadFrame(bytes.NewReader(badType[:])); !errors.Is(err, ErrInvalidMsgType) {
		t.Fatalf("bad msg type read err = %v, want ErrInvalidMsgType", err)
	}
	if err := WriteFrame(io.Discard, MsgType(250), []byte("{}")); !errors.Is(err, ErrInvalidMsgType) {
		t.Fatalf("bad msg type write err = %v, want ErrInvalidMsgType", err)
	}

	// 6. Oversized frame length.
	tooBig := hdr
	binary.BigEndian.PutUint32(tooBig[6:10], MaxControlPayloadSize+1)
	if _, err := ReadFrame(bytes.NewReader(tooBig[:])); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized frame err = %v, want ErrFrameTooLarge", err)
	}

	// 7. Malformed JSON payloads (broken syntax, unknown field, trailing data, empty).
	malformedFrames := []Frame{
		{Version: ProtocolVersion, Type: MsgHello, Payload: []byte(`{"peer_id":`)},
		{Version: ProtocolVersion, Type: MsgHello, Payload: []byte(`{"peer_id":"p1","extra":1}`)},
		{Version: ProtocolVersion, Type: MsgHello, Payload: []byte(`{"peer_id":"p1"} {}`)},
		{Version: ProtocolVersion, Type: MsgHello, Payload: nil},
	}
	for i, f := range malformedFrames {
		var dst HelloMsg
		if err := DecodeJSONPayload(f, &dst); !errors.Is(err, ErrMalformedJSON) {
			t.Errorf("malformed case %d: err = %v, want ErrMalformedJSON", i, err)
		}
	}

	// 8. Invalid CHUNK payload (<8 bytes and negative offset on write).
	if err := WriteChunkFrame(io.Discard, -1, []byte("x")); !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("negative chunk offset err = %v, want ErrInvalidChunk", err)
	}
	if _, err := DecodeChunkPayload(Frame{Type: MsgChunk, Payload: []byte{1, 2, 3}}); !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("short chunk payload err = %v, want ErrInvalidChunk", err)
	}
}

func TestWorkerIPCRoundTripAndErrors(t *testing.T) {
	tid := model.MustNewUUID()

	runCmd := ParentCommand{
		Type:           IPCCommandRun,
		Role:           WorkerRoleListen,
		Direction:      WorkerDirSend,
		TransferID:     tid,
		Offset:         1024,
		PeerAddr:       "192.168.1.42:9000",
		Token:          "deadbeef",
		FileRelPath:    "docs/report.pdf",
		Size:           8192,
		ModTimeUnix:    1765980100,
		ExpectedSHA256: "abc123",
	}
	var cmdBuf bytes.Buffer
	if err := WriteParentCommand(&cmdBuf, runCmd); err != nil {
		t.Fatalf("WriteParentCommand(run) error: %v", err)
	}
	gotRun, err := DecodeParentCommand(cmdBuf.Bytes())
	if err != nil {
		t.Fatalf("DecodeParentCommand(run) error: %v", err)
	}
	if gotRun != runCmd {
		t.Fatalf("decoded run command = %+v, want %+v", gotRun, runCmd)
	}

	cancelCmd := ParentCommand{Type: IPCCommandCancel, TransferID: tid}
	cmdBuf.Reset()
	if err := WriteParentCommand(&cmdBuf, cancelCmd); err != nil {
		t.Fatalf("WriteParentCommand(cancel) error: %v", err)
	}
	gotCancel, err := DecodeParentCommand(cmdBuf.Bytes())
	if err != nil || gotCancel.Type != IPCCommandCancel || gotCancel.TransferID != tid {
		t.Fatalf("DecodeParentCommand(cancel) mismatch: %+v, err=%v", gotCancel, err)
	}

	// Worker-to-parent events: listening, progress, completed, failed.
	events := []WorkerEvent{
		{Type: IPCEventListening, TransferID: tid, WorkerPID: 5510, Port: 54321},
		{Type: IPCEventProgress, TransferID: tid, WorkerPID: 5510, BytesDone: 4096, TotalBytes: 8192, SpeedBPS: 2048, ETASeconds: 2},
		{Type: IPCEventCompleted, TransferID: tid, WorkerPID: 5510, SHA256: "abc123", BytesDone: 8192, TotalBytes: 8192},
		{Type: IPCEventFailed, TransferID: tid, WorkerPID: 5510, Error: "connect timeout"},
	}
	for _, want := range events {
		var evBuf bytes.Buffer
		if err := WriteWorkerEvent(&evBuf, want); err != nil {
			t.Fatalf("WriteWorkerEvent(%s) error: %v", want.Type, err)
		}
		got, err := DecodeWorkerEvent(evBuf.Bytes())
		if err != nil {
			t.Fatalf("DecodeWorkerEvent(%s) error: %v", want.Type, err)
		}
		if got != want {
			t.Fatalf("decoded event(%s) = %+v, want %+v", want.Type, got, want)
		}
	}

	// Malformed JSON and invalid types/fields.
	badCmds := [][]byte{
		[]byte(`{not json`),
		[]byte(`{"type":"unknown","transfer_id":"t1"}`),
		[]byte(`{"type":"run","role":"bogus","direction":"send","transfer_id":"t1","peer_addr":"127.0.0.1:9000","token":"tok","file_rel_path":"a.txt"}`),
		[]byte(`{"type":"run","role":"dial","direction":"upload","transfer_id":"t1","peer_addr":"127.0.0.1:9000","token":"tok","file_rel_path":"a.txt"}`),
		[]byte(`{"type":"run","role":"dial","direction":"receive","transfer_id":"t1","offset":-5,"peer_addr":"127.0.0.1:9000","token":"tok","file_rel_path":"a.txt"}`),
	}
	for i, raw := range badCmds {
		if _, err := DecodeParentCommand(raw); err == nil {
			t.Errorf("bad parent cmd case %d: expected error, got nil", i)
		}
	}

	badEvents := [][]byte{
		[]byte(`{bad json`),
		[]byte(`{"type":"bogus","transfer_id":"t1"}`),
		[]byte(`{"type":"listening","transfer_id":"t1","port":0}`),
		[]byte(`{"type":"progress","transfer_id":"t1","worker_pid":0,"bytes_done":1,"total_bytes":2}`),
		[]byte(`{"type":"completed","transfer_id":"t1"}`),
		[]byte(`{"type":"failed","transfer_id":"t1"}`),
	}
	for i, raw := range badEvents {
		if _, err := DecodeWorkerEvent(raw); err == nil {
			t.Errorf("bad worker event case %d: expected error, got nil", i)
		}
	}
}

func TestHTTPAndSSEContractsRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 17, 17, 0, 0, 0, time.UTC)
	state := StateResponse{
		PeerID:        model.MustNewUUID(),
		Name:          "Node-A",
		PID:           1001,
		PPID:          900,
		TCPPort:       9000,
		DiscoveryPort: 9999,
		UIAddr:        "127.0.0.1:8080",
		Peers: []model.Peer{
			{ID: "p2", Name: "Node-B", IP: "192.168.1.20", Port: 9000, LastSeen: now},
		},
	}

	// Verify every SSE event type round-trips cleanly.
	payloads := map[SSEEventType]any{
		SSESnapshot:     state,
		SSEPeers:        PeersResponse{Peers: state.Peers},
		SSEOffer:        model.IncomingOffer{TransferID: "t1", FileName: "a.bin", FileSize: 42, ExpiresAt: now.Add(time.Minute), Status: model.OfferPending},
		SSEProgress:     model.ProgressEvent{TransferID: "t1", WorkerPID: 2020, BytesTransferred: 21, TotalBytes: 42, Timestamp: now},
		SSETransferDone: TransferActionResponse{TransferID: "t1", State: model.StateCompleted},
		SSEHistory:      HistoryResponse{Records: []model.HistoryRecord{{TransferID: "t1", State: model.StateCompleted, WorkerPID: 2020}}},
		SSENode:         NodeResponse{Name: "Lab PC", NameIsDefault: false, Ghost: true},
		SSEShared:       SharedResponse{Files: []FileMeta{{Name: "a.bin", RelPath: "a.bin", Size: 42}}},
		SSEPairing:      model.Pairing{ID: "pair-1", Code: "012345", State: model.PairingCompare, ExpiresAt: now},
		SSEPhones:       model.PhoneState{Phones: []model.Phone{{ID: "p1", Name: "iPhone", ConnectedAt: now}}},
		SSETrusted:      TrustedResponse{Devices: []model.TrustedDevice{{Name: "Node-B", AutoAccept: true, PairedAt: now}}},
	}

	if len(AllSSEEventTypes) != len(payloads) {
		t.Fatalf("AllSSEEventTypes length = %d, want %d", len(AllSSEEventTypes), len(payloads))
	}

	for _, evType := range AllSSEEventTypes {
		var buf bytes.Buffer
		if err := FormatSSE(&buf, evType, "42", payloads[evType]); err != nil {
			t.Fatalf("FormatSSE(%s) error: %v", evType, err)
		}
		got, err := ParseSSE(buf.String())
		if err != nil {
			t.Fatalf("ParseSSE(%s) error: %v", evType, err)
		}
		if got.Event != evType || got.ID != "42" || !json.Valid(got.Data) {
			t.Fatalf("ParseSSE(%s) mismatch: %+v", evType, got)
		}
	}

	// Invalid SSE inputs.
	if err := FormatSSE(io.Discard, SSEEventType("bogus"), "1", struct{}{}); err == nil {
		t.Fatal("expected error for invalid SSE event type")
	}
	if _, err := ParseSSE("event: progress\ndata: {broken\n\n"); !errors.Is(err, ErrMalformedJSON) {
		t.Fatalf("malformed SSE data err = %v, want ErrMalformedJSON", err)
	}
	if _, err := ParseSSE("event: unknown\ndata: {}\n\n"); err == nil {
		t.Fatal("expected error for unknown SSE event type")
	}
}
