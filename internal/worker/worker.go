package worker

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/protocol"
	"lanshare/internal/secure"
	"lanshare/internal/security"
	"lanshare/internal/storage"
	"lanshare/internal/transfer"
)

const (
	defaultConnectTimeout = 15 * time.Second
	defaultAuthTimeout    = 5 * time.Second
	maxRogueAcceptRetries = 16
	progressEmitInterval  = 100 * time.Millisecond
)

var (
	ErrUnauthorizedToken = errors.New("unauthorized transfer token")
	ErrPeerIPMismatch    = errors.New("connecting peer IP does not match control peer IP")
	ErrConnectTimeout    = errors.New("worker connect/accept timeout")
	ErrCancelled         = errors.New("worker transfer cancelled")
)

// Options configures optional worker defaults (primarily for testing).
type Options struct {
	DefaultDataDir string
	Logger         *slog.Logger
	ConnectTimeout time.Duration
	AuthTimeout    time.Duration
}

// Run executes the child worker lifecycle reading a single JSON "run" command on in
// (treating stdin EOF or a "cancel" command as cancellation), writing all slog logs
// strictly to os.Stderr, and emitting JSON events on out.
func Run(ctx context.Context, in io.Reader, out io.Writer) error {
	return RunWithOptions(ctx, in, out, Options{})
}

// RunWithOptions is like Run with explicit default Options.
func RunWithOptions(ctx context.Context, in io.Reader, out io.Writer, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	logger := opts.Logger
	if logger == nil {
		logger = config.NewLogger(slog.LevelInfo)
	}
	pid := os.Getpid()
	emitter := &eventEmitter{w: out}

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 16*1024), 1<<20)

	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return fmt.Errorf("read initial worker command: %w", err)
		}
		return errors.New("worker stdin closed before run command")
	}

	cmd, err := protocol.DecodeParentCommand(sc.Bytes())
	if err != nil {
		return fmt.Errorf("decode worker command: %w", err)
	}
	if cmd.Type != protocol.IPCCommandRun {
		return fmt.Errorf("expected initial run command, got %q", cmd.Type)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	// Watch stdin concurrently: either a "cancel" command or stdin EOF cancels runCtx.
	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		for sc.Scan() {
			next, decErr := protocol.DecodeParentCommand(sc.Bytes())
			if decErr == nil && next.Type == protocol.IPCCommandCancel {
				logger.Info("worker received cancel command on stdin", "transfer_id", cmd.TransferID)
				cancelRun()
				return
			}
		}
		// Stdin EOF indicates parent exited or closed stdin to cancel.
		logger.Debug("worker stdin EOF; cancelling context", "transfer_id", cmd.TransferID)
		cancelRun()
	}()

	dataDir := strings.TrimSpace(cmd.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(opts.DefaultDataDir)
	}
	if dataDir == "" {
		dataDir = config.DefaultDataDir
	}
	dirs, err := config.NewDataDirs(dataDir)
	if err != nil {
		_ = emitter.Emit(protocol.WorkerEvent{
			Type:       protocol.IPCEventFailed,
			TransferID: cmd.TransferID,
			WorkerPID:  pid,
			Error:      err.Error(),
		})
		return err
	}
	if err := dirs.Ensure(); err != nil {
		_ = emitter.Emit(protocol.WorkerEvent{
			Type:       protocol.IPCEventFailed,
			TransferID: cmd.TransferID,
			WorkerPID:  pid,
			Error:      err.Error(),
		})
		return err
	}

	connectTimeout := opts.ConnectTimeout
	if cmd.ConnectTimeoutMS > 0 {
		connectTimeout = time.Duration(cmd.ConnectTimeoutMS) * time.Millisecond
	}
	if connectTimeout <= 0 {
		connectTimeout = defaultConnectTimeout
	}
	authTimeout := opts.AuthTimeout
	if authTimeout <= 0 {
		authTimeout = defaultAuthTimeout
	}

	logger.Info("worker starting transfer",
		"transfer_id", cmd.TransferID,
		"role", cmd.Role,
		"direction", cmd.Direction,
		"file_rel_path", cmd.FileRelPath,
		"offset", cmd.Offset,
		"peer_addr", cmd.PeerAddr,
	)

	var conn net.Conn
	identity, err := secure.Import(cmd.Identity)
	switch {
	case err != nil:
	case cmd.PeerFingerprint == "":
		err = errors.New("run command names no peer device")
	case cmd.Role == protocol.WorkerRoleListen:
		conn, err = acceptAuthenticatedConn(runCtx, cmd, identity, pid, connectTimeout, authTimeout, emitter, logger)
	case cmd.Role == protocol.WorkerRoleDial:
		conn, err = dialAuthenticatedConn(runCtx, cmd, identity, connectTimeout, authTimeout, logger)
	default:
		err = fmt.Errorf("unsupported worker role %q", cmd.Role)
	}
	if err != nil {
		if runCtx.Err() != nil && !errors.Is(err, ErrConnectTimeout) && !errors.Is(err, ErrUnauthorizedToken) {
			err = fmt.Errorf("%w: %v", ErrCancelled, err)
		}
		logger.Warn("worker connection setup failed", "transfer_id", cmd.TransferID, "err", err)
		_ = emitter.Emit(protocol.WorkerEvent{
			Type:       protocol.IPCEventFailed,
			TransferID: cmd.TransferID,
			WorkerPID:  pid,
			Error:      err.Error(),
		})
		return err
	}
	defer conn.Close()

	transferCtx := transfer.WithTransferID(runCtx, cmd.TransferID)

	var sha string
	var totalBytes int64
	var finalRel string

	switch cmd.Direction {
	case protocol.WorkerDirSend:
		srcPath, resolveErr := resolveSendSourcePath(dirs, cmd.Role, cmd.FileRelPath)
		if resolveErr != nil {
			err = resolveErr
		} else {
			res, sendErr := transfer.SendFile(transferCtx, conn, srcPath, cmd.Offset, nil)
			if sendErr != nil {
				err = sendErr
			} else {
				sha = res.SHA256
				totalBytes = res.TotalBytes
				_ = emitter.Emit(protocol.WorkerEvent{
					Type:       protocol.IPCEventProgress,
					TransferID: cmd.TransferID,
					WorkerPID:  pid,
					BytesDone:  res.TotalBytes,
					TotalBytes: res.TotalBytes,
				})
			}
		}

	case protocol.WorkerDirReceive:
		sha, totalBytes, finalRel, err = runReceiveAndCommit(transferCtx, conn, dirs, cmd, pid, emitter)
		if err == nil {
			if motwErr := markOfTheWeb(filepath.Join(dirs.Downloads, filepath.FromSlash(finalRel))); motwErr != nil {
				logger.Warn("mark of the web not written", "transfer_id", cmd.TransferID, "err", motwErr)
			}
		}

	default:
		err = fmt.Errorf("unsupported worker direction %q", cmd.Direction)
	}

	if err != nil {
		logger.Warn("worker transfer failed", "transfer_id", cmd.TransferID, "err", err)
		_ = emitter.Emit(protocol.WorkerEvent{
			Type:       protocol.IPCEventFailed,
			TransferID: cmd.TransferID,
			WorkerPID:  pid,
			Error:      err.Error(),
		})
		return err
	}

	logger.Info("worker transfer completed",
		"transfer_id", cmd.TransferID,
		"sha256", sha,
		"total_bytes", totalBytes,
	)
	_ = emitter.Emit(protocol.WorkerEvent{
		Type:       protocol.IPCEventCompleted,
		TransferID: cmd.TransferID,
		WorkerPID:  pid,
		SHA256:     sha,
		BytesDone:  totalBytes,
		TotalBytes: totalBytes,

		FinalRelPath: finalRel,
	})
	return nil
}

func acceptAuthenticatedConn(
	ctx context.Context,
	cmd protocol.ParentCommand,
	identity *secure.Identity,
	pid int,
	connectTimeout time.Duration,
	authTimeout time.Duration,
	emitter *eventEmitter,
	logger *slog.Logger,
) (net.Conn, error) {
	expectedIP, err := extractExpectedPeerIP(cmd.PeerAddr)
	if err != nil {
		return nil, err
	}

	bindAddr := "0.0.0.0:0"
	if expectedIP.IsLoopback() {
		if expectedIP.Is6() {
			bindAddr = "[::1]:0"
		} else {
			bindAddr = "127.0.0.1:0"
		}
	} else if expectedIP.Is6() {
		bindAddr = "[::]:0"
	}

	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return nil, fmt.Errorf("listen %q: %w", bindAddr, err)
	}
	tcpLn, ok := ln.(*net.TCPListener)
	if !ok {
		_ = ln.Close()
		return nil, fmt.Errorf("unexpected listener type %T", ln)
	}

	listenPort := tcpLn.Addr().(*net.TCPAddr).Port
	if err := emitter.Emit(protocol.WorkerEvent{
		Type:       protocol.IPCEventListening,
		TransferID: cmd.TransferID,
		WorkerPID:  pid,
		Port:       listenPort,
	}); err != nil {
		_ = tcpLn.Close()
		return nil, err
	}
	logger.Info("worker listening for redirected data peer",
		"transfer_id", cmd.TransferID,
		"port", listenPort,
		"expected_ip", expectedIP.String(),
	)

	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = tcpLn.Close()
		case <-stopWatch:
		}
	}()

	deadline := time.Now().Add(connectTimeout)
	_ = tcpLn.SetDeadline(deadline)

	var accepted net.Conn
	for attempt := 0; attempt < maxRogueAcceptRetries; attempt++ {
		conn, acceptErr := tcpLn.Accept()
		if acceptErr != nil {
			close(stopWatch)
			<-watchDone
			_ = tcpLn.Close()
			if ctx.Err() != nil {
				return nil, fmt.Errorf("%w: %v", ErrCancelled, ctx.Err())
			}
			var netErr net.Error
			if errors.As(acceptErr, &netErr) && netErr.Timeout() {
				return nil, fmt.Errorf("%w: no valid peer connected within %s", ErrConnectTimeout, connectTimeout)
			}
			return nil, fmt.Errorf("accept data connection: %w", acceptErr)
		}

		remoteIP, ipErr := extractConnPeerIP(conn)
		if ipErr != nil || remoteIP != expectedIP {
			logger.Warn("worker rejected unexpected source IP on data port",
				"transfer_id", cmd.TransferID,
				"remote_addr", conn.RemoteAddr().String(),
				"expected_ip", expectedIP.String(),
			)
			_ = conn.Close()
			continue
		}

		shakeCtx, cancelShake := context.WithTimeout(ctx, authTimeout)
		secured, tlsErr := identity.Server(shakeCtx, conn, cmd.PeerFingerprint)
		cancelShake()
		if tlsErr != nil {
			logger.Warn("worker rejected data connection",
				"transfer_id", cmd.TransferID,
				"remote_addr", conn.RemoteAddr().String(),
				"err", tlsErr,
			)
			_ = conn.Close()
			continue
		}

		// Single-accept: immediately close listener as soon as the expected peer connects.
		accepted = secured
		break
	}

	close(stopWatch)
	<-watchDone
	_ = tcpLn.Close()

	if accepted == nil {
		return nil, fmt.Errorf("%w: exceeded rogue connection limit", ErrPeerIPMismatch)
	}

	// Authenticate one-time token bound strictly to TransferID using ConstantTimeCompare.
	_ = accepted.SetReadDeadline(time.Now().Add(authTimeout))
	frame, err := protocol.ReadFrame(accepted)
	if err != nil {
		_ = accepted.Close()
		return nil, fmt.Errorf("read TOKEN_AUTH: %w", err)
	}
	if frame.Type != protocol.MsgTokenAuth {
		_ = accepted.SetWriteDeadline(time.Now().Add(authTimeout))
		_ = protocol.WriteJSONFrame(accepted, protocol.MsgErr, protocol.ErrMsg{
			TransferID: cmd.TransferID,
			Code:       "UNAUTHORIZED",
			Message:    "expected TOKEN_AUTH",
		})
		_ = accepted.Close()
		return nil, fmt.Errorf("%w: expected TOKEN_AUTH, got %s", ErrUnauthorizedToken, frame.Type)
	}

	var auth protocol.TokenAuthMsg
	if err := protocol.DecodeJSONPayload(frame, &auth); err != nil {
		_ = accepted.Close()
		return nil, err
	}

	tidOK := subtle.ConstantTimeCompare([]byte(auth.TransferID), []byte(cmd.TransferID)) == 1
	tokOK := len(cmd.Token) > 0 && subtle.ConstantTimeCompare([]byte(auth.Token), []byte(cmd.Token)) == 1
	if !tidOK || !tokOK {
		logger.Warn("worker rejected invalid TOKEN_AUTH",
			"transfer_id", cmd.TransferID,
			"remote_addr", accepted.RemoteAddr().String(),
		)
		_ = accepted.SetWriteDeadline(time.Now().Add(authTimeout))
		_ = protocol.WriteJSONFrame(accepted, protocol.MsgErr, protocol.ErrMsg{
			TransferID: cmd.TransferID,
			Code:       "UNAUTHORIZED",
			Message:    "invalid transfer token or transfer_id",
		})
		_ = accepted.Close()
		return nil, ErrUnauthorizedToken
	}

	_ = accepted.SetWriteDeadline(time.Now().Add(authTimeout))
	if err := protocol.WriteJSONFrame(accepted, protocol.MsgAck, protocol.AckMsg{
		TransferID: cmd.TransferID,
		OK:         true,
		Message:    "authenticated",
	}); err != nil {
		_ = accepted.Close()
		return nil, fmt.Errorf("write TOKEN_AUTH ACK: %w", err)
	}
	_ = accepted.SetDeadline(time.Time{})
	return accepted, nil
}

func dialAuthenticatedConn(
	ctx context.Context,
	cmd protocol.ParentCommand,
	identity *secure.Identity,
	connectTimeout time.Duration,
	authTimeout time.Duration,
	logger *slog.Logger,
) (net.Conn, error) {
	dialer := net.Dialer{Timeout: connectTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", cmd.PeerAddr)
	if err != nil {
		return nil, fmt.Errorf("dial redirected peer %q: %w", cmd.PeerAddr, err)
	}
	conn, err := identity.Client(ctx, raw, cmd.PeerFingerprint)
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("secure redirected peer %q: %w", cmd.PeerAddr, err)
	}

	_ = conn.SetWriteDeadline(time.Now().Add(authTimeout))
	if err := protocol.WriteJSONFrame(conn, protocol.MsgTokenAuth, protocol.TokenAuthMsg{
		TransferID: cmd.TransferID,
		Token:      cmd.Token,
	}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write TOKEN_AUTH: %w", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(authTimeout))
	reply, err := protocol.ReadFrame(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read TOKEN_AUTH reply: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})

	switch reply.Type {
	case protocol.MsgAck:
		var ack protocol.AckMsg
		if err := protocol.DecodeJSONPayload(reply, &ack); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if !ack.OK {
			_ = conn.Close()
			return nil, fmt.Errorf("%w: %s", ErrUnauthorizedToken, ack.Message)
		}
		logger.Info("worker authenticated with passive data listener",
			"transfer_id", cmd.TransferID,
			"remote_addr", cmd.PeerAddr,
		)
		return conn, nil
	case protocol.MsgErr:
		var errMsg protocol.ErrMsg
		if err := protocol.DecodeJSONPayload(reply, &errMsg); err == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("%w: [%s] %s", ErrUnauthorizedToken, errMsg.Code, errMsg.Message)
		}
		_ = conn.Close()
		return nil, ErrUnauthorizedToken
	default:
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected TOKEN_AUTH reply %s", reply.Type)
	}
}

func resolveSendSourcePath(dirs config.DataDirs, role protocol.WorkerRole, relPath string) (string, error) {
	normRel, err := security.ValidateListingRelPath(relPath)
	if err != nil {
		return "", err
	}
	// Listen/send serves remote PULL_REQ strictly from shared/.
	if role == protocol.WorkerRoleListen {
		return security.ResolveSafeFilePath(dirs.Shared, normRel)
	}
	// Dial/send sends staged outbound PUSH files from outbox/ (or shared/ if present there).
	if outPath, err := security.ResolveSafeFilePath(dirs.Outbox, normRel); err == nil {
		if fi, statErr := os.Stat(outPath); statErr == nil && !fi.IsDir() {
			return outPath, nil
		}
	}
	return security.ResolveSafeFilePath(dirs.Shared, normRel)
}

func runReceiveAndCommit(
	ctx context.Context,
	conn net.Conn,
	dirs config.DataDirs,
	cmd protocol.ParentCommand,
	pid int,
	emitter *eventEmitter,
) (string, int64, string, error) {
	safeName, err := security.SanitizeFilename(path.Base(strings.ReplaceAll(cmd.FileRelPath, `\`, "/")))
	if err != nil {
		return "", 0, "", err
	}
	// Batch files land at DestRelPath, a path the parent already validated and
	// approved; it is checked against the downloads jail again here.
	relDir, rel := ".", safeName
	if cmd.DestRelPath != "" {
		normRel, err := security.ValidateListingRelPath(cmd.DestRelPath)
		if err != nil {
			return "", 0, "", err
		}
		relDir, safeName, rel = path.Dir(normRel), path.Base(normRel), normRel
	}
	targetBase, err := security.ResolveSafeFilePath(dirs.Downloads, rel)
	if err != nil {
		return "", 0, "", err
	}
	targetDir := filepath.Dir(targetBase)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", 0, "", err
	}
	partPath := targetBase + ".part"
	metaPath := targetBase + ".meta.json"
	// A flat lock name keeps the .locks folder out of received subfolders.
	lockPath := storage.LockPathFor(targetBase)
	if relDir != "." {
		sum := sha256.Sum256([]byte(strings.ToLower(rel)))
		lockPath = storage.LockPathFor(filepath.Join(dirs.Downloads, hex.EncodeToString(sum[:])))
	}

	var lastEmit time.Time
	res, err := transfer.ReceiveFile(
		ctx,
		conn,
		partPath,
		metaPath,
		lockPath,
		cmd.Offset,
		cmd.Size,
		cmd.ModTimeUnix,
		cmd.ExpectedSHA256,
		nil,
		func(p transfer.ProgressUpdate) {
			now := time.Now()
			if p.BytesDone < p.TotalBytes && now.Sub(lastEmit) < progressEmitInterval {
				return
			}
			lastEmit = now
			_ = emitter.Emit(protocol.WorkerEvent{
				Type:       protocol.IPCEventProgress,
				TransferID: cmd.TransferID,
				WorkerPID:  pid,
				BytesDone:  p.BytesDone,
				TotalBytes: p.TotalBytes,
				SpeedBPS:   p.SpeedBPS,
				ETASeconds: p.ETASeconds,
			})
		},
	)
	if err != nil {
		return "", 0, "", err
	}

	// Acquire dedicated .lock file briefly to atomically rename verified .part -> final destination.
	fileLock, err := storage.AcquireFileLock(ctx, lockPath, true)
	if err != nil {
		return "", 0, "", err
	}
	defer fileLock.Unlock()

	finalPath, err := security.ResolveConflictPath(targetDir, safeName, security.ConflictRename)
	if err != nil {
		return "", 0, "", err
	}
	if err := storage.RetrySharingViolation(ctx, func() error {
		return os.Rename(partPath, finalPath)
	}); err != nil {
		return "", 0, "", fmt.Errorf("atomic rename %q -> %q: %w", filepath.Base(partPath), filepath.Base(finalPath), err)
	}
	_ = storage.RetrySharingViolation(ctx, func() error {
		rmErr := os.Remove(metaPath)
		if os.IsNotExist(rmErr) {
			return nil
		}
		return rmErr
	})

	return res.SHA256, res.TotalBytes, path.Join(relDir, filepath.Base(finalPath)), nil
}

// markOfTheWeb tags a received file as downloaded (Internet zone), so Windows
// applies its usual warnings when it is opened.
func markOfTheWeb(filePath string) error {
	return os.WriteFile(filePath+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o644)
}

func extractExpectedPeerIP(peerAddr string) (netip.Addr, error) {
	trimmed := strings.TrimSpace(peerAddr)
	if trimmed == "" {
		return netip.Addr{}, fmt.Errorf("%w: empty peer_addr", ErrPeerIPMismatch)
	}
	host := trimmed
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%w: invalid peer IP %q: %v", ErrPeerIPMismatch, host, err)
	}
	return addr.Unmap(), nil
}

func extractConnPeerIP(conn net.Conn) (netip.Addr, error) {
	if conn == nil || conn.RemoteAddr() == nil {
		return netip.Addr{}, ErrPeerIPMismatch
	}
	host, _, err := net.SplitHostPort(conn.RemoteAddr().String())
	if err != nil {
		return netip.Addr{}, err
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, err
	}
	return addr.Unmap(), nil
}

type eventEmitter struct {
	mu sync.Mutex
	w  io.Writer
}

func (e *eventEmitter) Emit(ev protocol.WorkerEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return protocol.WriteWorkerEvent(e.w, ev)
}
