# Lab report outline and demo script

Use the outline for the course report and the script for the live viva. Both assume a built `lanshare.exe` in the repo root (see the [README](../README.md)).

## Report outline

### 1. Introduction

- Problem: exchange files peer to peer on a local Wi-Fi or LAN with no internet or cloud service in between.
- Why the build targets Windows, Go and a local web UI while keeping all 10 proposal objectives and all 9 OS concepts ([project-context.md](project-context.md)).

### 2. Scope and objectives

- The 10 objectives and 7 main features, verbatim from [proposal.md](proposal.md).
- Security and reliability scope: root-jailed `shared/`, `downloads/`, `outbox/` and `history/` folders; listings with relative paths only; Windows reserved-name sanitization; the NTFS case-insensitive collision policy; loopback-only HTTP with CSRF and DNS-rebinding checks.

### 3. OS concepts by team member

Explain each row with [os-mapping.md](os-mapping.md):

| OS concept | Proposal API | Windows / Go implementation | Owner |
| --- | --- | --- | --- |
| Process creation and exec | `fork()`, `execve()` | Self-exec `lanshare.exe --worker` via `os/exec` (`CREATE_NEW_PROCESS_GROUP`) | Member 2 |
| Process identity and reaping | `getpid()`, `getppid()`, `waitpid()` | `os.Getpid()`/`os.Getppid()` on every `slog` and IPC event; a `cmd.Wait()` reaper that classifies non-zero exits as retryable | Member 2 |
| Process synchronization | `sem_open/wait/post`, `flock()` | `SendSemaphore` (named Win32 semaphore object, `Local\lanshare-send-<peerID>`) gating every `send` worker, plus `windows.LockFileEx`/`UnlockFileEx` on dedicated lock files (hashed names in `<data-dir>/.locks/`, plus `history.lock`) | Member 2 |
| IPC | `pipe()` | Anonymous stdin/stdout NDJSON pipes (`run`/`cancel` in, `listening`/`progress`/`completed`/`failed` out), `slog` on stderr only | Member 2 |
| Signals and containment | `sigaction()`, `kill()` | `lifecycle.WatchSignals` (Ctrl+C, `SIGTERM`), ordered `Coordinator.Shutdown`, `cancel` then `Process.Kill()`, and a Job Object with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` | Member 2 |
| Network communication | TCP and UDP sockets | Framed TCP (`LNSH` header, 13 message types, passive `:0` `REDIRECT{port, token}` with peer-IP check and single accept) and `SO_REUSEADDR` UDP broadcast discovery | Member 1 |
| I/O multiplexing | `poll()` | Go's IOCP netpoller plus one `select` loop in the parent supervisor (`acceptCh`, `workerMsgCh`, expiry ticker, `ctx.Done()`) | Members 1 and 2 |
| File management | `open/read/write/lseek/fstat/fsync/rename/close` | Jailed storage (`EvalSymlinks` plus `os.Readlink` for NTFS junctions), `.part` plus `.meta.json` sidecar, `f.Sync()`, close before `os.Rename` with sharing-violation retry | Member 3 |
| Integrity and UI | OpenSSL SHA-256, CLI | Cached `crypto/sha256` (`SharedIndexer`), `io.TeeReader` hashing seeded over `[0:offset)` on resume, restart once on mismatch, `history.jsonl`, and the embedded web UI with SSE | Member 3 |

### 4. Architecture and implementation

- One binary, two roles: the parent control node and a child worker per transfer.
- Pull and push passive-redirect flows (copy the sequence diagrams from [architecture.md](architecture.md)).
- Parent-owned retry: exponential backoff with `crypto/rand` jitter, a stable `TransferID`, single-attempt workers, auto-accept for a resumed push offer that matches.
- The SSE progress broker: about 10 updates a second, EMA speed and ETA, coalescing for slow subscribers, terminal events never dropped.

### 5. Fault-injection and concurrency results

Evidence from `go test -race ./...` (15 packages):

- Cross-process locking: `TestTwoProcessLockContention` (`internal/storage`) shows `LockFileEx` excluding a second OS process.
- State and semaphore stress: `TestStoreMultiGoroutineStressRace` (`internal/syncstate`) and `TestUploadSemaphoreGatingAndConnectTimeoutRelease` (`internal/app`).
- Containment and reaping: `TestWorkerStdoutStderrSeparation`, `TestWorkerGracefulCancel`, `TestWorkerKillEscalation`, `TestWorkerJobObjectAndStdinEOFTermination` and `TestWorkerNonZeroExitReapingRetryable` (`internal/ipc`).
- Security: NTFS junction escape (`mklink /J`), `..` traversal, reserved names (`CON` to `LPT9`), case-insensitive conflicts, one-time `TOKEN_AUTH`, wrong-IP rejection, and the HTTP `Host`/`Origin`/header guard (`internal/security`, `internal/worker`, `internal/web`).
- End to end: `TestE2ETwoCompiledNodesPullPushAcceptRejectAndSSE` and `TestE2EFaultInjectionKillSenderWorkerRetryResumeAndVerifySHA256` (`cmd/lanshare`) kill a live worker, resume from the `.part` offset in a new worker PID, and verify a 16 MiB SHA-256.

### 6. Limitations and future work

- Plaintext TCP on a trusted LAN; TLS and internet relay are out of scope per the proposal.
- Discovery beacons are unauthenticated, so any LAN host can announce itself as a peer.
- Future work: folder transfers, per-transfer bandwidth caps, and Linux backends (`lock_unix.go`, `job_unix.go`).

## Demo script (5 to 7 minutes)

### 1. Build and run the tests

```powershell
go build -o lanshare.exe ./cmd/lanshare
go test -race ./...
```

All 15 packages pass under the race detector (needs `gcc`, see [development.md](development.md)).

### 2. Start two nodes and show discovery

Create a 25 MB file in Bob's shared folder so progress and worker PIDs stay on screen long enough:

```powershell
New-Item -ItemType Directory -Force .\data_bob\shared | Out-Null
fsutil file createnew .\data_bob\shared\demo_25mb.bin 26214400
```

Start Alice in one terminal and Bob in another:

```powershell
.\lanshare.exe --port 9001 --peer 127.0.0.1:9002 --data-dir .\data_alice --name Alice --ui-addr 127.0.0.1:8080
```

```powershell
.\lanshare.exe --port 9002 --peer 127.0.0.1:9001 --data-dir .\data_bob --name Bob --ui-addr 127.0.0.1:8081
```

Point at the `slog` lines on stderr with `pid=`, `ppid=`, `"peer discovered"` and `ui_url=`, then open `.\data_alice\runtime.json` (`peer_id`, `tcp_port`, `udp_port`, `ui_addr`, `pid`, `ppid`). Open `http://127.0.0.1:8080` and `http://127.0.0.1:8081` side by side.

### 3. Browse and pull

1. In Alice's UI, click **Browse** on Bob's card. `demo_25mb.bin` is listed by relative path.
2. Click **Download**.
3. In **Active Transfers**, show the progress bar, speed, ETA, the **Worker PID** and the **SHA-256 OK** badge.
4. Show the record in **Transfer History** (`.\data_alice\history\history.jsonl`) and compare hashes:

```powershell
Get-FileHash .\data_alice\downloads\demo_25mb.bin, .\data_bob\shared\demo_25mb.bin -Algorithm SHA256
```

### 4. Push with accept and reject

1. Drag a file onto Bob's card in Alice's UI.
2. Bob's **Incoming File Offer** dialog opens with a 60-second countdown.
3. Click **Reject**. Alice's history records a `cancelled` transfer.
4. Drag the file again and click **Accept Transfer**. The file lands in `.\data_bob\downloads\`.

### 5. Worker processes and the upload semaphore

While a large transfer runs, list the processes in a third terminal:

```powershell
Get-Process lanshare | Select-Object Id, ProcessName, StartTime
```

The two parents and each `--worker` child appear; the child IDs match the UI. Then run the gating test:

```powershell
go test -race -v ./internal/app -run TestUploadSemaphoreGatingAndConnectTimeoutRelease
```

With `MaxConcurrentSends=1`, a second `PULL` waits until the first worker times out and releases its permit, and `InUse` ends at 0.

The permit pool is a kernel object named `Local\lanshare-send-<peerID>`, so a second process can share it. `TestTwoProcessSendSemaphoreContention` starts a helper process that holds every permit and shows the parent blocked until the helper releases:

```powershell
go test -v ./internal/syncstate -run TestTwoProcessSendSemaphoreContention
```

### 6. Crash recovery

```powershell
go test -race -v ./cmd/lanshare -run TestE2EFaultInjectionKillSenderWorkerRetryResumeAndVerifySHA256
```

The test kills the sender worker mid-transfer. The parent reaps the exit, backs off, resumes from the `.part` offset (re-seeding SHA-256 over `[0:offset)`) in a new worker PID, and finishes with a verified 16 MiB hash and no `.part` left.

### 7. Ctrl+C shutdown with no orphans

Press Ctrl+C in both node terminals. The log shows the shutdown order (`stop_http`, `stop_udp`, `stop_tcp`, `cancel_contexts`, `stop_workers`, `wait_goroutines`, `cleanup`). `runtime.json` is gone and no process remains:

```powershell
Get-Process lanshare -ErrorAction SilentlyContinue
```
