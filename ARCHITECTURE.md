# LANShare — System Architecture (v5)

This document defines the **v5 architecture** for **LANShare**, a peer-to-peer multi-process LAN file-sharing application written in Go 1.22+ for Windows (`//go:build windows` for OS-specific files) with a zero-dependency local Web UI.

---

## 1. Governance & Engineering Rules

### 1.1 Session Recovery & Log Update Rule (Mandatory)
At the end of every step or before stopping, update:
- `docs/logs/STATE.md` — concise current snapshot (active prompt/step, status, last commit, last verified test command, exact next action, open blockers).
- `docs/logs/DECISIONS.md` — append any new or changed technical/scope decision with date, rationale, and affected files.
- `docs/logs/HISTORY.md` — append chronological work summary, files touched, verification commands, and issues/fixes.

This ensures any session can resume cleanly after power loss or restart.

### 1.2 Global Protocol Evolution Rule (Mandatory)
**Any protocol gap discovered during implementation or testing MUST be resolved by updating `internal/protocol`, its unit/round-trip tests, and this `ARCHITECTURE.md` — never by introducing ad-hoc side-channel workarounds or undocumented payload hacks.**

### 1.3 Local-Only Workflow Rule
All development and git checkpoints stay strictly local inside `e:\Anti-Gravity\CanYou` (`git add -A` / `git commit` only; no remotes or external uploads).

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
| `internal/syncx` | OS synchronization primitives (`//go:build windows`): Win32 kernel counting `Semaphore` (`CreateSemaphoreW`/`WaitForSingleObject`/`ReleaseSemaphore`) gating concurrent `send`-direction workers. | Member 2 |
| `internal/storage` | Dedicated `.lock` file manager (`windows.LockFileEx`/`UnlockFileEx` in `//go:build windows`, NEVER locking `.part` or target data files directly), `SharedIndexer` with lazy SHA-256 caching keyed by `(relPath, size, modTimeUnix)`, `.part` + `.meta.json` staging with `f.Sync()`, handle-close-before-rename, sharing-violation retries, and `history/history.jsonl` store guarded by `history/history.lock`. | Member 3 & Member 2 |
| `internal/discovery` | UDP broadcast announcer/listener, peer table with TTL expiry, manual `--peer` and Web UI `ip:port` peer registration. | Member 1 |
| `internal/lifecycle` | Windows Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`), OS signal watcher (`SIGINT`/`SIGTERM`), child PID tracking, `Wait` reaping, graceful/forced child shutdown, `runtime.json` lifecycle. | Member 2 |
| `internal/worker` | Self-exec `--worker` launcher, stdin/stdout NDJSON IPC, passive `:0` redirect listener (single-accept, source-IP verification, one-time token bound to `TransferID`, connect timeout), active dialer, send/receive chunk loops, SHA-256 verification. | Member 2 & Member 3 |
| `internal/transport` | Parent TCP control server & client (`LIST`, `PULL_REQ`, `PUSH_OFFER`, `PUSH_ACCEPT`/`REJECT`, `REDIRECT`), connection timeouts, framing I/O. | Member 1 |
| `internal/web` | Local HTTP server (`127.0.0.1:8080`), REST endpoints, SSE live event stream, drag-and-drop upload staging to `outbox/`, embedded/static vanilla JS assets (`web/static`). | Member 3 |
| `internal/app` | Top-level `Node` orchestrator wiring all subsystems incrementally via `Node.Start(ctx)` and `Node.Stop(ctx)`. | Shared |

### 3.1 Repository Directory Tree

```text
.
├── .gitignore
├── go.mod
├── PROJECT_CONTEXT.md
├── ARCHITECTURE.md
├── OS_MAPPING.md
├── docs/
│   ├── proposal.md
│   └── logs/
│       ├── STATE.md
│       ├── DECISIONS.md
│       └── HISTORY.md
├── cmd/
│   └── lanshare/
│       └── main.go               # CLI entrypoint & slog (pid/ppid) bootstrap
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
    ├── syncx/                    # (Upcoming) Win32 Upload Semaphore (//go:build windows)
    ├── storage/
    │   ├── lock_windows.go       # Dedicated <name>.lock / history.lock manager via windows.LockFileEx/UnlockFileEx + sharing-violation retries (//go:build windows)
    │   ├── indexer.go            # SharedIndexer (shared/) with lazy SHA-256 cache keyed by (relPath, size, modTimeUnix)
    │   ├── part.go               # .part + .meta.json staging, resume metadata validation, f.Sync(), close-before-rename atomic commit
    │   ├── history.go            # history/history.jsonl append/read store guarded by history/history.lock
    │   └── storage_test.go       # Lazy cache, resume mismatch, fsync/rename, history, and 2-process LockFileEx contention tests
    ├── discovery/                # (Upcoming) UDP broadcast discovery & manual peer table
    ├── lifecycle/                # (Upcoming) Windows Job Object, signals, child reaping, runtime.json
    ├── worker/                   # (Upcoming) Self-exec --worker runtime, stdin/stdout NDJSON IPC, passive redirect
    ├── transport/                # (Upcoming) Non-blocking TCP control server & client
    ├── web/                      # (Upcoming) Local HTTP/SSE server & offline vanilla JS UI
    └── app/                      # (Upcoming) Node.Start / Node.Stop incremental wiring
```

---

## 4. `internal/app` Incremental Wiring (`Node.Start` / `Node.Stop`)

`internal/app.Node` is the single composition root. It is structured with optional/pluggable subsystem slots so each development prompt can wire one layer at a time while keeping the binary buildable and integration-testable at every commit.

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
3. **Synchronization & History (`internal/syncx`, `internal/history`)**: Initialize the Win32 upload semaphore (`maxUploads`) and open/validate `history/history.jsonl`.
4. **Worker Supervisor (`internal/worker`)**: Bind supervisor to `lifecycle` (for Job Object assignment & reaping), upload semaphore (for `send`-direction gating), transfer state store, and `history` writer.
5. **TCP Control Server (`internal/transport`)**: Bind TCP control listener on `:<port>` (supports `:0` in tests so actual bound port is discovered before advertising), attach handlers for `LIST_REQ`, `PULL_REQ`, `PUSH_OFFER`.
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
- **Dedicated `.lock` File Rule (Windows-safe)**: LANShare ALWAYS acquires `windows.LockFileEx`/`UnlockFileEx` on a dedicated `<name>.lock` sidecar (and `history/history.lock` for history), NEVER on the `.part` or target data file itself, avoiding Windows lock/sharing violations on readers, writers, and `os.Rename`.
- **Send side**: Reads from `shared/` (or `outbox/`) via `SharedIndexer` / `security.ResolveSafeFilePath`, seeks to `offset` (`lseek`), streams `CHUNK` frames while computing full-file SHA-256, sends `HASH_REPORT{transfer_id, sha256, total_bytes}`, awaits `ACK{ok: true}` (or `ERR`), and closes.
- **Receive side**: Owns `<dest>.part` + `<dest>.meta.json` (`TransferID`, `Size`, `ModTimeUnix`, `BytesWritten`) inside `<data-dir>/downloads/` guarded by `<dest>.lock`. Validates `(TransferID, Size, ModTimeUnix)` before resuming at `offset`, seeks to `offset`, writes `CHUNK` frames, verifies computed SHA-256 against `HASH_REPORT.sha256` and total bytes:
  - **On match**: calls `f.Sync()` (`FlushFileBuffers` / `fsync`), closes the `.part` handle strictly BEFORE `os.Rename`, atomically renames `.part` to final destination (with NTFS conflict policy and brief Windows sharing-violation retries), removes `.meta.json`, unlocks `<dest>.lock`, sends `ACK{ok: true}`, emits `completed{sha256}`.
  - **On mismatch / I/O error / disconnect**: closes `.part` handle, deletes `.part` + `.meta.json` on hash mismatch/cancel (or preserves them after `f.Sync()` on transient disconnect for verified resume), unlocks `<dest>.lock`, sends `ERR`, emits `failed{error}`.

---

## 7. Wire Protocol (`internal/protocol`)

### 7.1 TCP Framing Format
All TCP control and data frames use a compact 10-byte binary header so message boundaries are unambiguous and bounded against memory exhaustion:

```text
+------------------+------------------+------------------+------------------+----------------------+
| Magic (4 bytes)  | Version (1 byte) | Type (1 byte)    | Length (4 bytes) | Payload (N bytes)    |
| "LNSH"           | 0x01             | uint8 MsgType    | uint32 BigEndian | JSON or Raw Chunk    |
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
| Control | `PUSH_OFFER` | 5 | Sender -> Receiver | `{transfer_id, sender_id, sender_name, file: FileMeta, ttl_seconds}` |
| Control | `ACCEPT` | 6 | Receiver -> Sender | `{transfer_id, offset}` (receiver owns `.part` and picks `offset`) |
| Control | `REJECT` | 7 | Receiver -> Sender | `{transfer_id, reason}` (`USER_REJECTED` / `EXPIRED`) |
| Control | `REDIRECT` | 8 | Passive -> Active | `{transfer_id, port, token, offset?, file?}` (one-time token bound to `TransferID`) |
| Data | `TOKEN_AUTH` | 9 | Dial -> Listen Worker | `{transfer_id, token}` |
| Data | `CHUNK` | 10 | Send -> Receive Worker | Binary `[8-byte offset][raw bytes]` |
| Data | `HASH_REPORT` | 11 | Send -> Receive Worker | `{transfer_id, sha256, total_bytes}` |
| Data | `ACK` | 12 | Worker -> Worker | `{transfer_id, ok, message?}` (confirms `TOKEN_AUTH` & `HASH_REPORT`) |
| Both | `ERR` | 13 | Either | `{transfer_id?, code, message}` |

### 7.3 UDP Discovery Beacon Format
Broadcast periodically (e.g., every 2–3s) to `255.255.255.255:<discovery-port>` (no `http_port` field — the local Web UI is loopback-only):

```json
{
  "peer_id": "uuid-v4",
  "name": "Alice-Laptop",
  "tcp_port": 9000,
  "version": 1,
  "timestamp_unix": 1765980000
}
```

Peers expire after a TTL (e.g. `10s` without a beacon) unless added as static/manual peers (`--peer` or Web UI manual add). Self-beacons matching local `peer_id` are ignored.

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

---

## 9. Local Web UI & HTTP/SSE API (`internal/web`)

Bound to `--ui-addr` (default `127.0.0.1:8080`), serving embedded/static vanilla HTML, CSS, and JS with **zero external CDN links, zero external fonts, and zero build step**.

### Authoritative Endpoints (`internal/protocol/http.go`)
- `GET /` and static assets (`/app.js`, `/styles.css`) — Offline Web UI shell.
- `GET /api/state` — Complete local node snapshot (node ID, name, PID/PPID, ports, peers, pending offers, active transfers, history).
- `GET /api/peers` — Current discovered + manual peers.
- `POST /api/peers` — Add manual peer (`{"addr": "192.168.1.50:9000", "name": "..."}`).
- `GET /api/peers/{id}/files` — Proxy `LIST_REQ` to peer and return shared directory listing (`FileMeta[]`).
- `GET /api/offers` — Currently pending incoming `PUSH_OFFER` items with `ExpiresAt` (~60s TTL).
- `POST /api/offers/{id}/accept` / `POST /api/offers/{id}/reject` — Accept or reject a pending incoming offer.
- `POST /api/transfers/pull` — Start a `PULL` download from a peer (`{peer_id?, peer_addr?, rel_path}`).
- `POST /api/transfers/push` — Multipart upload (`file`, `peer_id`/`peer_addr`) staged to `outbox/`, initiating `PUSH_OFFER`.
- `POST /api/transfers/{id}/cancel` — Cancel an active transfer (sends IPC `cancel` / terminates child worker cleanly).
- `GET /api/history` — Read transfer history from `history/history.jsonl`.
- `GET /api/events` — Server-Sent Events (SSE) stream emitting event types:
  - `snapshot` — Full `StateResponse` on connect/resync
  - `peers` — Updated peer table (`PeersResponse`)
  - `offer` — Incoming/updated `IncomingOffer`
  - `progress` — Live `ProgressEvent` (bytes, speed, ETA, `worker_pid`, state)
  - `transfer_done` — Terminal transfer update (`completed` / `failed` / `cancelled`)
  - `history` — Updated transfer history (`HistoryResponse`)

### Local HTTP & Filesystem Security Controls (`internal/security`)
- **Filesystem Containment**: All `shared/`, `downloads/`, and `outbox/` paths pass through `ResolveWithinRoot` / `ResolveSafeFilePath` using `filepath.EvalSymlinks` (resolving the nearest existing ancestor when leaf/subpaths do not exist yet) to block `..` traversal, absolute/UNC paths, and symlink/NTFS-junction escapes.
- **Relative-Path-Only Listings**: `ListSharedFiles` and `SanitizeListing` guarantee that `LIST_RESP` and `GET /api/peers/{id}/files` return only normalized forward-slash paths relative to `shared/`, never absolute filesystem paths.
- **Windows Filenames & NTFS Conflicts**: `ValidateFilename` / `SanitizeFilename` guard illegal characters (`<>:"/\|?*`), ASCII control chars, trailing dots/spaces, and Windows reserved device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`, case-insensitive with or without extensions). `ResolveConflictPath` enforces `rename` (numeric suffix), `overwrite`, or `reject` using NTFS case-insensitive matching.
- **Local HTTP CSRF & DNS-Rebinding Protection**: `LocalHTTPMiddleware` requires a loopback `Host` (matching UI port), validates `Origin` (when present) matches the loopback UI origin, and requires `X-LANShare-Client: 1` on mutating `POST` requests only (leaving `GET` and `EventSource` SSE requests open to standard browser navigation/streams).
