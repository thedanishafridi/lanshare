# LANShare — P2P Multi-Process LAN File Sharing System

**Course**: Operating Systems (5th Semester, Fall, BS (CS)-5A, 2026)  
**Group Members**:
- **Member 1**: Mir Huzaifah Ali (`02-134242-103`) — Networking, Discovery & Wire Protocol
- **Member 2**: M Huzaifa (`02-134242-050`) — OS Process Management, IPC, Synchronization & Signal/Job Lifecycle
- **Member 3**: Danish Habib (`02-134242-108`) — Storage, Integrity (SHA-256), Transfer Streaming, History & Local Web UI

LANShare is a peer-to-peer multi-process file-sharing application for Local Area Networks (LANs) written in **Go 1.22+ for Windows**, featuring automatic UDP peer discovery, manual `--peer` fallback, passive-redirect TCP transfers executed in isolated child `--worker` OS processes, Windows Job Object containment, `LockFileEx` dedicated lock files, resumable transfers with SHA-256 verification, and an offline zero-dependency browser UI embedded via `//go:embed`.

See [docs/proposal.md](docs/proposal.md), [PROJECT_CONTEXT.md](PROJECT_CONTEXT.md), [ARCHITECTURE.md](ARCHITECTURE.md), and [OS_MAPPING.md](OS_MAPPING.md) for full specifications.

---

## 1. Windows Build & Quick Start

### Prerequisites
- **OS**: Windows (`GOOS=windows`)
- **Go**: Go 1.22+ (`go version`)
- **Race Detector (for tests)**: `CGO_ENABLED=1` with MSYS2/MinGW `gcc` on `PATH` (`gcc --version`)

### Build Binary
```powershell
go build -o lanshare.exe ./cmd/lanshare
```

### Run Verification Suite
```powershell
go test -race ./...
go vet ./...
gofmt -l .
```

### CLI Flags Reference
| Flag | Description | Default |
| --- | --- | --- |
| `--port` | TCP control listener port (`0` for ephemeral) | `9000` |
| `--discovery-port` | UDP broadcast discovery port (`0` to disable) | `9999` |
| `--peer` | Repeatable manual peer `ip:port` fallback | *(none)* |
| `--data-dir` | Root directory for `shared/`, `downloads/`, `outbox/`, `history/`, `runtime.json` | `./data` |
| `--name` | Human-readable peer display name | Hostname |
| `--ui-addr` | Local loopback HTTP bind address for embedded Web UI | `127.0.0.1:8080` |
| `--worker` | Internal flag used by parent `os/exec` to run a child transfer worker | `false` |

### Running Two Local Instances (PowerShell)
Run two independent nodes on the same Windows machine using distinct `--port`, `--data-dir`, `--name`, and `--ui-addr` values (both can share the same `--discovery-port` thanks to `SO_REUSEADDR`, and `--peer` guarantees immediate local linking even if broadcast is filtered):

**Terminal 1 (Alice):**
```powershell
.\lanshare.exe --port 9001 --discovery-port 9999 --peer 127.0.0.1:9002 --data-dir .\data_alice --name Alice --ui-addr 127.0.0.1:8080
```

**Terminal 2 (Bob):**
```powershell
.\lanshare.exe --port 9002 --discovery-port 9999 --peer 127.0.0.1:9001 --data-dir .\data_bob --name Bob --ui-addr 127.0.0.1:8081
```

Then open:
- **Alice UI**: `http://127.0.0.1:8080`
- **Bob UI**: `http://127.0.0.1:8081`

### Windows Firewall & Loopback / LAN Notes
- **Loopback Web UI Security**: The embedded Web UI binds to `127.0.0.1` by default and enforces loopback `Host`, loopback `Origin`, and `X-LANShare-Client: 1` on mutating `POST` requests (while allowing browser `EventSource` on `GET /api/events`). Other machines on the LAN cannot access your local dashboard.
- **LAN Firewall Rules**: When running across two separate Windows PCs on the same Wi-Fi/LAN, allow `lanshare.exe` on **Private** networks in Windows Defender Firewall so inbound UDP (`--discovery-port`) and TCP (`--port` + passive worker `:0` ephemeral data ports) are permitted.
- **Restricted Wi-Fi / Campus LANs**: If router AP isolation or firewall policies drop UDP broadcast packets, pass `--peer <remote-ip>:<tcp-port>` at startup or add the peer directly in the Web UI's **Add Peer** form.
- **Virtual Adapters (WSL / Hyper-V / VPN)**: `internal/discovery` enumerates active non-loopback IPv4 interfaces and isolates per-interface errors so virtual/disconnected adapters never break healthy LAN interfaces.

---

## 2. System Architecture Flowchart

```mermaid
flowchart TD
    subgraph Discovery["UDP Discovery & Peer State"]
        UDP["UDP Discovery (SO_REUSEADDR + Per-Interface IPv4 Broadcast)"]
        Manual["Manual --peer / Web UI Add Peer"]
        SyncState["syncstate.Store (Peer Table, Offers TTL, Transfer Registry, SendSemaphore)"]
        UDP --> SyncState
        Manual --> SyncState
    end

    subgraph ControlPlane["Parent Node Process (Single-select Supervisor Loop)"]
        TCPCtrl["TCP Control Server (HELLO, LIST_REQ/RESP, PULL_REQ, PUSH_OFFER, ACCEPT/REJECT)"]
        Sem["Upload SendSemaphore (Gates Every send-Direction Worker)"]
        Sup["transfer.Supervisor (Single-select poll Analogue + Parent-Owned Retry/Backoff)"]
        JobObj["Windows Job Object (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE)"]
        TCPCtrl --> Sup
        SyncState <--> Sup
        Sup --> Sem
        Sup --> JobObj
    end

    subgraph WorkerProc["Isolated Child Process (lanshare.exe --worker)"]
        IPC["Anonymous Pipes (stdin: run/cancel, stdout: listening/progress/completed/failed, stderr: slog)"]
        Passive["Passive Listener (:0 Single-Accept + Peer-IP Check + Constant-Time TOKEN_AUTH)"]
        Stream["Chunk Stream + io.TeeReader SHA-256 (Prefix Seed on Resume)"]
        Sup <--> IPC
        IPC --> Passive
        Passive --> Stream
    end

    subgraph StorageLayer["Windows-Safe Storage & Integrity"]
        Lock["Dedicated .lock Files (windows.LockFileEx / UnlockFileEx)"]
        Part[".part + .meta.json Staging (f.Sync + Close Handle Before os.Rename)"]
        Final["Atomic Rename into downloads/"]
        Hist["history/history.jsonl (Guarded by history.lock)"]
        Stream --> Lock
        Stream --> Part
        Part --> Final
        Sup --> Hist
    end

    subgraph WebLayer["Embedded Offline Local Web UI (127.0.0.1:8080)"]
        Broker["progress.Broker (~10/s Throttle, EMA Speed/ETA, Coalescing, Terminal Preservation)"]
        API["Go 1.22+ HTTP API + /api/events SSE (Host/Origin/POST Header Guard)"]
        Browser["Vanilla HTML/CSS/JS UI (Peer Cards, Drag-Drop, Offer Dialog, Transfers, History)"]
        Sup --> Broker
        SyncState --> API
        Hist --> API
        Broker --> API
        API <--> Browser
    end
```

---

## 3. Structured 5th-Semester OS Lab Report Outline

Use this structure directly for the course project report and viva documentation:

### Section 1 — Introduction
- Problem statement: direct peer-to-peer file exchange on a local Wi-Fi/LAN without internet connectivity or cloud intermediaries.
- Motivation for the Windows / Go / Local Web UI implementation pivot while faithfully preserving all 10 proposal objectives and all 9 Linux/POSIX operating system concepts.

### Section 2 — Scope & Project Objectives
- Reproduce the 10 verbatim Project Objectives and 7 Main Features from [docs/proposal.md](docs/proposal.md).
- Document security and reliability scope: root-jailed `shared/`, `downloads/`, `outbox/`, and `history/` directories; relative-path-only listings; Windows reserved filename sanitization; NTFS case-insensitive collision policy; loopback HTTP anti-CSRF/DNS-rebinding checks.

### Section 3 — Operating Systems Concepts Mapping (by Team Member)
Reference [OS_MAPPING.md](OS_MAPPING.md) to explain each OS concept and individual team ownership:

| OS Concept | Proposal API | Windows / Go Implementation | Owner |
| --- | --- | --- | --- |
| Process Creation & Exec | `fork()`, `execve()` | Self-exec `lanshare.exe --worker` via `os/exec` (`CREATE_NEW_PROCESS_GROUP`) | **Member 2** |
| Process Identity & Reaping | `getpid()`, `getppid()`, `waitpid()` | `os.Getpid()`/`os.Getppid()` on every `slog` & IPC event; unconditional `cmd.Wait()` reaper classifying non-zero exits as retryable | **Member 2** |
| Process Synchronization | `sem_open/wait/post`, `flock()` | Channel `SendSemaphore` gating every `send` worker + `windows.LockFileEx`/`UnlockFileEx` on dedicated `<name>.lock` & `history.lock` files | **Member 2** |
| IPC | `pipe()` | Anonymous `stdin`/`stdout` NDJSON pipes (`run`/`cancel` -> `listening`/`progress`/`completed`/`failed`) with `slog` strictly on `stderr` | **Member 2** |
| Signal Handling & Containment | `sigaction()`, `kill()` | `lifecycle.WatchSignals` (`SIGINT`/`SIGTERM`/Ctrl+C), ordered `Coordinator.Shutdown`, graceful `cancel` -> `Process.Kill()` escalation, and Windows Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`) | **Member 2** |
| Network Communication | TCP & UDP sockets | Framed TCP (`LNSH` header, 13 message types, passive `:0` `REDIRECT{port, token}` + peer IP check + single-accept) & `SO_REUSEADDR` UDP broadcast discovery | **Member 1** |
| I/O Multiplexing | `poll()` | Go runtime Windows IOCP netpoller + single-`select` parent supervisor loop (`acceptCh`, `workerMsgCh`, expiry ticker, `ctx.Done()`) | **Member 1 & Member 2** |
| File Management | `open/read/write/lseek/fstat/fsync/rename/close` | Jailed storage (`EvalSymlinks` + `os.Readlink` for NTFS junctions), `.part` + `.meta.json` sidecar, `f.Sync()`, handle close before `os.Rename` with sharing-violation retry | **Member 3** |
| File Integrity & UI | OpenSSL SHA-256, CLI | Lazy cached `crypto/sha256` (`SharedIndexer`), inline `io.TeeReader` hashing with `[0:offset)` resume seeding, hash-mismatch delete-and-restart-once, `history.jsonl`, and offline `//go:embed` vanilla Web UI + SSE | **Member 3** |

### Section 4 — System Architecture & Implementation Details
- Single binary, dual-role design (Parent Control Node + Per-Transfer Child Worker).
- Pull and Push passive-redirect flows (include Mermaid sequence diagrams from [ARCHITECTURE.md](ARCHITECTURE.md)).
- Parent-owned retry policy (exponential backoff with `crypto/rand` jitter, stable `TransferID`, single-attempt workers, auto-accept on matching resumed push offers).
- Fan-out SSE progress broker (`~10/sec` throttling, EMA transfer speed & ETA, slow-subscriber intermediate coalescing, zero dropped terminal events).

### Section 5 — Fault-Injection & Concurrency Verification Results
Document reproducible test evidence from `go test -race ./...` (all 15 packages passing):
- **Cross-Process File Locking**: `TestTwoProcessLockContention` (`internal/storage`) proving `LockFileEx` mutual exclusion across two independent OS processes.
- **Multi-Goroutine State & Semaphore Stress**: `TestStoreMultiGoroutineStressRace` (`internal/syncstate`) + `TestUploadSemaphoreGatingAndConnectTimeoutRelease` (`internal/app`).
- **Process Containment & Reaping**: `TestWorkerStdoutStderrSeparation`, `TestWorkerGracefulCancel`, `TestWorkerKillEscalation`, `TestWorkerJobObjectAndStdinEOFTermination`, and `TestWorkerNonZeroExitReapingRetryable` (`internal/ipc`).
- **Security Hardening**: NTFS junction escape (`mklink /J`), `..` traversal, Windows reserved names (`CON`–`LPT9`), NTFS case-insensitive conflicts, one-time `TOKEN_AUTH` & wrong-IP rejection, and HTTP `Host`/`Origin`/POST header guards (`internal/security`, `internal/worker`, `internal/web`).
- **End-to-End & Fault Injection**: `TestE2ETwoCompiledNodesPullPushAcceptRejectAndSSE` and `TestE2EFaultInjectionKillSenderWorkerRetryResumeAndVerifySHA256` (`cmd/lanshare`) proving live `Process.Kill()` recovery, `.part` offset resume, new worker PID, and verified 16 MiB SHA-256 match.

### Section 6 — Limitations & Future Work
- Plaintext TCP on trusted LAN (TLS/mTLS encryption and internet relay are intentionally out of scope per proposal).
- Future enhancements: recursive folder transfer packaging, configurable per-transfer bandwidth caps, and POSIX/Linux build-tag backends (`lock_unix.go`, `job_unix.go`) for cross-platform deployment.

---

## 4. Step-by-Step Lab Demo Script

Run this exact walkthrough during the live lab evaluation/viva (estimated time: 5–7 minutes):

### Step 1 — Build & Automated Sanity Check
```powershell
go build -o lanshare.exe ./cmd/lanshare
go test -race ./...
```
Point out that all 15 packages pass under Go's CGO race detector (`-race`).

### Step 2 — Start Two Nodes & Verify Automatic Discovery
1. Prepare a sample file in Bob's shared directory (e.g. a 20–50 MB file so live progress and worker PIDs are clearly visible):
   ```powershell
   New-Item -ItemType Directory -Force .\data_bob\shared | Out-Null
   fsutil file createnew .\data_bob\shared\demo_25mb.bin 26214400
   ```
2. Start **Alice** (Terminal 1) and **Bob** (Terminal 2):
   ```powershell
   # Terminal 1 (Alice)
   .\lanshare.exe --port 9001 --discovery-port 9999 --peer 127.0.0.1:9002 --data-dir .\data_alice --name Alice --ui-addr 127.0.0.1:8080

   # Terminal 2 (Bob)
   .\lanshare.exe --port 9002 --discovery-port 9999 --peer 127.0.0.1:9001 --data-dir .\data_bob --name Bob --ui-addr 127.0.0.1:8081
   ```
3. Show the structured `slog` output on stderr containing `pid=`, `ppid=`, `"peer discovered"`, and `ui_url=`.
4. Inspect `.\data_alice\runtime.json` to show live runtime metadata (`peer_id`, `tcp_port`, `udp_port`, `ui_addr`, `pid`, `ppid`).
5. Open `http://127.0.0.1:8080` (Alice) and `http://127.0.0.1:8081` (Bob) side by side in the browser.

### Step 3 — Demonstrate Shared File Browsing & PULL Transfer
1. In **Alice's UI**, click **Browse** on **Bob's** peer card to list `demo_25mb.bin` (relative path only).
2. Click **Download** on `demo_25mb.bin`.
3. Observe in **Active Transfers**: live progress bar, EMA speed, ETA, distinct **Worker PID**, and green **SHA-256 OK** badge upon completion.
4. Show the completed record in **Transfer History** (backed by `.\data_alice\history\history.jsonl`) and confirm `.\data_alice\downloads\demo_25mb.bin` matches `Get-FileHash .\data_bob\shared\demo_25mb.bin -Algorithm SHA256`.

### Step 4 — Demonstrate Drag-and-Drop PUSH with Accept / Reject & TTL Modal
1. Drag any local file onto **Bob's** peer card in **Alice's UI**.
2. In **Bob's UI**, the native `<dialog>` **Incoming File Offer** modal opens immediately with a live ~60-second TTL countdown.
3. Click **Reject** first -> confirm Alice records a `cancelled` transfer in History.
4. Drag the file onto **Bob's** card again and click **Accept Transfer** -> observe streaming, Worker PID, SHA-256 verification, and final file in `.\data_bob\downloads\`.

### Step 5 — Demonstrate Multi-Process Worker PIDs & Upload Semaphore Gating
1. While a large transfer is running, run in a 3rd PowerShell terminal:
   ```powershell
   Get-Process lanshare | Select-Object Id, ProcessName, StartTime
   ```
   Show the two parent `lanshare` processes plus separate child `--worker` processes (matching the **Worker PID** shown in the UI).
2. Run the automated upload semaphore gating proof:
   ```powershell
   go test -race -v ./internal/app -run TestUploadSemaphoreGatingAndConnectTimeoutRelease
   ```
   Highlight that with `MaxConcurrentSends=1`, a second `PULL` queues until the first worker times out and releases its permit, with zero permit leaks (`InUse == 0`).

### Step 6 — Demonstrate Worker Crash Recovery (Fault Injection & Resume)
Run the automated compiled-binary fault-injection test:
```powershell
go test -race -v ./cmd/lanshare -run TestE2EFaultInjectionKillSenderWorkerRetryResumeAndVerifySHA256
```
Explain the live log line:
- Kills the active sender child worker OS process (`Process.Kill()`) mid-transfer after bytes have streamed into `.part`.
- Parent reaps the non-zero exit, retries with exponential backoff, resumes from the `.part` offset (re-seeding SHA-256 over `[0:offset)`), spawns a new sender worker PID, and finishes with a verified 16 MiB SHA-256 checksum and zero leftover `.part` files.

### Step 7 — Demonstrate Ctrl+C Graceful Shutdown & Zero Orphan Workers
1. Press `Ctrl+C` in Terminal 1 (Alice) and Terminal 2 (Bob).
2. Point out the ordered `slog` shutdown sequence (`stop_http` -> `stop_udp` -> `stop_tcp` -> `cancel_contexts` -> `stop_workers` -> `wait_goroutines` -> `cleanup` with `pid`/`ppid`).
3. Verify `runtime.json` was removed and zero orphan `lanshare` processes remain:
   ```powershell
   Get-Process lanshare -ErrorAction SilentlyContinue
   ```
