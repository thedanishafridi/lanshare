# LANShare — System Architecture (v5)

This document defines the **v5 architecture** for **LANShare**, a peer-to-peer multi-process LAN file-sharing application written in Go 1.26+ for Windows (`//go:build windows` for OS-specific files) with a zero-dependency local Web UI.

---

## 1. Governance & Engineering Rules

### 1.1 Build logs
The step-by-step logs kept during the original build (state, decisions, history) are archived in `docs/history/build-logs/`. They describe the code as it was then; this document and the code are current.

### 1.2 Global Protocol Evolution Rule (Mandatory)
**Any protocol gap discovered during implementation or testing MUST be resolved by updating `internal/protocol`, its unit/round-trip tests, and this document (`docs/architecture.md`) — never by introducing ad-hoc side-channel workarounds or undocumented payload hacks.**

### 1.3 Local-Only Workflow Rule
All development and git checkpoints remain local-first within the project repository (`git add -A` / `git commit` only; no unrequested remote pushes).

---

## 2. High-Level v5 Architecture

LANShare ships as a single executable (`lanshare.exe`) operating in two roles:

1. **Parent Node Process** (default mode):
   - Runs UDP broadcast discovery + manual peer list (`--peer`).
   - Runs the non-blocking **TCP Control Server** (`--port`).
   - Owns the OS-level **Upload Semaphore** (bounding concurrent `send`-direction workers).
   - Owns the **Windows Job Object** and **Lifecycle Manager** (`internal/lifecycle`) for child process spawning, pipe supervision, reaping, and signal-driven clean shutdown.
   - Manages pending incoming `PUSH_OFFER` approvals (~60s TTL), active transfer state, and persistent transfer history (`history/history.jsonl`).
   - Serves the local **Web UI & HTTP/SSE API** (`--ui-addr`, default `127.0.0.1:8080`).
2. **Child Worker Process** (`lanshare.exe --worker`):
   - Spawned per transfer via self-exec (`os.Executable()` + `--worker`), placed in the parent's Windows Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`).
   - Receives its immutable transfer configuration as a single JSON line on **stdin pipe** (`os.Stdin`).
   - Streams structured NDJSON status, ephemeral port, progress/speed/ETA, worker PID, SHA-256 verification, and terminal result events back to the parent on **stdout pipe** (`os.Stdout`).
   - Performs the actual chunked TCP file I/O, OS file locking (`LockFileEx`), atomic `.part` + `fsync` + rename, and streaming SHA-256 hashing in complete process isolation.

```text
+-----------------------------------------------------------------------------+
|  Parent Process: lanshare.exe (PID P)                                       |
|                                                                             |
|  +-----------------+   +-------------------+   +-------------------------+  |
|  | UDP Discovery   |   | TCP Control Srv   |   | Local Web UI / SSE API  |  |
|  | (:discovery)    |   | (:port)           |   | (127.0.0.1:8080)        |  |
|  +-----------------+   +---------+---------+   +------------+------------+  |
|                                  |                          |               |
|                        +---------v--------------------------v------------+  |
|                        | internal/app.Node (Orchestrator & State Store)  |  |
|                        +----+--------------------+------------------+----+  |
|                             |                    |                  |       |
|              +--------------v------+    +--------v--------+   +-----v----+  |
|              | Upload Semaphore    |    | internal/worker |   | history/ |  |
|              | (Win32 Semaphore)   |    | Supervisor      |   | jsonl    |  |
|              +---------------------+    +--------+--------+   +----------+  |
|                                                  |                          |
|                              +-------------------v-------------------+      |
|                              | internal/lifecycle (Job Object,       |      |
|                              | Signals, Child Tracking & Reaping)    |      |
|                              +-------------------+-------------------+      |
+--------------------------------------------------|--------------------------+
                                                   | stdin/stdout pipes (NDJSON)
                           +-----------------------+-----------------------+
                           |                                               |
            +--------------v--------------+                 +--------------v--------------+
            | Child Worker #1 (--worker)  |                 | Child Worker #2 (--worker)  |
            | PID W1 (in Job Object)      |                 | PID W2 (in Job Object)      |
            | Listen :0 (Passive) or Dial |                 | Listen :0 (Passive) or Dial |
            | LockFileEx + SHA-256 + .part|                 | LockFileEx + SHA-256 + .part|
            +-----------------------------+                 +-----------------------------+
```

---

## 3. Package Layout & Dependency Direction

Dependencies flow strictly downward (no circular imports):

| Package | Responsibility | Primary Owner |
| --- | --- | --- |
| `cmd/lanshare` | CLI flag parsing (`--port`, `--discovery-port`, `--peer`, `--data-dir`, `--name`, `--ui-addr`, `--worker`), `slog` bootstrap (`pid`/`ppid` to `os.Stderr`), dispatches either `worker.RunChild` (`--worker`) or `app.Node` (`Start`/`Stop`). | Shared |
| `internal/model` | Domain structs (`Peer`, `FileEntry`, `IncomingOffer` with ~60s TTL, `TransferJob` with stable `TransferID` & `WorkerPID`, `ProgressEvent`, `HistoryRecord`), `TransferState` finite state machine & transition validation, and `crypto/rand` RFC 4122 UUID v4 generator. | Shared |
| `internal/config` | `Config`, `DataDirs` (`shared/`, `downloads/`, `outbox/`, `history/`), repeatable `--peer` flag parsing & validation, and `slog` logger factory writing to `os.Stderr` with `pid` and `ppid`. | Shared |
| `internal/protocol` | Wire framing, control & data message structs, UDP discovery beacon schema, constants, validation & limits. Zero business-logic dependencies. | Member 1 |
| `internal/security` | Windows-safe path jailing (`EvalSymlinks` + nearest-ancestor containment), relative-path-only listing sanitizer, Windows filename/reserved-name validation & sanitization, max file size & NTFS case-insensitive conflict policy (`rename`/`overwrite`/`reject`), and local HTTP `Host`/`Origin`/`X-LANShare-Client: 1` middleware. | Shared |
| `internal/syncstate` | Thread-safe (`sync.RWMutex`) runtime state store: multi-address peer table keyed by `PeerID` with heartbeat/TTL expiry, pending offers map with TTL & control-disconnect cleanup, active transfer job registry (`TransferID`, `WorkerPID`), lock-free snapshot getters (`PeersSnapshot`, `TransfersSnapshot`, `OffersSnapshot`), and `SendSemaphore`, a named Win32 semaphore kernel object (`Local\lanshare-send-<peerID>`) gating every `send`-direction worker. | Member 2 |
| `internal/ipc` | Windows child worker process spawner & supervisor (`//go:build windows`): `os/exec` with `CREATE_NEW_PROCESS_GROUP`, Windows Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`), NDJSON `stdin`/`stdout` IPC pipes with child `slog` strictly on `stderr`, graceful `cancel` + `stdin`-EOF with `Kill()` escalation, and unconditional `cmd.Wait()` reaper classifying non-zero exits as retryable. | Member 2 |
| `internal/storage` | Dedicated `.lock` file manager (`windows.LockFileEx`/`UnlockFileEx` in `//go:build windows`, NEVER locking `.part` or target data files directly), `SharedIndexer` with lazy SHA-256 caching keyed by `(relPath, size, modTimeUnix)`, `.part` + `.meta.json` staging with `f.Sync()`, handle-close-before-rename, sharing-violation retries (12 attempts for sharing and lock violations, 3 for a bare `ACCESS_DENIED` so real permission errors fail fast), and `history/history.jsonl` store guarded by `history/history.lock` (lines over 1 MiB are skipped, not fatal). | Member 3 & Member 2 |
| `internal/discovery` | UDP broadcast announcer/listener, peer table with TTL expiry, manual `--peer` and Web UI `ip:port` peer registration. | Member 1 |
| `internal/desktop` | Windows shell actions behind the `Shell` interface (open with `ShellExecute`, select in Explorer, open folder, move to the Recycle Bin) and the list of file types that are never opened. Tests inject a fake, so they open no windows. | Shared |
| `internal/progress` | Fan-out SSE event `Broker` with per-subscriber bounded queues, ~10/sec per-job intermediate progress throttling, EMA speed & ETA calculation, slow-subscriber intermediate coalescing, and guaranteed preservation of terminal events (`completed`, `failed`, `cancelled`). | Member 3 |
| `internal/lifecycle` | Graceful shutdown `Coordinator` using `signal.NotifyContext` (`SIGINT`, `SIGTERM`, Windows Ctrl+C) and `sync.WaitGroup` to stop HTTP/UDP/TCP listeners, cancel active contexts, stop/reap workers via Job Object, and log shutdown steps with `pid`/`ppid`. | Member 2 |
| `internal/transfer` | Pure stream & protocol handlers (`SendFile`/`ReceiveFile` with `SetDeadline` + `io.TeeReader` SHA-256, `ExchangeHello`, `RequestFileList`/`ServeListResponse`, `SendPushOffer`/`HandlePushOffer`) plus the parent single-`select` `Supervisor` loop (`supervisor.go`) multiplexing control accepts, worker pipe events/reaper exits, offer-expiry ticker, and `ctx.Done()`, gating all `send`-direction workers with `SendSemaphore`, sending `REDIRECT{port, token}`, tracking `WorkerPID`, and persisting `history.jsonl`. | Member 1, Member 2 & Member 3 |
| `internal/worker` | Child `--worker` runtime (`worker.go`): reads `run` JSON on `stdin` (cancels on `cancel` or `stdin` EOF), logs strictly to `os.Stderr`, emits NDJSON `listening`/`progress`/`completed`/`failed` on `stdout`; `listen` mode binds `:0`, enforces single-accept, control-peer IP verification, constant-time `TOKEN_AUTH{transfer_id, token}`, and connect timeout; `dial` mode dials redirected port and authenticates. | Member 2 & Member 3 |
| `internal/web` | Go 1.26+ `net/http` + `//go:embed` local Web UI & REST/SSE server bound to `127.0.0.1` by default, guarded by `internal/security` `Host`/`Origin`/POST `X-LANShare-Client: 1` middleware, streaming multipart uploads via `http.MaxBytesReader` into `outbox/` (with a 30 s idle read deadline per body read, so a stalled upload gets a 408 instead of holding the handler), and serving the offline vanilla HTML/CSS/JS UI. | Member 3 |
| `internal/app` | Top-level `Node` orchestrator wiring all subsystems (`config`, `syncstate`, `storage`, `discovery`, `transfer.Supervisor`, `progress.Broker`, `lifecycle.Coordinator`, `web.Server`) via `Node.Start(ctx)` and `Node.Stop()`. | Shared |

### 3.1 Repository Directory Tree

```text
.
├── .github/workflows/ci.yml   # Windows CI running scripts/check.ps1 -Race
├── AGENTS.md
├── README.md
├── go.mod
├── scripts/check.ps1         # gofmt, vet, staticcheck, tests
├── docs/
│   ├── architecture.md       # this file
│   ├── os-mapping.md
│   ├── project-context.md
│   ├── lab-guide.md
│   ├── development.md
│   ├── proposal.md
│   ├── media/ui.png
│   └── history/build-logs/   # archived build-time STATE, DECISIONS, HISTORY
├── cmd/
│   └── lanshare/
│       ├── main.go               # CLI entrypoint wiring lifecycle.WatchSignals, app.Node (normal mode), and worker.RunWithOptions (--worker)
│       └── e2e_test.go           # Compiled-binary E2E (HELLO, LIST, PULL, PUSH accept/reject, SSE) and kill-sender-worker fault-injection tests
└── internal/
    ├── model/
    │   ├── model.go              # Peer, FileEntry, IncomingOffer, TransferJob, ProgressEvent, HistoryRecord
    │   ├── state.go              # TransferState enum & allowed transition validation
    │   ├── uuid.go               # crypto/rand RFC 4122 UUID v4 generator
    │   ├── model_test.go
    │   ├── state_test.go
    │   └── uuid_test.go
    ├── config/
    │   ├── config.go             # Config, DataDirs ({shared,downloads,outbox,history}), flag parsing/validation
    │   ├── logger.go             # slog factory writing to os.Stderr with pid & ppid
    │   └── config_test.go
    ├── protocol/
    │   ├── discovery.go          # UDP DiscoveryBeacon (PeerID, Name, TCPPort, Version, TimestampUnix)
    │   ├── frame.go              # Binary TCP framing (LNSH magic, version, MsgType, length, CHUNK codec, token gen)
    │   ├── messages.go           # Wire payloads (HELLO..ERR, FileMeta, Offset on PULL_REQ/ACCEPT)
    │   ├── ipc.go                # NDJSON stdin/stdout ParentCommand (run/cancel) & WorkerEvent (listening/progress/completed/failed)
    │   ├── http.go               # Local HTTP routes & SSE contracts (snapshot/peers/offer/progress/transfer_done/history)
    │   └── protocol_test.go      # Round-trip, truncation, invalid type, malformed JSON tests
    ├── security/
    │   ├── path.go               # EvalSymlinks + nearest-ancestor root jail (blocks .., symlinks, NTFS junctions)
    │   ├── filename.go           # Windows illegal/control char, trailing dot/space & reserved device name guards
    │   ├── policy.go             # Max file size checks & NTFS case-insensitive conflict policy (rename/overwrite/reject)
    │   ├── listing.go            # Relative-path-only LIST_RESP / /api/peers/{id}/files sanitizer & ListSharedFiles
    │   ├── http.go               # Loopback Host/Origin validation & X-LANShare-Client: 1 POST-only middleware
    │   └── security_test.go      # Traversal, junction/symlink, listing, reserved name, NTFS collision, HTTP tests
    ├── syncstate/
    │   ├── state.go              # Peer table (multi-addr, TTL), pending offers (TTL + disconnect cleanup), transfer registry, snapshot getters
    │   ├── semaphore.go          # Win32 named-semaphore SendSemaphore gating every send-direction worker
    │   └── syncstate_test.go     # Multi-goroutine -race stress tests
    ├── ipc/
    │   ├── job_windows.go        # Windows Job Object (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE) (//go:build windows)
    │   ├── supervisor_windows.go # os/exec CREATE_NEW_PROCESS_GROUP spawner, NDJSON stdin/stdout, stderr slog, graceful cancel + Kill escalation, cmd.Wait reaper
    │   └── ipc_test.go           # TestHelperProcess tests (stdout/stderr split, graceful stop, kill escalation, Job Object/EOF, non-zero exit)
    ├── storage/
    │   ├── lock_windows.go       # Dedicated .locks/<hash>.lock / history.lock manager via windows.LockFileEx/UnlockFileEx + sharing-violation retries (//go:build windows)
    │   ├── indexer.go            # SharedIndexer (shared/) with lazy SHA-256 cache keyed by (relPath, size, modTimeUnix)
    │   ├── part.go               # .part + .meta.json staging, resume metadata validation, f.Sync(), close-before-rename atomic commit
    │   ├── history.go            # history/history.jsonl append/read store guarded by history/history.lock
    │   └── storage_test.go       # Lazy cache, resume mismatch, fsync/rename, history, and 2-process LockFileEx contention tests
    ├── discovery/
    │   ├── udp_windows.go        # net.ListenConfig Control setting SO_REUSEADDR + SO_BROADCAST (//go:build windows)
    │   ├── interfaces.go         # Active non-loopback IPv4 interface enumeration & broadcast computation with per-interface error isolation
    │   ├── discovery.go          # Periodic UDP beacons, manual --peer targets, self-PeerID ignore, syncstate upsert & stale expiry
    │   ├── ratelimit.go          # Per-source-IP token bucket for incoming beacons
    │   ├── ratelimit_test.go     # Flood throttling and discovered-peer cap tests
    │   └── discovery_test.go     # Loopback UDP, SO_REUSEADDR multi-bind, interface isolation, self-ignore & expiry tests
    ├── progress/
    │   ├── broker.go             # Fan-out SSE Broker, ~10/sec throttling, EMA speed/ETA, slow-client coalescing & terminal preservation
    │   └── broker_test.go        # Fan-out, EMA/throttling, and slow-client terminal preservation tests
    ├── lifecycle/
    │   ├── shutdown.go           # signal.NotifyContext + sync.WaitGroup ordered graceful shutdown Coordinator with pid/ppid slog
    │   └── lifecycle_test.go     # Ordered shutdown, idempotency, and pid/ppid log verification tests
    ├── transfer/
    │   ├── stream.go             # SendFile & ReceiveFile (SetDeadline, io.TeeReader SHA-256, .part/.meta.json/.locks/<hash>.lock, HASH_REPORT/ACK/ERR)
    │   ├── control.go            # ExchangeHello (HELLO) and RequestFileList/ServeListResponse (LIST_REQ/LIST_RESP via security)
    │   ├── offer.go              # SendPushOffer & HandlePushOffer (PUSH_OFFER -> ACCEPT/REJECT, TTL & control-drop monitor)
    │   ├── retry.go              # RetryPolicy (exponential backoff + jitter), SeedSHA256Prefix, and .part/.meta.json resume validation
    │   ├── supervisor.go         # Supervisor type, config, constructor, Start/Stop, and the single-select parent loop
    │   ├── supervisor_control.go # Inbound control conns (HELLO, LIST, PULL_REQ), outbound probe/list, control errors
    │   ├── supervisor_offers.go  # Inbound PUSH_OFFER intake, auto-accept resume, Accept/RejectOffer, accepted-push memory
    │   ├── supervisor_pull.go    # StartPull and the parent-owned pull retry loop, PULL_REQ/REDIRECT exchange
    │   ├── supervisor_push.go    # StartPush and the parent-owned push retry loop, PUSH_OFFER negotiation, source stat
    │   ├── supervisor_retry.go   # Retry backoff scheduling and handshaking transition
    │   ├── supervisor_workers.go # activeWorker, worker spawn, IPC message handling/reaping, cancel, send-permit release
    │   ├── supervisor_history.go # Terminal finalization (completed/failed/cancelled) and best-effort history append
    │   ├── retry_test.go         # Backoff/jitter and prefix SHA-256 unit tests
    │   └── transfer_test.go      # net.Pipe & 127.0.0.1 TCP tests (HELLO, LIST, Send/Receive, resume, hash mismatch, TTL/drop)
    ├── worker/
    │   ├── worker.go             # Run(ctx, in, out) for --worker (single attempt; listen/dial, single-accept, peer-IP check, ConstantTimeCompare TOKEN_AUTH, timeout, stdin cancel/EOF)
    │   └── worker_test.go        # End-to-end worker, token auth, wrong-IP rejection, connect timeout, and stdin cancel/EOF tests
    ├── secure/                   # Device keys, TLS 1.3 with fingerprint checks, the list of paired devices
    ├── phone/                    # A phone's way in: one-use codes, sessions, its own HTTP server and page
    ├── qr/                       # QR codes (version 4, level M) as an SVG path
    ├── tray/                     # Notification area icon, its menu and Windows notifications
    ├── desktop/                  # Opens files and folders through the Windows shell
    ├── web/
    │   ├── server.go             # Go 1.26+ net/http + //go:embed UI server, streaming multipart push (MaxBytesReader), security middleware & SSE /api/events
    │   ├── server_test.go        # httptest API, security, multipart limit, and live SSE snapshot/event tests
    │   └── static/
    │       ├── index.html        # Offline vanilla HTML dashboard + native <dialog> incoming offer modal
    │       ├── styles.css        # Zero-dependency dark LAN dashboard CSS + dialog:modal/::backdrop scroll containment
    │       ├── bee.js            # The logo's flight: press the bee and it tours the page (canvas, runs only while flying)
    │       └── app.js            # Vanilla JS client: peer cards, drag-and-drop push, file browser, live transfers, offer TTL modal, history, SSE auto-reconnect
    └── app/
        ├── node.go               # Node.Start(ctx)/Stop() wiring config, syncstate, discovery, storage, transfer.Supervisor, progress.Broker, lifecycle.Coordinator, web.Server & runtime.json
        ├── web_adapter.go        # Adapter connecting app.Node to internal/web.Backend
        ├── node_test.go          # Loopback Node.Start/Stop, runtime.json, Broker/Lifecycle shutdown & live Web UI tests
        ├── integration_test.go   # TestMain re-exec real-worker PULL, PUSH, and upload-semaphore gating tests
        └── resume_retry_test.go  # 127.0.0.1 tests for resume offset, prefix SHA-256, metadata mismatch, hash restart-once, auto-accept & retry backoff
```

---

## 4. `internal/app` Incremental Wiring (`Node.Start` / `Node.Stop`)

`app.Node` (`internal/app/node.go`) is the single composition root. It is structured with optional/pluggable subsystem slots so each development prompt can wire one layer at a time while keeping the binary buildable and integration-testable at every commit.

### 4.1 `NodeConfig`
Populated from CLI flags:
- `NodeID` (UUID v4 via `crypto/rand`)
- `Name` (display name; defaults to hostname)
- `ControlPort` (`--port`)
- `DiscoveryPort` (`--discovery-port`)
- `StaticPeers` (repeatable `--peer ip:port`)
- `DataDir` (`--data-dir`)
- `UIAddr` (`--ui-addr`, default `127.0.0.1:8080`)
- `MaxConcurrentUploads` (upload semaphore capacity, default e.g. `3`)
- `OfferTTL` (default `60s`)
- `WorkerConnectTimeout` (default `15s`)

### 4.2 Incremental Wiring Order in `Node.Start(ctx)`
Each phase initializes cleanly and exposes bound addresses/state to subsequent phases:

1. **Filesystem Bootstrap (`internal/storage`)**: Ensure `<data-dir>/{shared,downloads,outbox,history}` exist and are writable; clean up orphaned stale `.part` files if safe.
2. **Lifecycle & OS Containment (`internal/lifecycle`)**: Create Windows Job Object with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, start signal listener (`SIGINT`/`SIGTERM`), initialize child process registry.
3. **Synchronization & History (`internal/syncstate`, `internal/storage/history.go`)**: Initialize the upload `SendSemaphore` (`maxUploads`, a named Win32 semaphore created with `CreateSemaphoreW`) and open/validate `history/history.jsonl`.
4. **Worker Supervisor (`internal/transfer/supervisor.go`, `internal/ipc`)**: Bind supervisor to `lifecycle` (for Job Object assignment & reaping), upload semaphore (for `send`-direction gating), transfer state store, and `history` writer.
5. **TCP Control Server (`internal/transfer/control.go`)**: Bind TCP control listener on `:<port>` (supports `:0` in tests so actual bound port is discovered before advertising), attach handlers for `LIST_REQ`, `PULL_REQ`, `PUSH_OFFER`.
6. **Discovery Service (`internal/discovery`)**: Register static `--peer` entries, bind UDP discovery socket on `:<discovery-port>` (when enabled), begin broadcasting beacons containing `NodeID`, `Name`, and actual bound `ControlPort`.
7. **Web UI & SSE Server (`internal/web`)**: Bind local HTTP server on `--ui-addr` (`127.0.0.1:8080` or `127.0.0.1:0` in tests), attach read/action callbacks to `Node`.
8. **Runtime Metadata (`runtime.json`)**: Atomically write `<data-dir>/runtime.json` with `{pid, node_id, name, control_addr, discovery_port, ui_addr, data_dir, started_at}` for CLI diagnostics and automated integration tests.

### 4.3 Deterministic Reverse-Order Shutdown in `Node.Stop(ctx)`
1. Mark node shutting down; reject new incoming offers and new HTTP transfer requests.
2. Stop UDP discovery broadcasts/listener.
3. Stop HTTP Web UI server (`http.Server.Shutdown`) and close SSE streams.
4. Close TCP control listener (stop accepting new peer control sessions).
5. Cancel pending incoming offers (sending `PUSH_REJECT` / timeout).
6. Signal active child workers to drain/exit via `lifecycle.Shutdown(ctx)`; wait up to grace deadline, then terminate remaining workers and close the Job Object handle so **zero orphan child processes** survive.
7. Release OS handles (semaphore, locks) and remove `<data-dir>/runtime.json`.

---

## 5. `internal/lifecycle` Design

`internal/lifecycle` encapsulates all OS process-containment, signal handling, and reaping semantics on Windows (`//go:build windows`):

- **Windows Job Object**:
  - Created via `windows.CreateJobObject(nil, nil)`.
  - Configured with `JOBOBJECT_EXTENDED_LIMIT_INFORMATION` setting `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` via `windows.SetInformationJobObject`.
  - Every spawned worker process is assigned via `windows.AssignProcessToJobObject(jobHandle, procHandle)` immediately upon start (using suspended/race-safe assignment or immediate handle assignment before work begins).
  - Guarantees OS-enforced cleanup: even if the parent crashes or is killed (`SIGKILL`/Task Manager), Windows automatically terminates all child worker processes when the parent's Job Object handle closes.
- **Signal Handling**:
  - Uses `os/signal.NotifyContext` watching `os.Interrupt` (`SIGINT` / Ctrl+C) and `syscall.SIGTERM` (plus Windows console break events where applicable).
  - Triggers `Node.Stop(shutdownCtx)` once, cleanly avoiding double-shutdown races.
- **Child Tracking & Reaping**:
  - Maintains a mutex-protected map of `TransferID -> *ManagedChild{PID, Cmd, Cancel, Done}`.
  - Every spawned child has a dedicated reaper goroutine calling `cmd.Wait()` (backed by `WaitForSingleObject` + `GetExitCodeProcess` on Windows), preventing handle leaks/zombies, capturing exit codes, updating worker status if a worker dies unexpectedly without sending `DONE`, and notifying subscribers.
  - Exposes `Kill(transferID)` (equivalent to `kill()` on a specific child) to support user-initiated cancel or timeout abort.
- **Process Identity**:
  - Exposes `os.Getpid()` and `os.Getppid()` (`getpid()` / `getppid()`) reported in worker IPC events and displayed in the Web UI / logs.

---

## 6. `internal/worker` Design

`internal/worker` implements both the **Parent-side Supervisor** and the **Child-side `--worker` Runtime**.

### 6.1 Worker Modes
A worker runs in one of four explicit `(direction, role)` modes defined in `internal/protocol/ipc.go`:
1. `direction="send"`, `role="listen"` — Serving a remote peer's `PULL_REQ` (worker listens on `:0`, emits `listening{port}`, waits for requester to dial with `TOKEN_AUTH`, streams file from `shared/` starting at `offset`). **Gated by upload semaphore.**
2. `direction="receive"`, `role="listen"` — Receiving a remote peer's accepted `PUSH_OFFER` (worker listens on `:0`, emits `listening{port}`, waits for sender to dial with `TOKEN_AUTH`, writes `.part` from `offset` -> `fsync` -> rename into `downloads/`).
3. `direction="send"`, `role="dial"` — Sending a local file from `outbox/` to a remote peer after receiving `ACCEPT{offset}` + `REDIRECT{port, token}` (worker dials remote data port, authenticates with `TOKEN_AUTH`, streams from `offset`). **Gated by upload semaphore.**
4. `direction="receive"`, `role="dial"` — Downloading a remote file after sending `PULL_REQ{offset}` and receiving `REDIRECT{port, token}` (worker dials remote data port, authenticates with `TOKEN_AUTH`, writes `.part` from `offset` -> `fsync` -> rename into `downloads/`).

> **Upload Semaphore Invariant**: **Every `send`-direction worker** (both `send/listen` and `send/dial`) MUST hold an upload semaphore permit for its entire active lifetime. The parent acquires the Win32 semaphore permit before spawning (with a configurable wait/context cancellation so blocked requests do not leak), and releases the permit unconditionally via `defer` when the worker exits/is reaped (or fails to spawn).

### 6.2 Stdin / Stdout Anonymous Pipe IPC (NDJSON)
- Parent creates anonymous pipes via `cmd.StdinPipe()` and `cmd.StdoutPipe()` (plus `cmd.StderrPipe()` captured for diagnostics; worker logs go strictly to `os.Stderr`).
- **Parent -> Child (stdin)** (`protocol.ParentCommand`):
  - `run`:
    ```json
    {
      "type": "run",
      "role": "listen",
      "direction": "send",
      "transfer_id": "uuid-v4",
      "offset": 0,
      "peer_addr": "192.168.1.42:9000",
      "token": "64-hex-char-random-token",
      "file_rel_path": "docs/report.pdf",
      "size": 1048576,
      "mod_time_unix": 1765980100,
      "expected_sha256": ""
    }
    ```
  - `cancel`: `{"type":"cancel","transfer_id":"uuid-v4"}`
- **Child -> Parent (stdout)** (`protocol.WorkerEvent`):
  - `listening`: `{"type":"listening","transfer_id":"...","worker_pid":1234,"port":54321}` (listen-role workers only; parent sends `REDIRECT{port, token}` upon receiving this)
  - `progress`: `{"type":"progress","transfer_id":"...","worker_pid":1234,"bytes_done":262144,"total_bytes":1048576,"speed_bps":5242880,"eta_seconds":0.15}`
  - `completed`: `{"type":"completed","transfer_id":"...","worker_pid":1234,"sha256":"...","bytes_done":1048576,"total_bytes":1048576}`
  - `failed`: `{"type":"failed","transfer_id":"...","worker_pid":1234,"error":"..."}`

### 6.3 Passive Redirect Security Controls (Enforced in `listen` Worker)
Every `listen`-role worker binding `0.0.0.0:0` enforces all four controls:
1. **Connect Timeout**: `listener.SetDeadline(time.Now().Add(connectTimeout))`. If no valid connection completes authentication before the deadline, the worker closes the listener, emits `failed`, and exits.
2. **Source-IP Check**: On `Accept()`, extract the remote IP (`net.SplitHostPort` / `netip.Addr`). If it does not equal the control peer IP from `peer_addr` (normalized for IPv4/IPv6 mapped forms), immediately close the rogue connection without consuming the token and continue waiting until deadline (bounded retries).
3. **One-Time Token Bound to `TransferID`**: The connecting peer must send `TOKEN_AUTH{transfer_id, token}` within an auth deadline. Verified with constant-time comparison (`crypto/subtle.ConstantTimeCompare`). Invalid auth returns `ERR` and closes the connection.
4. **Single-Accept**: As soon as a valid, authenticated peer connects, the worker **immediately closes the TCP listener** so no second connection can ever be accepted on that ephemeral port.

### 6.4 File Safety, Locking & Integrity Inside Worker
- **Dedicated `.lock` File Rule (Windows-safe)**: LANShare ALWAYS acquires `windows.LockFileEx`/`UnlockFileEx` on a dedicated `.lock` file (and `history/history.lock` for history), NEVER on the `.part` or target data file itself, avoiding Windows lock/sharing violations on readers, writers, and `os.Rename`. Per-file lock files live in `<data-dir>/.locks/` under a name hashed from the target path (`<sha256-prefix>.lock`), so they never appear next to the user's files in `downloads/` or `outbox/`.
- **Send side**: Reads from `shared/` (or `outbox/`) via `SharedIndexer` / `security.ResolveSafeFilePath`, seeks to `offset` (`lseek`), streams `CHUNK` frames while computing full-file SHA-256, sends `HASH_REPORT{transfer_id, sha256, total_bytes}`, awaits `ACK{ok: true}` (or `ERR`), and closes.
- **Receive side**: Owns `<dest>.part` + `<dest>.meta.json` (`TransferID`, `Size`, `ModTimeUnix`, `BytesWritten`) inside `<data-dir>/downloads/` guarded by a hashed lock file in `<data-dir>/.locks/`. Validates `(TransferID, Size, ModTimeUnix)` before resuming at `offset`, seeks to `offset`, writes `CHUNK` frames, verifies computed SHA-256 against `HASH_REPORT.sha256` and total bytes:
  - **On match**: calls `f.Sync()` (`FlushFileBuffers` / `fsync`), closes the `.part` handle strictly BEFORE `os.Rename`, atomically renames `.part` to final destination (with NTFS conflict policy and brief Windows sharing-violation retries), removes `.meta.json`, unlocks the file lock, sends `ACK{ok: true}`, emits `completed{sha256}`.
  - **On mismatch / I/O error / disconnect**: closes `.part` handle, deletes `.part` + `.meta.json` on hash mismatch/cancel (or preserves them after `f.Sync()` on transient disconnect for verified resume), unlocks the file lock, sends `ERR`, emits `failed{error}`.

### 6.5 Resumable Transfers & Parent-Owned Retry (`internal/transfer/retry.go`, `supervisor.go`)
- **Single-Attempt Workers / Parent-Owned Retry**: Each `--worker` child executes exactly one attempt. The **parent supervisor** owns retry decisions, keeps `TransferID` stable across retries, applies exponential backoff with jitter (`RetryPolicy`), and drives `retrying -> handshaking -> transferring / failed` transitions (preventing double retries).
- **Verified Resume & Prefix SHA-256 Seeding**: Before resuming (`offset > 0`), the receiver validates `.part` + `.meta.json` (`TransferID`, `Size`, `ModTimeUnix`) under the file's lock in `.locks/`, passes `offset` in `PULL_REQ` or `ACCEPT`, and both sender and receiver re-read `[0:offset)` through SHA-256 (`SeedSHA256Prefix` / `SendFile` / `ReceiveFile`) before streaming `[offset:size)` so the final digest always matches the full file.
- **Hash-Mismatch Restart-Once**: If final SHA-256 verification fails, `.part` + `.meta.json` are deleted and the parent restarts **once** from offset `0` with the same `TransferID`; a second failure marks the job `failed` and writes a single terminal `HistoryRecord` to `history.jsonl`.
- **Auto-Accept on Matching Resumed Push Offers**: Incoming `PUSH_OFFER` frames whose `(TransferID, Size, ModTimeUnix)` match an existing `.part` + `.meta.json` auto-accept immediately with `ACCEPT{offset: BytesWritten}` without re-prompting the human (whereas same-`TransferID` metadata mismatches are rejected with `RESUME_META_MISMATCH`).

---

## 7. Wire Protocol (`internal/protocol`)

### 7.0 Encryption and device keys (`internal/secure`)
Every TCP connection between nodes, control and data, is TLS 1.3 with a certificate on both ends; the frames below travel inside it. Each node has one Ed25519 key in `identity.key`, encrypted to the Windows account with DPAPI. There is no certificate authority on a LAN, so nodes compare the SHA-256 fingerprint of the key instead. The parent passes the identity and the expected fingerprint to its worker over stdin, so a data connection accepts only the device that opened the control connection.

Pairing (`PAIR` frames) lets two people check that no one sits in between. Each side commits to a random number before it sees the other's, then both derive the same six digits from the two numbers and the two keys. When both people confirm, the fingerprints go into `trusted.json`. After that, a send to that device insists on its key, and a device that only copies its name is called out in the offer dialog.

### 7.1 TCP Framing Format
All TCP control and data frames use a compact 10-byte binary header so message boundaries are unambiguous and bounded against memory exhaustion:

```text
+------------------+------------------+------------------+------------------+----------------------+
| Magic (4 bytes)  | Version (1 byte) | Type (1 byte)    | Length (4 bytes) | Payload (N bytes)    |
| "LNSH"           | 0x02             | uint8 MsgType    | uint32 BigEndian | JSON or Raw Chunk    |
+------------------+------------------+------------------+------------------+----------------------+
```

- **Max Control Payload Size**: `1 MiB` (`MaxControlPayloadSize`).
- **Max Data Chunk Frame Size**: `1 MiB + 8 bytes` (`MaxChunkPayloadSize`; default chunk size `64 KiB`).
- **Control & metadata payloads**: Strict UTF-8 JSON objects (unknown fields and trailing garbage rejected).
- **Data `CHUNK` payload**: `[8-byte BigEndian uint64 Offset][raw chunk bytes]` (zero base64 overhead).
- **File Metadata (`FileMeta`)**: `{name, rel_path, size, mod_time_unix, sha256?}`.

### 7.2 Message Types

| Channel | MsgType | ID | Direction | Payload Summary |
| --- | --- | --- | --- | --- |
| Control | `HELLO` | 1 | Both | `{peer_id, name, tcp_port, version}` |
| Control | `LIST_REQ` | 2 | Client -> Server | `{}` |
| Control | `LIST_RESP` | 3 | Server -> Client | `{peer_id, peer_name, files: [FileMeta]}` |
| Control | `PULL_REQ` | 4 | Receiver -> Sender | `{transfer_id, rel_path, offset}` (receiver owns `.part` and picks `offset`) |
| Control | `PUSH_OFFER` | 5 | Sender -> Receiver | `{transfer_id, sender_id, sender_name, file: FileMeta, ttl_seconds, batch?: {batch_id, files?: [{rel_path, size}], total_bytes?, token?, cancel?}}` (see 8.3) |
| Control | `ACCEPT` | 6 | Receiver -> Sender | `{transfer_id, offset, batch_token?}` (receiver owns `.part` and picks `offset`) |
| Control | `REJECT` | 7 | Receiver -> Sender | `{transfer_id, reason}` (`USER_REJECTED` / `EXPIRED` / `BATCH_REFUSED` / `BATCH_CANCELLED`) |
| Control | `REDIRECT` | 8 | Passive -> Active | `{transfer_id, port, token, offset?, file?}` (one-time token bound to `TransferID`) |
| Data | `TOKEN_AUTH` | 9 | Dial -> Listen Worker | `{transfer_id, token}` |
| Data | `CHUNK` | 10 | Send -> Receive Worker | Binary `[8-byte offset][raw bytes]` |
| Data | `HASH_REPORT` | 11 | Send -> Receive Worker | `{transfer_id, sha256, total_bytes}` |
| Data | `ACK` | 12 | Worker -> Worker | `{transfer_id, ok, message?}` (confirms `TOKEN_AUTH` & `HASH_REPORT`) |
| Both | `ERR` | 13 | Either | `{transfer_id?, code, message}` |
| Control | `PAIR` | 14 | Both | One pairing step and its value (see 7.0) |

### 7.3 UDP Discovery Beacon Format
Broadcast periodically (e.g., every 2–3s) to `255.255.255.255:<discovery-port>` (no `http_port` field — the local Web UI is loopback-only):

```json
{
  "peer_id": "uuid-v4",
  "name": "Alice-Laptop",
  "tcp_port": 9000,
  "version": 2,
  "timestamp_unix": 1765980000
}
```

Peers expire after a TTL (e.g. `10s` without a beacon) unless added as static/manual peers (`--peer` or Web UI manual add). Self-beacons matching local `peer_id` are ignored. The UDP port accepts packets from anyone on the LAN, so the listener also bounds what a sender can do: each source IP gets a token bucket (5 beacons per second sustained, burst of 10), and the table holds at most 256 discovered peers. Beacons from a new peer ID beyond the cap are dropped, while peers already in the table keep refreshing. Manual peers are not counted against the cap.

---

## 8. Passive Redirect Transfer Flows

### 8.1 PULL Flow (Peer A downloads from Peer B)

```mermaid
sequenceDiagram
    participant AP as Peer A (Parent)
    participant AW as Peer A (Worker: dial/receive)
    participant BP as Peer B (Parent)
    participant BW as Peer B (Worker: listen/send)

    Note over AP: Checks local .part file to choose Offset
    AP->>BP: TCP Control Connect + HELLO{peer_id, name, tcp_port, version}
    BP-->>AP: HELLO{peer_id, name, tcp_port, version}
    AP->>BP: PULL_REQ{transfer_id, rel_path, offset}

    Note over BP: Validates shared/ rel_path<br/>Acquires Upload Semaphore permit
    BP->>BW: Spawn --worker + stdin IPC run{role:listen, direction:send, transfer_id, offset, peer_addr:A.IP, token}
    BW-->>BP: stdout IPC listening{port:ephemeral, worker_pid}
    BP-->>AP: REDIRECT{transfer_id, port, token, offset, file}
    Note over BP: Closes control conn; immediately accepts new clients

    AP->>AW: Spawn --worker + stdin IPC run{role:dial, direction:receive, transfer_id, offset, peer_addr:B.IP:port, token}
    AW->>BW: TCP Data Connect to B.IP:port
    Note over BW: Peer IP Check (remote IP == A.IP)
    AW->>BW: TOKEN_AUTH{transfer_id, token}
    Note over BW: Constant-time verify Token + TransferID<br/>Single-Accept: close :0 listener immediately
    BW-->>AW: ACK{transfer_id, ok:true}

    loop Streaming Chunks from Offset
        BW->>AW: CHUNK[offset, raw bytes]
        BW-->>BP: stdout IPC progress{worker_pid, bytes_done, total_bytes}
        AW-->>AP: stdout IPC progress{worker_pid, bytes_done, total_bytes}
    end

    BW->>AW: HASH_REPORT{transfer_id, sha256, total_bytes}
    Note over AW: Verifies SHA-256; fsync(.part) + atomic rename to downloads/
    AW-->>BW: ACK{transfer_id, ok:true}
    AW-->>AP: stdout IPC completed{sha256}
    BW-->>BP: stdout IPC completed{sha256}
    Note over BP: Reaps BW via cmd.Wait(); releases Upload Semaphore permit
    Note over AP: Reaps AW via cmd.Wait(); appends history.jsonl
```

### 8.2 PUSH Flow (Peer A sends staged `outbox/` file to Peer B)

```mermaid
sequenceDiagram
    participant AP as Peer A (Parent)
    participant AW as Peer A (Worker: dial/send)
    participant BP as Peer B (Parent)
    participant BW as Peer B (Worker: listen/receive)

    Note over AP: Stages dropped file in outbox/
    AP->>BP: TCP Control Connect + HELLO{peer_id, name, tcp_port, version}
    BP-->>AP: HELLO{peer_id, name, tcp_port, version}
    AP->>BP: PUSH_OFFER{transfer_id, sender_id, sender_name, file, ttl_seconds:60}

    Note over BP: Registers IncomingOffer (~60s TTL)<br/>Broadcasts SSE "offer" to Web UI modal<br/>(Control accept loop remains non-blocking)

    alt User Rejects or 60s TTL Expires
        BP-->>AP: REJECT{transfer_id, reason:USER_REJECTED|EXPIRED}
    else User Accepts before TTL
        Note over BP: Checks local .part file to choose Offset
        BP->>BW: Spawn --worker + stdin IPC run{role:listen, direction:receive, transfer_id, offset, peer_addr:A.IP, token}
        BW-->>BP: stdout IPC listening{port:ephemeral, worker_pid}
        BP-->>AP: ACCEPT{transfer_id, offset}
        BP-->>AP: REDIRECT{transfer_id, port, token, offset, file}
        Note over BP: Closes control conn; continues accepting new clients

        Note over AP: Acquires Upload Semaphore permit (send direction)
        AP->>AW: Spawn --worker + stdin IPC run{role:dial, direction:send, transfer_id, offset, peer_addr:B.IP:port, token}
        AW->>BW: TCP Data Connect to B.IP:port
        Note over BW: Peer IP Check (remote IP == A.IP)
        AW->>BW: TOKEN_AUTH{transfer_id, token}
        Note over BW: Constant-time verify Token + TransferID<br/>Single-Accept: close :0 listener immediately
        BW-->>AW: ACK{transfer_id, ok:true}

        loop Streaming Chunks from Offset
            AW->>BW: CHUNK[offset, raw bytes]
            AW-->>AP: stdout IPC progress{worker_pid, bytes_done, total_bytes}
            BW-->>BP: stdout IPC progress{worker_pid, bytes_done, total_bytes}
        end

        AW->>BW: HASH_REPORT{transfer_id, sha256, total_bytes}
        Note over BW: Verifies SHA-256; fsync(.part) + atomic rename to downloads/
        BW-->>AW: ACK{transfer_id, ok:true}
        AW-->>AP: stdout IPC completed{sha256}
        BW-->>BP: stdout IPC completed{sha256}
        Note over AP: Reaps AW via cmd.Wait(); releases Upload Semaphore permit
        Note over BP: Reaps BW via cmd.Wait(); appends history.jsonl
    end
```

### 8.3 Batches (several files and folders, approved once)

A batch is a normal PUSH per file, in order, under one approval (`internal/transfer/batch.go`).

1. The first `PUSH_OFFER` carries `batch.batch_id` and the manifest `batch.files` (forward-slash `rel_path` and `size`) with `total_bytes`. It is also the offer for one listed file.
2. The receiver validates the manifest and asks the user once. On accept it creates a new folder in `downloads/` for each top-level folder (renamed on collision, never merged) and returns `batch_token` in `ACCEPT`.
3. Each later offer carries `batch_id` and `token`. It is accepted without asking only if the token matches (constant time), the `HELLO` peer ID is the one that was approved, the `rel_path` is in the manifest with the same size, and that file has not finished. A `transfer_id` is bound to one manifest file. Anything else is `REJECT BATCH_REFUSED`; a batch offer never reaches the single-file auto-accept rules.
4. A failed file does not stop the rest. If the first offer is not accepted, nothing else is sent.
5. Cancel: the receiver marks the batch and answers later offers with `BATCH_CANCELLED`. The sender stops its running and queued files and sends one `PUSH_OFFER` with `batch.cancel=true` and the token.
6. Approvals live in memory only. They end when every file has finished, or after 10 minutes without activity.

Limits: 1 to 1000 files, each within the single-file size limit, and a manifest that fits the `PUSH_OFFER` frame (`MaxControlPayloadSize`, 1 MiB, less 8 KiB for the rest of the message). Ghost mode closes new control connections, so turning it on during a batch also stops the files not yet offered.

---

## 9. Local Web UI & HTTP/SSE API (`internal/web`)

Bound to `--ui-addr` (default `127.0.0.1:8080`), serving embedded/static vanilla HTML, CSS, and JS with **zero external CDN links, zero external fonts, and zero build step**.

### Authoritative Endpoints (`internal/protocol/http.go`)
- `GET /` and static assets (`/app.js`, `/bee.js`, `/styles.css`) — Offline Web UI shell.
- `GET /api/state` — Complete local node snapshot (node ID, name, PID/PPID, ports, peers, pending offers, active transfers, history).
- `GET /api/peers` — Current discovered + manual peers.
- `POST /api/peers` — Add manual peer (`{"addr": "192.168.1.50:9000", "name": "..."}`).
- `GET /api/peers/{id}/files` — Proxy `LIST_REQ` to peer and return shared directory listing (`FileMeta[]`).
- `GET /api/offers` — Currently pending incoming `PUSH_OFFER` items with `ExpiresAt` (~60s TTL).
- `POST /api/offers/{id}/accept` / `POST /api/offers/{id}/reject` — Accept or reject a pending incoming offer.
- `POST /api/transfers/pull` — Start a `PULL` download from a peer (`{peer_id?, peer_addr?, rel_path}`).
- `POST /api/transfers/push` — Multipart upload (`peer_id`/`peer_addr`, one or more `file` parts) staged to `outbox/`, initiating `PUSH_OFFER`. Each `file` may be preceded by a `path` field with its forward-slash relative path, because browsers strip folders from multipart filenames (`form.append("path", f.webkitRelativePath || f.name); form.append("file", f)`). More than one file, or a path with a folder, makes a batch; the response then also has `batch_id`, `batch_count`, `batch_name`, `batch_bytes`. The request returns once the receiver has answered.
- `POST /api/transfers/{id}/cancel` — Cancel an active transfer (sends IPC `cancel` / terminates child worker cleanly).
- `POST /api/transfers/batch/{batch_id}/cancel` — Cancel the running and queued files of a batch, on either side. Returns `{batch_id, state: "cancelled"}`.
- `GET /api/history` — Read transfer history from `history/history.jsonl`. Batch files have one record each, tagged with `batch_id`.
- `POST /api/history/{transfer_id}/open` / `.../reveal` — Open a completed incoming file, or select it in Explorer. Returns `{transfer_id, status: "opened"|"revealed"}`. Errors: `TRANSFER_NOT_FOUND`, `FILE_MISSING`, `OPEN_BLOCKED`, `PATH_REFUSED`, `OPEN_FAILED`.
- `GET /api/shared` — `{files: FileMeta[]}` for this node's `shared/`.
- `POST /api/shared` — Multipart `file` parts with the same `path` scheme. Never overwrites; returns `201 {added: FileMeta[]}` with the names actually used.
- `DELETE /api/shared` — Body `{rel_path}`. Moves the file to the Recycle Bin and returns `{rel_path, permanent}`; `permanent: true` means there is no Recycle Bin copy.
- `POST /api/shared/reveal` — Open the shared folder. Returns `{status: "ok"}`.
- `POST /api/node` — Body `{name?, ghost?}` (at least one). Returns `{name, name_is_default, ghost}`; persisted in `settings.json`. Errors: `INVALID_NAME` (1 to 40 characters, no control characters), `SETTINGS_ERROR`. Ghost mode sends no discovery beacons and closes every inbound control connection, both on accept and again after the request is read; transfers already agreed keep running.
- `POST /api/pairings` — Body `{peer_id}`. Starts pairing and returns `201 Pairing` with the six-digit code. Errors: `PAIRING_BUSY`, `PAIRING_FAILED`.
- `POST /api/pairings/{id}` — Body `{match}`: whether the codes are the same. Returns `204`.
- `POST /api/trusted/{fingerprint}` — Body `{auto_accept}`. `DELETE` on the same path unpairs. Both return `204`, or `NOT_PAIRED`.
- `POST /api/phones` — Shows a new phone code and returns `201 PhoneState` (`invite` holds the address and the QR as an SVG path). Errors: `GHOST_MODE`, `NO_NETWORK`. `DELETE` withdraws the code.
- `POST /api/phones/{id}` — Body `{allow}`: answers the phone that is asking. `DELETE` on the same path disconnects a phone. Error: `PHONE_NOT_FOUND`.
- `GET /api/events` — Server-Sent Events (SSE) stream emitting event types:
  - `snapshot` — Full `StateResponse` on connect/resync
  - `peers` — Updated peer table (`PeersResponse`)
  - `offer` — Incoming/updated `IncomingOffer`
  - `progress` — Live `ProgressEvent` (bytes, speed, ETA, `worker_pid`, state)
  - `transfer_done` — Terminal transfer update (`completed` / `failed` / `cancelled`)
  - `history` — Updated transfer history (`HistoryResponse`)
  - `node` — Name or ghost mode changed (`{name, name_is_default, ghost}`)
  - `shared` — The shared list changed through this API (`{files: FileMeta[]}`)
  - `pairing` — A pairing started, moved on or ended (`Pairing`)
  - `trusted` — The list of paired devices changed (`{devices}`)
  - `phones` — The phone code, the phone that is asking or the connected phones changed (`PhoneState`)

Offers, transfer jobs, progress events and history records of a batch also carry `batch_id`, `batch_index` (1-based; absent on the offer), `batch_count`, `batch_name` and `batch_bytes`. A batch offer has `file_name` = batch name, `file_size` = total bytes, and `batch_files: [{name, size}]` capped at 100 entries (`batch_count` is the total).

### Phone entrance (`internal/phone`, `internal/qr`)

A phone is not a peer. It gets its own small HTTP server on the LAN address, separate from the loopback control UI and sharing none of its routes.

1. `POST /api/phones` opens the listener on a random port and makes a 128-bit code. The QR holds `http://<lan-ip>:<port>/#<code>`; the part after `#` never reaches a server log.
2. The phone posts the code to `/join`. That spends the code, and the call waits until somebody at the computer answers. A yes sets an `HttpOnly`, `SameSite=Strict` session cookie.
3. `GET /shared/{path}` downloads a shared file, always as an attachment. `POST /send` offers files through the normal offer dialog, then one `PUT /send/{id}/{index}` per file carries the bytes.

Limits: a code lasts 2 minutes and is withdrawn after 10 wrong guesses, an unanswered phone waits 1 minute, a silent session ends after 10 minutes, and 8 phones can be connected at once. The listener closes when no code is shown and no phone is connected, when ghost mode turns on and at shutdown.

Two differences from a peer transfer matter for the course. The parent process receives a phone's upload itself, with no worker, because the browser already holds the HTTP connection open to it. And a browser sends no hash, so the file is recorded with the SHA-256 of what arrived but not marked verified. Traffic is plain HTTP; see the README's security section for the reason and the risk.

### Local HTTP & Filesystem Security Controls (`internal/security`)
- **Filesystem Containment**: All `shared/`, `downloads/`, and `outbox/` paths pass through `ResolveWithinRoot` / `ResolveSafeFilePath` using `filepath.EvalSymlinks` (resolving the nearest existing ancestor when leaf/subpaths do not exist yet) to block `..` traversal, absolute/UNC paths, and symlink/NTFS-junction escapes.
- **Relative-Path-Only Listings**: `ListSharedFiles` and `SanitizeListing` guarantee that `LIST_RESP` and `GET /api/peers/{id}/files` return only normalized forward-slash paths relative to `shared/`, never absolute filesystem paths.
- **Windows Filenames & NTFS Conflicts**: `ValidateFilename` / `SanitizeFilename` guard illegal characters (`<>:"/\|?*`), ASCII control chars, trailing dots/spaces, and Windows reserved device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`, case-insensitive with or without extensions). `ResolveConflictPath` enforces `rename` (numeric suffix), `overwrite`, or `reject` using NTFS case-insensitive matching.
- **Local HTTP CSRF & DNS-Rebinding Protection**: `LocalHTTPMiddleware` requires a loopback `Host` (matching UI port), validates `Origin` (when present) matches the loopback UI origin, and requires `X-LANShare-Client: 1` on mutating `POST` and `DELETE` requests (leaving `GET` and `EventSource` SSE requests open to standard browser navigation/streams).
- **Untrusted Paths**: Batch manifest and upload paths must be relative and already normalized, with every segment a valid Windows filename (no `..`, drive letters, device names, alternate data streams, trailing dots or spaces). Both ends validate a manifest, and file/folder or resume-file collisions within it are refused.
- **Opening Received Files**: The client sends only a `transfer_id`. The path comes from the history record, is resolved through links, must stay inside `downloads/` and must be an existing regular file. `open` refuses files without an extension and types that can run code (`internal/desktop`, `OPEN_BLOCKED`).
- **Mark of the Web**: A completed received file gets a `Zone.Identifier` stream with `ZoneId=3`. A failure to write it is logged and does not fail the transfer.
