//go:build windows

package ipc

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"lanshare/internal/protocol"
)

const (
	// DefaultGraceTimeout is the default wait window after sending cancel/closing stdin
	// before escalating to cmd.Process.Kill().
	DefaultGraceTimeout = 500 * time.Millisecond

	maxIPCLineBytes = 1 << 20
)

var (
	// ErrWorkerRetryable indicates a worker process exited with a non-zero exit code
	// and may be retried by the parent transfer controller.
	ErrWorkerRetryable = errors.New("worker exited with non-zero code (retryable)")
)

// ExitResult summarizes the reaped outcome of a child worker process.
type ExitResult struct {
	PID       int
	ExitCode  int
	Retryable bool
	Killed    bool
	Err       error
}

// SpawnConfig configures how a child worker process is launched and wired.
type SpawnConfig struct {
	Executable      string
	Args            []string
	Env             []string
	Dir             string
	Job             *JobObject
	Logger          *slog.Logger
	OnEvent         func(protocol.WorkerEvent)
	OnStderrLine    func(line string)
	OnInvalidStdout func(line string, err error)
}

// WorkerProcess represents a live child worker attached to a Windows Job Object,
// communicating over NDJSON stdin/stdout pipes with slog diagnostics on stderr,
// and reaped unconditionally by a dedicated goroutine calling cmd.Wait().
type WorkerProcess struct {
	cmd        *exec.Cmd
	pid        int
	stdinMu    sync.Mutex
	stdin      io.WriteCloser
	stdinDone  bool
	eventsCh   chan protocol.WorkerEvent
	doneCh     chan struct{}
	killed     atomic.Bool
	exitMu     sync.Mutex
	exitResult ExitResult
}

// SpawnWorker launches a child worker with CREATE_NEW_PROCESS_GROUP, assigns it to
// cfg.Job (if provided), starts stdout/stderr pipe readers, and launches the reaper goroutine.
func SpawnWorker(cfg SpawnConfig) (*WorkerProcess, error) {
	exe := cfg.Executable
	args := cfg.Args
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return nil, fmt.Errorf("resolve executable: %w", err)
		}
		if len(args) == 0 {
			args = []string{"--worker"}
		}
	}

	cmd := exec.Command(exe, args...)
	if len(cfg.Env) > 0 {
		cmd.Env = cfg.Env
	}
	if cfg.Dir != "" {
		cmd.Dir = cfg.Dir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		// Started from the tray there is no console to share, and Windows would open one per worker.
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create worker stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("create worker stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("create worker stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start worker process: %w", err)
	}

	pid := cmd.Process.Pid
	if cfg.Job != nil {
		if err := cfg.Job.AssignPID(pid); err != nil {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("assign worker pid=%d to JobObject: %w", pid, err)
		}
	}

	wp := &WorkerProcess{
		cmd:      cmd,
		pid:      pid,
		stdin:    stdin,
		eventsCh: make(chan protocol.WorkerEvent, 64),
		doneCh:   make(chan struct{}),
	}

	var ioWG sync.WaitGroup
	ioWG.Add(2)

	// Read JSON-line IPC events strictly from stdout.
	go func() {
		defer ioWG.Done()
		defer close(wp.eventsCh)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 16*1024), maxIPCLineBytes)
		for sc.Scan() {
			raw := sc.Bytes()
			if len(raw) == 0 {
				continue
			}
			ev, decErr := protocol.DecodeWorkerEvent(raw)
			if decErr != nil {
				if cfg.OnInvalidStdout != nil {
					cfg.OnInvalidStdout(string(raw), decErr)
				} else if cfg.Logger != nil {
					cfg.Logger.Warn("ignoring invalid worker stdout line", "worker_pid", pid, "err", decErr)
				}
				continue
			}
			if cfg.OnEvent != nil {
				cfg.OnEvent(ev)
			}
			wp.eventsCh <- ev
		}
	}()

	// Read worker slog diagnostics strictly from stderr.
	go func() {
		defer ioWG.Done()
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 16*1024), maxIPCLineBytes)
		for sc.Scan() {
			line := sc.Text()
			if cfg.OnStderrLine != nil {
				cfg.OnStderrLine(line)
			} else if cfg.Logger != nil {
				cfg.Logger.Debug("worker stderr", "worker_pid", pid, "line", line)
			}
		}
	}()

	// Dedicated reaper goroutine: always drains pipes and calls cmd.Wait().
	go func() {
		ioWG.Wait()
		waitErr := cmd.Wait()

		res := ExitResult{
			PID:    pid,
			Killed: wp.killed.Load(),
		}
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				res.ExitCode = exitErr.ExitCode()
			} else {
				res.ExitCode = -1
			}
			if res.ExitCode != 0 {
				res.Retryable = true
				res.Err = fmt.Errorf("%w: pid=%d exit_code=%d: %v", ErrWorkerRetryable, pid, res.ExitCode, waitErr)
			} else {
				res.Err = waitErr
			}
		}

		wp.exitMu.Lock()
		wp.exitResult = res
		wp.exitMu.Unlock()
		close(wp.doneCh)
	}()

	return wp, nil
}

// PID returns the OS process ID of the spawned child worker.
func (w *WorkerProcess) PID() int {
	return w.pid
}

// Events returns the channel of decoded WorkerEvent JSON lines read from child stdout.
func (w *WorkerProcess) Events() <-chan protocol.WorkerEvent {
	return w.eventsCh
}

// Done is closed once the reaper goroutine has finished cmd.Wait().
func (w *WorkerProcess) Done() <-chan struct{} {
	return w.doneCh
}

// Wait blocks until the child worker is reaped and returns its ExitResult.
func (w *WorkerProcess) Wait() ExitResult {
	<-w.doneCh
	w.exitMu.Lock()
	defer w.exitMu.Unlock()
	return w.exitResult
}

// SendCommand writes a single validated ParentCommand JSON line to the child's stdin.
func (w *WorkerProcess) SendCommand(cmd protocol.ParentCommand) error {
	w.stdinMu.Lock()
	defer w.stdinMu.Unlock()
	if w.stdinDone {
		return errors.New("worker stdin already closed")
	}
	return protocol.WriteParentCommand(w.stdin, cmd)
}

// CloseStdin idempotently closes the child worker's stdin pipe (signalling EOF).
func (w *WorkerProcess) CloseStdin() error {
	w.stdinMu.Lock()
	defer w.stdinMu.Unlock()
	if w.stdinDone {
		return nil
	}
	w.stdinDone = true
	return w.stdin.Close()
}

// Cancel attempts graceful cancellation first by sending a cancel JSON line (if transferID != "")
// and closing stdin, waiting up to graceTimeout for clean exit, and escalating to
// cmd.Process.Kill() only if the worker is still running after graceTimeout.
func (w *WorkerProcess) Cancel(transferID string, graceTimeout time.Duration) ExitResult {
	if graceTimeout <= 0 {
		graceTimeout = DefaultGraceTimeout
	}

	if transferID != "" {
		_ = w.SendCommand(protocol.ParentCommand{
			Type:       protocol.IPCCommandCancel,
			TransferID: transferID,
		})
	}
	_ = w.CloseStdin()

	timer := time.NewTimer(graceTimeout)
	defer timer.Stop()

	select {
	case <-w.doneCh:
		return w.Wait()
	case <-timer.C:
		w.killed.Store(true)
		if w.cmd.Process != nil {
			_ = w.cmd.Process.Kill()
		}
		return w.Wait()
	}
}

// Supervisor owns a Windows Job Object and tracks spawned child WorkerProcesses by TransferID.
type Supervisor struct {
	job     *JobObject
	mu      sync.Mutex
	workers map[string]*WorkerProcess
	closed  bool
}

// NewSupervisor creates a Supervisor backed by a KILL_ON_JOB_CLOSE Windows Job Object.
func NewSupervisor() (*Supervisor, error) {
	job, err := NewJobObject()
	if err != nil {
		return nil, err
	}
	return &Supervisor{
		job:     job,
		workers: make(map[string]*WorkerProcess),
	}, nil
}

// Job returns the underlying Windows JobObject.
func (s *Supervisor) Job() *JobObject {
	return s.job
}

// Spawn starts a worker for transferID, attaches it to the supervisor's JobObject,
// and removes it from tracking automatically once reaped.
func (s *Supervisor) Spawn(transferID string, cfg SpawnConfig) (*WorkerProcess, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("ipc supervisor is closed")
	}
	if _, exists := s.workers[transferID]; exists {
		s.mu.Unlock()
		return nil, fmt.Errorf("worker already tracked for transfer %q", transferID)
	}
	cfg.Job = s.job
	s.mu.Unlock()

	wp, err := SpawnWorker(cfg)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		wp.Cancel(transferID, DefaultGraceTimeout)
		return nil, errors.New("ipc supervisor closed during spawn")
	}
	s.workers[transferID] = wp
	s.mu.Unlock()

	go func() {
		<-wp.Done()
		s.mu.Lock()
		if cur, ok := s.workers[transferID]; ok && cur == wp {
			delete(s.workers, transferID)
		}
		s.mu.Unlock()
	}()

	return wp, nil
}

// Cancel cancels a tracked worker by TransferID with graceful timeout + kill escalation.
func (s *Supervisor) Cancel(transferID string, graceTimeout time.Duration) (ExitResult, bool) {
	s.mu.Lock()
	wp, ok := s.workers[transferID]
	s.mu.Unlock()
	if !ok {
		return ExitResult{}, false
	}
	return wp.Cancel(transferID, graceTimeout), true
}

// ActiveCount returns the number of currently tracked running workers.
func (s *Supervisor) ActiveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.workers)
}

// Close cancels all active workers gracefully (escalating to Kill if needed) and closes
// the Job Object handle so zero orphaned children can survive.
func (s *Supervisor) Close(graceTimeout time.Duration) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	snapshot := make(map[string]*WorkerProcess, len(s.workers))
	for id, wp := range s.workers {
		snapshot[id] = wp
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	for id, wp := range snapshot {
		wg.Add(1)
		go func(tid string, proc *WorkerProcess) {
			defer wg.Done()
			proc.Cancel(tid, graceTimeout)
		}(id, wp)
	}
	wg.Wait()

	return s.job.Close()
}
