package transfer

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
	"lanshare/internal/security"
	"lanshare/internal/storage"
)

// Multi-file sends ("batches"): one PUSH_OFFER with a manifest is approved once,
// and the receiver then admits each listed file, one offer at a time, against the
// token it handed out.

const (
	MaxBatchFiles    = 1000
	batchIdleTimeout = 10 * time.Minute
	maxOfferFileList = 100

	reasonBatchRefused   = "BATCH_REFUSED"
	reasonBatchCancelled = "BATCH_CANCELLED"
)

// ErrBatchInvalid reports a manifest that breaks the path, count or size rules.
var ErrBatchInvalid = errors.New("invalid batch")

// ErrBatchNotFound reports an unknown or already finished batch.
var ErrBatchNotFound = errors.New("batch not found")

// recvBatch is one manifest awaiting or holding the user's approval.
type recvBatch struct {
	id, peer, token string // peer is the sender's key fingerprint
	info            model.BatchInfo
	files           map[string]*recvBatchFile // keyed by manifest rel_path
	lastActive      time.Time
	cancelled       bool
}

type recvBatchFile struct {
	size       int64
	index      int    // 1-based
	dest       string // relative to downloads; "" for a top-level file
	transferID string // the only transfer that may (re)offer this file
	done       bool
}

// ValidateBatchFiles checks a manifest and returns its total size. Both ends run
// it: the sender to fail early, the receiver because the manifest is untrusted.
func ValidateBatchFiles(files []protocol.BatchFile) (int64, error) {
	if len(files) == 0 || len(files) > MaxBatchFiles {
		return 0, fmt.Errorf("%w: %d files (allowed 1 to %d)", ErrBatchInvalid, len(files), MaxBatchFiles)
	}
	var total int64
	names := make(map[string]bool, len(files)) // lower-cased file paths
	dirs := make(map[string]bool)
	for _, f := range files {
		norm, err := security.ValidateListingRelPath(f.RelPath)
		if err != nil || norm != f.RelPath {
			return 0, fmt.Errorf("%w: path %q is not allowed", ErrBatchInvalid, f.RelPath)
		}
		for _, segment := range strings.Split(norm, "/") {
			if err := security.ValidateFilename(segment); err != nil || strings.EqualFold(segment, storage.LocksDirName) {
				return 0, fmt.Errorf("%w: path %q is not allowed", ErrBatchInvalid, f.RelPath)
			}
		}
		if err := security.ValidateFileSize(f.Size, security.DefaultMaxFileSize); err != nil {
			return 0, fmt.Errorf("%w: %q: %v", ErrBatchInvalid, f.RelPath, err)
		}
		lower := strings.ToLower(norm)
		if names[lower] {
			return 0, fmt.Errorf("%w: %q is listed twice", ErrBatchInvalid, f.RelPath)
		}
		names[lower] = true
		for d := path.Dir(lower); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
		total += f.Size
	}
	for name := range names {
		// A file may not double as a folder, or as another file's resume files.
		if dirs[name] || names[name+".part"] || names[name+".meta.json"] {
			return 0, fmt.Errorf("%w: %q collides with another entry", ErrBatchInvalid, name)
		}
	}
	return total, nil
}

// batchName is the single top folder of a manifest, or "N files".
func batchName(files []protocol.BatchFile) string {
	top, _, nested := strings.Cut(files[0].RelPath, "/")
	for _, f := range files {
		first, _, isNested := strings.Cut(f.RelPath, "/")
		if !nested || !isNested || first != top {
			if len(files) == 1 {
				return path.Base(files[0].RelPath)
			}
			return fmt.Sprintf("%d files", len(files))
		}
	}
	return top
}

// reserveTopFolders creates one new folder in downloads per top-level folder of
// the manifest, renaming on collision so nothing existing is merged into. It
// records each nested file's destination.
func reserveTopFolders(downloadsDir string, b *recvBatch) error {
	chosen := make(map[string]string)
	for rel, f := range b.files {
		top, rest, nested := strings.Cut(rel, "/")
		if !nested {
			continue
		}
		name, ok := chosen[strings.ToLower(top)]
		if !ok {
			var err error
			if name, err = mkdirUnique(downloadsDir, top); err != nil {
				return err
			}
			chosen[strings.ToLower(top)] = name
		}
		f.dest = name + "/" + rest
	}
	return nil
}

func mkdirUnique(dir, name string) (string, error) {
	var lastErr error
	for range 100 {
		free, err := security.ResolveConflictPath(dir, name, security.ConflictRename)
		if err != nil {
			return "", err
		}
		// Mkdir fails on an existing name, so a folder is never taken over.
		if lastErr = os.Mkdir(free, 0o755); lastErr == nil {
			return filepath.Base(free), nil
		}
		if !os.IsExist(lastErr) {
			break
		}
	}
	return "", fmt.Errorf("create folder %q: %w", name, lastErr)
}

// handleBatchOffer serves every PUSH_OFFER that carries a batch. It never falls
// through to the single-file auto-accept rules.
func (s *Supervisor) handleBatchOffer(
	ctx context.Context,
	conn net.Conn,
	remoteHello protocol.HelloMsg,
	offer protocol.PushOfferMsg,
) {
	switch {
	case offer.Batch.Cancel:
		s.withdrawBatch(offer.Batch.ID, offer.Batch.Token, secure.PeerFingerprint(conn))
		_ = writeReject(ctx, conn, offer.TransferID, reasonBatchCancelled)
	case offer.Batch.Token == "":
		s.approveBatch(ctx, conn, remoteHello, offer)
	default:
		file, info, reason := s.claimBatchFile(secure.PeerFingerprint(conn), offer)
		if reason != "" {
			s.cfg.Logger.Warn("refusing batch file", "transfer_id", offer.TransferID, "reason", reason)
			_ = writeReject(ctx, conn, offer.TransferID, reason)
			return
		}
		offset := s.resumeOffset(ctx, file.dest, offer)
		if err := writeAccept(ctx, conn, offer.TransferID, offset, ""); err != nil {
			return
		}
		s.startReceive(ctx, conn, remoteHello, offer, offset, file.dest, info)
	}
}

func (s *Supervisor) resumeOffset(ctx context.Context, dest string, offer protocol.PushOfferMsg) int64 {
	dir, rel := s.cfg.Dirs.Downloads, offer.File.RelPath
	if dest != "" {
		dir, rel = filepath.Join(dir, filepath.FromSlash(path.Dir(dest))), path.Base(dest)
	}
	resume := inspectResumePart(ctx, dir, rel, offer.TransferID, offer.File.Size, offer.File.ModTimeUnix)
	if resume.matched {
		return resume.offset
	}
	return 0
}

// approveBatch validates a manifest and asks the user once for all of it.
func (s *Supervisor) approveBatch(
	ctx context.Context,
	conn net.Conn,
	remoteHello protocol.HelloMsg,
	offer protocol.PushOfferMsg,
) {
	id := offer.Batch.ID
	total, err := ValidateBatchFiles(offer.Batch.Files)
	if err != nil || strings.TrimSpace(id) == "" || len(id) > 64 {
		s.cfg.Logger.Warn("refusing batch manifest", "transfer_id", offer.TransferID, "err", err)
		_ = writeReject(ctx, conn, offer.TransferID, reasonBatchRefused)
		return
	}
	count := len(offer.Batch.Files)
	b := &recvBatch{
		id:         id,
		peer:       secure.PeerFingerprint(conn),
		info:       model.BatchInfo{BatchID: id, BatchCount: count, BatchName: batchName(offer.Batch.Files), BatchBytes: total},
		files:      make(map[string]*recvBatchFile, count),
		lastActive: time.Now(),
	}
	list := make([]model.BatchFile, 0, min(count, maxOfferFileList))
	for i, f := range offer.Batch.Files {
		b.files[f.RelPath] = &recvBatchFile{size: f.Size, index: i + 1}
		if i < maxOfferFileList {
			list = append(list, model.BatchFile{Name: f.RelPath, Size: f.Size})
		}
	}
	first := b.files[offer.File.RelPath]
	if first == nil || first.size != offer.File.Size {
		_ = writeReject(ctx, conn, offer.TransferID, reasonBatchRefused)
		return
	}

	s.mu.Lock()
	_, exists := s.recvBatches[id]
	s.mu.Unlock()
	if exists {
		_ = writeReject(ctx, conn, offer.TransferID, reasonBatchRefused)
		return
	}

	dec, err := HandlePushOffer(ctx, conn, offer, s.cfg.OfferTTL, s.offerRegistrar(
		b.peer,
		func(inc *model.IncomingOffer) {
			inc.FileName, inc.FileSize, inc.SHA256 = b.info.BatchName, total, ""
			inc.BatchInfo, inc.BatchFiles = b.info, list
		},
		// Runs after the user accepts and before ACCEPT is written.
		func(dec *OfferDecision) {
			token, err := protocol.GenerateToken()
			if err == nil {
				err = reserveTopFolders(s.cfg.Dirs.Downloads, b)
			}
			if err != nil {
				s.cfg.Logger.Warn("cannot accept batch", "batch_id", id, "err", err)
				dec.Accepted, dec.Reason = false, reasonBatchRefused
				return
			}
			b.token, b.lastActive = token, time.Now()
			first.transferID = offer.TransferID
			s.mu.Lock()
			defer s.mu.Unlock()
			if _, taken := s.recvBatches[id]; taken {
				dec.Accepted, dec.Reason = false, reasonBatchRefused
				return
			}
			s.recvBatches[id] = b
			dec.BatchToken = token
		},
	))
	if err != nil || !dec.Accepted {
		return
	}
	info := b.info
	info.BatchIndex = first.index
	s.startReceive(ctx, conn, remoteHello, offer, dec.Offset, first.dest, info)
}

// claimBatchFile admits one later file of an approved batch, or says why not.
func (s *Supervisor) claimBatchFile(peer string, offer protocol.PushOfferMsg) (recvBatchFile, model.BatchInfo, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.recvBatches[offer.Batch.ID]
	if b == nil || b.peer != peer || subtle.ConstantTimeCompare([]byte(b.token), []byte(offer.Batch.Token)) != 1 {
		return recvBatchFile{}, model.BatchInfo{}, reasonBatchRefused
	}
	if b.cancelled {
		return recvBatchFile{}, model.BatchInfo{}, reasonBatchCancelled
	}
	f := b.files[offer.File.RelPath]
	switch {
	case f == nil, f.size != offer.File.Size, f.done:
		return recvBatchFile{}, model.BatchInfo{}, reasonBatchRefused
	case f.transferID != "" && f.transferID != offer.TransferID:
		return recvBatchFile{}, model.BatchInfo{}, reasonBatchRefused
	case f.transferID == "":
		// A transfer id names one file; it cannot be moved onto another.
		for _, other := range b.files {
			if other.transferID == offer.TransferID {
				return recvBatchFile{}, model.BatchInfo{}, reasonBatchRefused
			}
		}
	}
	if s.active[offer.TransferID] != nil {
		return recvBatchFile{}, model.BatchInfo{}, reasonBatchRefused
	}
	f.transferID = offer.TransferID
	b.lastActive = time.Now()
	info := b.info
	info.BatchIndex = f.index
	return *f, info, ""
}

// closeBatchFile marks a received file as finished (completed or cancelled), so
// it is never accepted again. The approval ends with its last file.
func (s *Supervisor) closeBatchFile(transferID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, b := range s.recvBatches {
		open := false
		for _, f := range b.files {
			if f.transferID == transferID {
				f.done = true
				b.lastActive = time.Now()
			}
			open = open || !f.done
		}
		if !open {
			delete(s.recvBatches, id)
		}
	}
}

// expireBatches drops approvals that have seen no activity for batchIdleTimeout.
func (s *Supervisor) expireBatches(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, b := range s.recvBatches {
		for _, f := range b.files {
			if s.active[f.transferID] != nil {
				b.lastActive = now
			}
		}
		if now.Sub(b.lastActive) > batchIdleTimeout {
			delete(s.recvBatches, id)
		}
	}
}

// cancelReceiveLocked marks the approval cancelled and returns its transfer ids.
// The entry stays until it idles out, so the sender hears BATCH_CANCELLED.
func (b *recvBatch) cancelLocked() []string {
	b.cancelled = true
	b.lastActive = time.Now()
	var ids []string
	for _, f := range b.files {
		if f.transferID != "" && !f.done {
			ids = append(ids, f.transferID)
		}
	}
	return ids
}

// withdrawBatch is the sender cancelling its own batch.
func (s *Supervisor) withdrawBatch(batchID, token, peer string) {
	var ids []string
	s.mu.Lock()
	b := s.recvBatches[batchID]
	if b != nil && b.peer == peer && subtle.ConstantTimeCompare([]byte(b.token), []byte(token)) == 1 {
		ids = b.cancelLocked()
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.stopTransfer(id)
	}
}

// Sending side.

// BatchSource is one file of an outgoing batch.
type BatchSource struct {
	SourceRelPath string // inside outbox/ or shared/
	RelPath       string // path the receiver sees
}

type sendBatch struct {
	info      model.BatchInfo
	manifest  []protocol.BatchFile
	peerAddr  string
	pin       peerPin
	token     string // set by the receiver's ACCEPT
	current   string // transfer id of the running file
	cancelled bool
	refused   bool // the receiver will not take further files
	cancel    context.CancelFunc
}

// pushBatchFile links one push to its batch.
type pushBatchFile struct {
	batch *sendBatch
	index int // 0-based
}

// offerFor builds the batch part of a PUSH_OFFER: the manifest until the
// receiver has answered, the token afterwards.
func (s *Supervisor) offerFor(p *pushBatchFile) *protocol.BatchOffer {
	if p == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	msg := &protocol.BatchOffer{ID: p.batch.info.BatchID, Token: p.batch.token}
	if msg.Token == "" {
		msg.Files, msg.TotalBytes = p.batch.manifest, p.batch.info.BatchBytes
	}
	return msg
}

// noteBatchAnswer records what the receiver said about one batch file.
func (s *Supervisor) noteBatchAnswer(p *pushBatchFile, dec OfferDecision) {
	if p == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if dec.Accepted && dec.BatchToken != "" {
		p.batch.token = dec.BatchToken
	}
	if dec.Reason == reasonBatchCancelled {
		p.batch.cancelled = true
	}
	if !dec.Accepted && (dec.Reason == reasonBatchCancelled || dec.Reason == reasonBatchRefused) && p.batch.token == "" {
		p.batch.refused = true
	}
}

// StartPushBatch sends several files to one peer under a single approval. It
// returns once the receiver has answered; the files then go one after another,
// and done is closed when no more will be sent.
func (s *Supervisor) StartPushBatch(
	ctx context.Context,
	peerAddr, peerID, peerName, batchID string,
	sources []BatchSource,
) (model.TransferJob, model.BatchInfo, <-chan struct{}, error) {
	fail := func(err error) (model.TransferJob, model.BatchInfo, <-chan struct{}, error) {
		return model.TransferJob{}, model.BatchInfo{}, nil, err
	}
	manifest := make([]protocol.BatchFile, 0, len(sources))
	for _, src := range sources {
		meta, err := s.statPushSource(src.SourceRelPath)
		if err != nil {
			return fail(err)
		}
		manifest = append(manifest, protocol.BatchFile{RelPath: src.RelPath, Size: meta.Size})
	}
	total, err := ValidateBatchFiles(manifest)
	if err != nil {
		return fail(err)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return fail(err)
	}
	// The rest of the offer (ids, names, one file record) fits well within 8 KiB.
	if limit := int(protocol.MsgPushOffer.MaxPayloadSize()) - 8<<10; len(encoded) > limit {
		return fail(fmt.Errorf("%w: the file list is %d bytes, the limit is %d; send fewer files", ErrBatchInvalid, len(encoded), limit))
	}

	batchCtx, cancel := context.WithCancel(s.baseContext(ctx))
	b := &sendBatch{
		info:     model.BatchInfo{BatchID: batchID, BatchCount: len(manifest), BatchName: batchName(manifest), BatchBytes: total},
		manifest: manifest,
		peerAddr: peerAddr,
		pin:      peerPin{fingerprint: s.pinFor(peerID, peerAddr)},
		cancel:   cancel,
	}
	s.mu.Lock()
	s.sendBatches[batchID] = b
	s.mu.Unlock()

	type started struct {
		job model.TransferJob
		err error
	}
	first := make(chan started, 1)
	done := make(chan struct{})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(done)
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.sendBatches, batchID)
			s.mu.Unlock()
		}()
		for i, src := range sources {
			id, err := model.NewUUID()
			if err != nil {
				s.cfg.Logger.Warn("batch stopped", "batch_id", batchID, "err", err)
				if i == 0 {
					first <- started{err: err}
				}
				return
			}
			s.mu.Lock()
			stop := b.cancelled || b.refused || (i > 0 && b.token == "")
			b.current = id
			s.mu.Unlock()
			if stop || batchCtx.Err() != nil {
				return
			}
			job, fileDone, err := s.StartPushWithOptions(batchCtx, PushOptions{
				TransferID:  id,
				PeerAddr:    peerAddr,
				PeerID:      peerID,
				PeerName:    peerName,
				FileRelPath: src.SourceRelPath,
				batch:       &pushBatchFile{batch: b, index: i},
			})
			if i == 0 {
				first <- started{job: job, err: err}
			}
			if err != nil {
				// One failed file does not stop the rest.
				s.cfg.Logger.Warn("batch file failed", "batch_id", batchID, "file", src.RelPath, "err", err)
				continue
			}
			<-fileDone
		}
	}()

	select {
	case res := <-first:
		if res.err != nil {
			return fail(res.err)
		}
		return res.job, b.info, done, nil
	case <-done:
		return fail(context.Canceled)
	case <-ctx.Done():
		cancel()
		return fail(ctx.Err())
	}
}

// CancelBatch cancels the running and queued files of a batch, on whichever side
// this node is.
func (s *Supervisor) CancelBatch(batchID string) error {
	s.mu.Lock()
	out := s.sendBatches[batchID]
	in := s.recvBatches[batchID]
	var ids []string
	var notify *protocol.BatchOffer
	var peerAddr, current string
	if out != nil {
		out.cancelled = true
		current, peerAddr = out.current, out.peerAddr
		if out.token != "" {
			notify = &protocol.BatchOffer{ID: batchID, Token: out.token, Cancel: true}
		}
	}
	if in != nil {
		ids = in.cancelLocked()
	}
	s.mu.Unlock()
	if out == nil && in == nil {
		return ErrBatchNotFound
	}
	if out != nil {
		out.cancel()
		ids = append(ids, current)
	}
	for _, id := range ids {
		s.stopTransfer(id)
	}
	if notify != nil {
		ctx, cancel := context.WithTimeout(s.baseContext(context.Background()), DefaultControlTimeout)
		defer cancel()
		if err := s.sendBatchCancel(ctx, peerAddr, current, notify, &out.pin); err != nil {
			s.cfg.Logger.Debug("batch cancel not delivered", "batch_id", batchID, "err", err)
		}
	}
	return nil
}

func (s *Supervisor) sendBatchCancel(ctx context.Context, peerAddr, transferID string, batch *protocol.BatchOffer, pin *peerPin) error {
	conn, err := s.dialControl(ctx, peerAddr, pin)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := s.helloPeer(ctx, conn, peerAddr); err != nil {
		return err
	}
	_, err = SendPushOffer(ctx, conn, protocol.PushOfferMsg{
		TransferID: transferID,
		SenderID:   s.cfg.PeerID,
		SenderName: s.localName(),
		File:       protocol.FileMeta{Name: "cancel", RelPath: "cancel"},
		Batch:      batch,
	}, DefaultControlTimeout)
	return err
}
