package transfer

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"lanshare/internal/ipc"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
)

type workerPipeMsgKind uint8

const (
	workerMsgEvent workerPipeMsgKind = iota + 1
	workerMsgExited
)

type workerPipeMsg struct {
	transferID string
	worker     *activeWorker
	kind       workerPipeMsgKind
	event      protocol.WorkerEvent
	exit       ipc.ExitResult
}

type attemptOutcome struct {
	completed    bool
	finalRel     string // received file, relative to downloads
	cancelled    bool
	hashMismatch bool
	sha256       string
	bytesDone    int64
	totalBytes   int64
	workerPID    int
	errMsg       string
	unverified   bool // the sender gave no hash to compare with
}

type activeWorker struct {
	transferID         string
	proc               *ipc.WorkerProcess
	hasSendPermit      bool
	parentManagedRetry bool
	releasePermitOnce  sync.Once
	listeningCh        chan int
	listeningOnce      sync.Once
	attemptDoneCh      chan attemptOutcome
	attemptDoneOnce    sync.Once
	doneCh             chan model.TransferJob
	doneOnce           sync.Once
	cancelRequested    atomic.Bool
	terminalRecorded   bool

	// Last reported terminal signal from stdout before process exit.
	completedSeen bool
	completedSHA  string
	completedRel  string
	completedDone int64
	completedTot  int64
	failedSeen    bool
	failedErr     string
}

func (a *activeWorker) notifyListening(port int) {
	a.listeningOnce.Do(func() {
		a.listeningCh <- port
		close(a.listeningCh)
	})
}

func (a *activeWorker) failListening() {
	a.listeningOnce.Do(func() {
		close(a.listeningCh)
	})
}

func (a *activeWorker) notifyAttemptDone(out attemptOutcome) {
	a.attemptDoneOnce.Do(func() {
		a.attemptDoneCh <- out
		close(a.attemptDoneCh)
	})
}

func (a *activeWorker) notifyDone(job model.TransferJob) {
	a.doneOnce.Do(func() {
		a.doneCh <- job
		close(a.doneCh)
	})
}

// CancelTransfer cancels any in-flight retry loop AND active worker process for transferID.
func (s *Supervisor) CancelTransfer(transferID string) (ipc.ExitResult, bool) {
	// A batch file the user cancelled is not accepted again.
	s.closeBatchFile(transferID)
	return s.stopTransfer(transferID)
}

// stopTransfer ends a transfer's retry loop and worker.
func (s *Supervisor) stopTransfer(transferID string) (ipc.ExitResult, bool) {
	s.mu.Lock()
	if cancelFn, ok := s.retryCancels[transferID]; ok {
		cancelFn()
	}
	aw, ok := s.active[transferID]
	if ok {
		aw.cancelRequested.Store(true)
	}
	s.mu.Unlock()
	return s.ipcSup.Cancel(transferID, ipc.DefaultGraceTimeout)
}

func (s *Supervisor) spawnManagedWorker(
	ctx context.Context,
	cmd protocol.ParentCommand,
	hasSendPermit bool,
	parentManagedRetry bool,
) (*activeWorker, error) {
	spawnCfg := ipc.SpawnConfig{
		Executable: s.cfg.WorkerExec.Executable,
		Args:       s.cfg.WorkerExec.Args,
		Env:        s.cfg.WorkerExec.Env,
		Logger:     s.cfg.Logger,
	}

	proc, err := s.ipcSup.Spawn(cmd.TransferID, spawnCfg)
	if err != nil {
		return nil, err
	}

	aw := &activeWorker{
		transferID:         cmd.TransferID,
		proc:               proc,
		hasSendPermit:      hasSendPermit,
		parentManagedRetry: parentManagedRetry,
		listeningCh:        make(chan int, 1),
		attemptDoneCh:      make(chan attemptOutcome, 1),
		doneCh:             make(chan model.TransferJob, 1),
	}

	s.mu.Lock()
	s.active[cmd.TransferID] = aw
	s.mu.Unlock()

	_, _ = s.cfg.Store.SetWorkerPID(cmd.TransferID, proc.PID(), time.Now().UTC())

	cmd.Identity = s.identityPEM
	if err := proc.SendCommand(cmd); err != nil {
		proc.Cancel(cmd.TransferID, ipc.DefaultGraceTimeout)
		s.mu.Lock()
		if cur, ok := s.active[cmd.TransferID]; ok && cur == aw {
			delete(s.active, cmd.TransferID)
		}
		s.mu.Unlock()
		return nil, fmt.Errorf("send run command to worker: %w", err)
	}

	// Pump worker stdout events and reaper exit into the central single-select loop.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for ev := range proc.Events() {
			select {
			case s.workerMsgCh <- workerPipeMsg{
				transferID: cmd.TransferID,
				worker:     aw,
				kind:       workerMsgEvent,
				event:      ev,
			}:
			case <-s.supervisorDoneCh():
			}
		}
		exitRes := proc.Wait()
		doneCh := s.supervisorDoneCh()
		select {
		case <-doneCh:
			s.releaseWorkerPermit(aw)
			aw.failListening()
			aw.notifyAttemptDone(attemptOutcome{cancelled: true, workerPID: proc.PID(), errMsg: "supervisor stopped"})
			return
		default:
		}
		select {
		case s.workerMsgCh <- workerPipeMsg{
			transferID: cmd.TransferID,
			worker:     aw,
			kind:       workerMsgExited,
			exit:       exitRes,
		}:
		case <-doneCh:
			s.releaseWorkerPermit(aw)
			aw.failListening()
			aw.notifyAttemptDone(attemptOutcome{cancelled: true, workerPID: proc.PID(), errMsg: "supervisor stopped"})
		}
	}()

	return aw, nil
}

func (s *Supervisor) processWorkerMsg(ctx context.Context, msg workerPipeMsg) {
	aw := msg.worker
	if aw == nil {
		s.mu.Lock()
		aw = s.active[msg.transferID]
		s.mu.Unlock()
	}
	if aw == nil {
		return
	}

	now := time.Now().UTC()

	switch msg.kind {
	case workerMsgEvent:
		ev := msg.event
		if ev.WorkerPID > 0 {
			_, _ = s.cfg.Store.SetWorkerPID(msg.transferID, ev.WorkerPID, now)
		}

		switch ev.Type {
		case protocol.IPCEventListening:
			aw.notifyListening(ev.Port)

		case protocol.IPCEventProgress:
			job, ok := s.cfg.Store.GetTransfer(msg.transferID)
			if !ok {
				return
			}
			nextState := model.TransferState("")
			if job.State == model.StateHandshaking || job.State == model.StateRetrying {
				nextState = model.StateTransferring
			}
			pe := model.ProgressEvent{
				TransferID:       msg.transferID,
				WorkerPID:        ev.WorkerPID,
				State:            nextState,
				BytesTransferred: ev.BytesDone,
				TotalBytes:       ev.TotalBytes,
				SpeedBPS:         ev.SpeedBPS,
				ETASeconds:       ev.ETASeconds,
				Timestamp:        now,
			}
			_, _ = s.cfg.Store.ApplyProgress(pe)
			if s.cfg.OnProgress != nil {
				s.cfg.OnProgress(pe)
			}

		case protocol.IPCEventCompleted:
			aw.completedSeen = true
			aw.completedSHA = ev.SHA256
			aw.completedRel = ev.FinalRelPath
			aw.completedDone = ev.BytesDone
			aw.completedTot = ev.TotalBytes
			if !aw.parentManagedRetry {
				s.forgetAcceptedPush(msg.transferID)
				s.closeBatchFile(msg.transferID)
				if !aw.terminalRecorded {
					aw.terminalRecorded = true
					s.finalizeCompleted(msg.transferID, attemptOutcome{
						completed:  true,
						finalRel:   ev.FinalRelPath,
						sha256:     ev.SHA256,
						bytesDone:  ev.BytesDone,
						totalBytes: ev.TotalBytes,
						workerPID:  ev.WorkerPID,
					})
				}
			}

		case protocol.IPCEventFailed:
			aw.failedSeen = true
			aw.failedErr = ev.Error
			if !aw.parentManagedRetry {
				s.forgetAcceptedPush(msg.transferID)
				termState := model.StateFailed
				if aw.cancelRequested.Load() {
					termState = model.StateCancelled
				}
				if !aw.terminalRecorded {
					aw.terminalRecorded = true
					s.finalizeTransfer(msg.transferID, termState, ev.Error)
				}
			}
		}

	case workerMsgExited:
		s.releaseWorkerPermit(aw)
		aw.failListening()

		s.mu.Lock()
		if cur, ok := s.active[msg.transferID]; ok && cur == aw {
			delete(s.active, msg.transferID)
		}
		s.mu.Unlock()

		outcome := attemptOutcome{
			completed:  aw.completedSeen,
			cancelled:  aw.cancelRequested.Load(),
			sha256:     aw.completedSHA,
			finalRel:   aw.completedRel,
			bytesDone:  aw.completedDone,
			totalBytes: aw.completedTot,
			workerPID:  msg.exit.PID,
			errMsg:     aw.failedErr,
		}
		if !outcome.completed && outcome.errMsg == "" {
			if msg.exit.Err != nil {
				outcome.errMsg = msg.exit.Err.Error()
			} else if msg.exit.ExitCode != 0 {
				outcome.errMsg = fmt.Sprintf("worker exited with code %d", msg.exit.ExitCode)
			} else {
				outcome.errMsg = "worker exited without completing transfer"
			}
		}
		outcome.hashMismatch = !outcome.completed && isHashMismatchError(outcome.errMsg)
		aw.notifyAttemptDone(outcome)

		finalJob, ok := s.cfg.Store.GetTransfer(msg.transferID)
		if !aw.parentManagedRetry {
			s.forgetAcceptedPush(msg.transferID)
			if ok && !aw.terminalRecorded && !finalJob.State.IsTerminal() {
				termState := model.StateFailed
				if aw.cancelRequested.Load() {
					termState = model.StateCancelled
				}
				aw.terminalRecorded = true
				finalJob = s.finalizeTransfer(msg.transferID, termState, outcome.errMsg)
			}
			aw.notifyDone(finalJob)
		}
	}
}

func (s *Supervisor) releaseWorkerPermit(aw *activeWorker) {
	if aw == nil || !aw.hasSendPermit {
		return
	}
	aw.releasePermitOnce.Do(func() {
		if err := s.cfg.Store.SendSemaphore().Release(); err != nil {
			s.cfg.Logger.Warn("send semaphore release error", "transfer_id", aw.transferID, "err", err)
		}
	})
}

func (s *Supervisor) waitForWorkerPort(ctx context.Context, aw *activeWorker) (int, bool) {
	timer := time.NewTimer(defaultListeningWaitTimeout)
	defer timer.Stop()
	select {
	case port, ok := <-aw.listeningCh:
		return port, ok && port > 0
	case <-timer.C:
		_, _ = s.CancelTransfer(aw.transferID)
		return 0, false
	case <-ctx.Done():
		_, _ = s.CancelTransfer(aw.transferID)
		return 0, false
	}
}
