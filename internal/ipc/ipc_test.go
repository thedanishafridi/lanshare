//go:build windows

package ipc

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
)

func helperSpawnConfig(mode string, job *JobObject) SpawnConfig {
	return SpawnConfig{
		Executable: os.Args[0],
		Args:       []string{"-test.run=^TestHelperProcess$"},
		Env: append(os.Environ(),
			"GO_WANT_IPC_HELPER=1",
			"IPC_HELPER_MODE="+mode,
		),
		Job: job,
	}
}

func sampleRunCmd(tid string) protocol.ParentCommand {
	return protocol.ParentCommand{
		Type:        protocol.IPCCommandRun,
		Role:        protocol.WorkerRoleListen,
		Direction:   protocol.WorkerDirSend,
		TransferID:  tid,
		Offset:      0,
		PeerAddr:    "127.0.0.1:9000",
		Token:       "tok123",
		FileRelPath: "sample.bin",
		Size:        1024,
	}
}

func TestWorkerStdoutStderrSeparation(t *testing.T) {
	sup, err := NewSupervisor()
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	defer sup.Close(DefaultGraceTimeout)

	var stderrMu sync.Mutex
	var stderrLines []string
	var invalidStdout []string

	tid := model.MustNewUUID()
	cfg := helperSpawnConfig("happy", nil)
	cfg.OnStderrLine = func(line string) {
		stderrMu.Lock()
		stderrLines = append(stderrLines, line)
		stderrMu.Unlock()
	}
	cfg.OnInvalidStdout = func(line string, err error) {
		stderrMu.Lock()
		invalidStdout = append(invalidStdout, fmt.Sprintf("%s (%v)", line, err))
		stderrMu.Unlock()
	}

	wp, err := sup.Spawn(tid, cfg)
	if err != nil {
		t.Fatalf("Spawn(happy): %v", err)
	}
	if err := wp.SendCommand(sampleRunCmd(tid)); err != nil {
		t.Fatalf("SendCommand(run): %v", err)
	}

	var gotEvents []protocol.WorkerEvent
	for ev := range wp.Events() {
		gotEvents = append(gotEvents, ev)
	}

	res := wp.Wait()
	if res.Err != nil || res.ExitCode != 0 || res.Retryable || res.Killed {
		t.Fatalf("unexpected happy ExitResult: %+v", res)
	}
	if len(gotEvents) != 3 {
		t.Fatalf("expected 3 IPC events (listening, progress, completed), got %d: %+v", len(gotEvents), gotEvents)
	}
	if gotEvents[0].Type != protocol.IPCEventListening || gotEvents[0].Port != 54321 {
		t.Fatalf("unexpected event[0]: %+v", gotEvents[0])
	}
	if gotEvents[1].Type != protocol.IPCEventProgress || gotEvents[1].WorkerPID != wp.PID() || gotEvents[1].BytesDone != 512 {
		t.Fatalf("unexpected event[1]: %+v (want pid=%d)", gotEvents[1], wp.PID())
	}
	if gotEvents[2].Type != protocol.IPCEventCompleted || gotEvents[2].SHA256 == "" {
		t.Fatalf("unexpected event[2]: %+v", gotEvents[2])
	}

	stderrMu.Lock()
	defer stderrMu.Unlock()
	if len(invalidStdout) != 0 {
		t.Fatalf("expected zero non-JSON lines on stdout, got: %v", invalidStdout)
	}
	joinedStderr := strings.Join(stderrLines, "\n")
	if !strings.Contains(joinedStderr, "helper started") || !strings.Contains(joinedStderr, "pid=") || !strings.Contains(joinedStderr, "ppid=") {
		t.Fatalf("expected slog logs with pid/ppid on stderr, got: %q", joinedStderr)
	}
}

func TestWorkerGracefulCancel(t *testing.T) {
	sup, err := NewSupervisor()
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	defer sup.Close(DefaultGraceTimeout)

	tid := model.MustNewUUID()
	wp, err := sup.Spawn(tid, helperSpawnConfig("graceful_cancel", nil))
	if err != nil {
		t.Fatalf("Spawn(graceful_cancel): %v", err)
	}
	if err := wp.SendCommand(sampleRunCmd(tid)); err != nil {
		t.Fatalf("SendCommand(run): %v", err)
	}

	// Wait for worker to emit listening before sending cancel.
	select {
	case ev := <-wp.Events():
		if ev.Type != protocol.IPCEventListening {
			t.Fatalf("expected listening event, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for worker listening event")
	}

	res := wp.Cancel(tid, 2*time.Second)
	if res.Killed {
		t.Fatalf("expected graceful cancel without Kill(), got %+v", res)
	}
	if res.ExitCode != 0 || res.Err != nil {
		t.Fatalf("expected clean exit 0 on graceful cancel, got %+v", res)
	}
}

func TestWorkerKillEscalation(t *testing.T) {
	sup, err := NewSupervisor()
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	defer sup.Close(DefaultGraceTimeout)

	tid := model.MustNewUUID()
	wp, err := sup.Spawn(tid, helperSpawnConfig("stubborn", nil))
	if err != nil {
		t.Fatalf("Spawn(stubborn): %v", err)
	}
	if err := wp.SendCommand(sampleRunCmd(tid)); err != nil {
		t.Fatalf("SendCommand(run): %v", err)
	}

	select {
	case ev := <-wp.Events():
		if ev.Type != protocol.IPCEventListening {
			t.Fatalf("expected listening event, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stubborn worker listening event")
	}

	start := time.Now()
	res := wp.Cancel(tid, 120*time.Millisecond)
	elapsed := time.Since(start)

	if !res.Killed {
		t.Fatalf("expected kill escalation (Killed=true), got %+v", res)
	}
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code after Kill(), got %+v", res)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("kill escalation took too long: %v", elapsed)
	}
}

func TestWorkerJobObjectAndStdinEOFTermination(t *testing.T) {
	t.Run("stdin_eof", func(t *testing.T) {
		job, err := NewJobObject()
		if err != nil {
			t.Fatalf("NewJobObject: %v", err)
		}
		defer job.Close()

		tid := model.MustNewUUID()
		wp, err := SpawnWorker(helperSpawnConfig("exit_on_eof", job))
		if err != nil {
			t.Fatalf("SpawnWorker(exit_on_eof): %v", err)
		}
		if err := wp.SendCommand(sampleRunCmd(tid)); err != nil {
			t.Fatalf("SendCommand: %v", err)
		}
		select {
		case ev := <-wp.Events():
			if ev.Type != protocol.IPCEventListening {
				t.Fatalf("expected listening, got %+v", ev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for listening")
		}

		// Closing stdin alone causes the worker to exit cleanly.
		if err := wp.CloseStdin(); err != nil {
			t.Fatalf("CloseStdin: %v", err)
		}
		select {
		case <-wp.Done():
			res := wp.Wait()
			if res.ExitCode != 0 || res.Err != nil {
				t.Fatalf("expected clean exit on stdin EOF, got %+v", res)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("worker did not exit on stdin EOF")
		}
	})

	t.Run("job_object_kill_on_close", func(t *testing.T) {
		job, err := NewJobObject()
		if err != nil {
			t.Fatalf("NewJobObject: %v", err)
		}

		tid := model.MustNewUUID()
		wp, err := SpawnWorker(helperSpawnConfig("stubborn", job))
		if err != nil {
			_ = job.Close()
			t.Fatalf("SpawnWorker(stubborn): %v", err)
		}
		if err := wp.SendCommand(sampleRunCmd(tid)); err != nil {
			_ = job.Close()
			t.Fatalf("SendCommand: %v", err)
		}
		select {
		case ev := <-wp.Events():
			if ev.Type != protocol.IPCEventListening {
				_ = job.Close()
				t.Fatalf("expected listening, got %+v", ev)
			}
		case <-time.After(3 * time.Second):
			_ = job.Close()
			t.Fatal("timed out waiting for stubborn worker listening")
		}

		// Close ONLY the JobObject handle (do NOT call Cancel or Kill).
		// Windows JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE terminates the 30s sleeper immediately
		// (Windows kernel internally terminates jobs on close with exit code 0).
		closeTime := time.Now()
		if err := job.Close(); err != nil {
			t.Fatalf("job.Close(): %v", err)
		}
		select {
		case <-wp.Done():
			res := wp.Wait()
			if res.Killed {
				t.Fatalf("expected termination via JobObject close, not explicit Kill()")
			}
			if elapsed := time.Since(closeTime); elapsed > 3*time.Second {
				t.Fatalf("JobObject termination took too long: %v", elapsed)
			}
			// Drain any remaining events and verify the sleeper never reached completion.
			for ev := range wp.Events() {
				if ev.Type == protocol.IPCEventCompleted {
					t.Fatalf("stubborn sleeper should have been killed by JobObject before completion")
				}
			}
		case <-time.After(3 * time.Second):
			_ = wp.cmd.Process.Kill()
			t.Fatal("JobObject close did not terminate attached child worker")
		}
	})
}

func TestWorkerNonZeroExitReapingRetryable(t *testing.T) {
	sup, err := NewSupervisor()
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	defer sup.Close(DefaultGraceTimeout)

	tid := model.MustNewUUID()
	wp, err := sup.Spawn(tid, helperSpawnConfig("nonzero", nil))
	if err != nil {
		t.Fatalf("Spawn(nonzero): %v", err)
	}
	if err := wp.SendCommand(sampleRunCmd(tid)); err != nil {
		t.Fatalf("SendCommand: %v", err)
	}

	var gotFailed bool
	for ev := range wp.Events() {
		if ev.Type == protocol.IPCEventFailed {
			gotFailed = true
		}
	}
	res := wp.Wait()
	if !gotFailed {
		t.Fatal("expected failed IPC event before non-zero exit")
	}
	if res.ExitCode != 42 {
		t.Fatalf("ExitCode = %d, want 42", res.ExitCode)
	}
	if !res.Retryable || !errors.Is(res.Err, ErrWorkerRetryable) {
		t.Fatalf("expected Retryable=true and ErrWorkerRetryable, got %+v", res)
	}
}

// TestHelperProcess runs as a child worker subprocess for ipc_test.go scenarios.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_IPC_HELPER") != "1" {
		return
	}
	mode := os.Getenv("IPC_HELPER_MODE")
	logger := config.NewLogger(slog.LevelInfo)
	logger.Info("helper started", "mode", mode)

	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		os.Exit(2)
	}
	cmd, err := protocol.DecodeParentCommand(sc.Bytes())
	if err != nil {
		logger.Error("failed to decode initial parent command", "err", err)
		os.Exit(3)
	}

	emit := func(ev protocol.WorkerEvent) {
		if err := protocol.WriteWorkerEvent(os.Stdout, ev); err != nil {
			logger.Error("write worker event failed", "err", err)
			os.Exit(4)
		}
	}

	pid := os.Getpid()
	switch mode {
	case "happy":
		emit(protocol.WorkerEvent{Type: protocol.IPCEventListening, TransferID: cmd.TransferID, WorkerPID: pid, Port: 54321})
		logger.Info("helper progress log on stderr", "transfer_id", cmd.TransferID)
		emit(protocol.WorkerEvent{Type: protocol.IPCEventProgress, TransferID: cmd.TransferID, WorkerPID: pid, BytesDone: 512, TotalBytes: 1024})
		emit(protocol.WorkerEvent{Type: protocol.IPCEventCompleted, TransferID: cmd.TransferID, WorkerPID: pid, SHA256: strings.Repeat("a", 64), BytesDone: 1024, TotalBytes: 1024})
		os.Exit(0)

	case "graceful_cancel":
		emit(protocol.WorkerEvent{Type: protocol.IPCEventListening, TransferID: cmd.TransferID, WorkerPID: pid, Port: 54322})
		for sc.Scan() {
			next, decErr := protocol.DecodeParentCommand(sc.Bytes())
			if decErr == nil && next.Type == protocol.IPCCommandCancel {
				logger.Info("received graceful cancel command", "transfer_id", next.TransferID)
				os.Exit(0)
			}
		}
		os.Exit(0)

	case "exit_on_eof":
		emit(protocol.WorkerEvent{Type: protocol.IPCEventListening, TransferID: cmd.TransferID, WorkerPID: pid, Port: 54323})
		for sc.Scan() {
		}
		logger.Info("stdin EOF received; exiting cleanly")
		os.Exit(0)

	case "stubborn":
		emit(protocol.WorkerEvent{Type: protocol.IPCEventListening, TransferID: cmd.TransferID, WorkerPID: pid, Port: 54324})
		// Deliberately ignore stdin cancel / EOF until killed or JobObject closes.
		time.Sleep(30 * time.Second)
		emit(protocol.WorkerEvent{Type: protocol.IPCEventCompleted, TransferID: cmd.TransferID, WorkerPID: pid, SHA256: strings.Repeat("f", 64)})
		os.Exit(0)

	case "nonzero":
		emit(protocol.WorkerEvent{Type: protocol.IPCEventFailed, TransferID: cmd.TransferID, WorkerPID: pid, Error: "simulated transient failure"})
		os.Exit(42)

	default:
		os.Exit(99)
	}
}
