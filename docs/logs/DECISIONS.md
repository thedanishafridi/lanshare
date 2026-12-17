# Decisions Log

Append-only record of key technical and scope choices so context is not re-debated after a restart or power loss.

---

## 2026-12-17 — Session Recovery Logs & Update Rule

- **Date**: 2026-12-17
- **Topic**: Ongoing session context and power-loss recovery logs
- **Decision**: Track `docs/logs/STATE.md` (short current snapshot), `docs/logs/DECISIONS.md` (append-only decision log), and `docs/logs/HISTORY.md` (chronological activity log) in git, while ignoring `docs/logs/*.tmp` in `.gitignore`. Defer inserting the mandatory log-update rule into `ARCHITECTURE.md` until Prompt 0 creates `ARCHITECTURE.md`.
- **Rationale**: Ensures fast, deterministic recovery after power cuts or session resets without re-debating prior technical/scope choices or tracking transient `.tmp` scratch files.
- **Files Affected**: `.gitignore`, `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (and `ARCHITECTURE.md` in Prompt 0)

---

## 2026-12-17 — Strict Local-Only Git Workflow

- **Date**: 2026-12-17
- **Topic**: Repository scope and remote/GitHub prohibition
- **Decision**: Work strictly locally inside `e:\Anti-Gravity\CanYou` using local `git init` / `git add -A` / `git commit` checkpoints only. Never add any git remote, push to GitHub, upload files, or interact with the `critech` account in any way.
- **Rationale**: User explicitly owns all remote/GitHub uploads manually at a later stage; keeping all operations strictly local prevents unintended remote access or uploads.
- **Files Affected**: `docs/logs/DECISIONS.md`, `docs/logs/STATE.md`, `docs/logs/HISTORY.md`

---

## 2026-12-17 — Prompt 0: Windows/Go/Web Pivot & v5 Architecture Baseline

- **Date**: 2026-12-17
- **Topic**: LANShare Windows/Go/Web architecture, passive redirect transfer flow, OS dependencies, and protocol evolution rule
- **Decision**:
  - Target Go 1.22+ on Windows (`//go:build windows` on Windows-specific files), generating UUID v4 via `crypto/rand`, with `golang.org/x/sys/windows` as the sole justified third-party OS dependency.
  - Ship a zero-build, offline vanilla HTML/CSS/JS local Web UI (`--ui-addr`, default `127.0.0.1:8080`) with peer cards + manual `ip:port` add, drag-and-drop send, shared browser, active transfer list (progress/speed/ETA/hash/worker PID), incoming-offer modal (~60s TTL), and history view.
  - Use `--data-dir` layout: `shared/`, `downloads/`, `outbox/`, and `history/history.jsonl` (with `runtime.json` ignored in git).
  - Use the v5 passive redirect flow: parent accepts control connection (`PULL_REQ` or `PUSH_OFFER` after `ACCEPT`), gates every `send`-direction worker with the OS upload semaphore, spawns `--worker` listening on `:0` (enforcing single-accept, source-IP check, one-time token bound to `TransferID`, and connect timeout), sends `REDIRECT{port, token}`, and keeps accepting control connections.
  - Wire subsystems incrementally in `internal/app` (`Node.Start`/`Stop`), isolate process/Job Object/signal/reaping in `internal/lifecycle`, and isolate worker supervision/IPC in `internal/worker`.
  - Enforce the Global Protocol Evolution Rule: any protocol gap found later MUST update `internal/protocol` + its tests + `ARCHITECTURE.md` rather than using workarounds.
- **Rationale**: Faithfully implements all 10 proposal objectives and 9 OS concepts natively on Windows while keeping the parent control plane non-blocking, child workers leak-free via Windows Job Objects, and protocol behavior strictly tested and documented.
- **Files Affected**: `.gitignore`, `docs/proposal.md`, `PROJECT_CONTEXT.md`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/STATE.md`, `docs/logs/HISTORY.md`

---

## 2026-12-17 — Prompt 1: Local Go Module, Transfer State Machine, and Stderr Structured Logging

- **Date**: 2026-12-17
- **Topic**: Go module path, `TransferState` transitions, UUID v4 helper, and `slog` stderr convention
- **Decision**:
  - Initialized local Go module as `module lanshare` (no remote GitHub module path).
  - Defined `TransferState` finite state machine (`queued`, `awaiting_accept`, `handshaking`, `transferring`, `retrying`, `verifying`, `completed`, `failed`, `cancelled`) requiring transfers to pass through `verifying` before reaching `completed`, disallowing transitions out of terminal states (`completed`, `failed`, `cancelled`), and tracking `WorkerPID` on both `TransferJob` and `ProgressEvent`.
  - Implemented RFC 4122 UUID v4 generation directly using `crypto/rand` in `internal/model/uuid.go`.
  - Configured `internal/config.NewLogger` to write structured `slog` logs strictly to `os.Stderr` with `pid` and `ppid` attached on every line so `os.Stdout` remains clean for child worker NDJSON IPC pipes.
- **Rationale**: Keeps module naming strictly local, enforces mandatory SHA-256 verification at the domain model level, avoids third-party UUID dependencies, and prevents log output from corrupting child-to-parent stdout pipes.
- **Files Affected**: `go.mod`, `cmd/lanshare/main.go`, `internal/model/*`, `internal/config/*`, `ARCHITECTURE.md`

---

## 2026-12-17 — Prompt 2: Authoritative Wire, IPC, and HTTP/SSE Protocol Contracts

- **Date**: 2026-12-17
- **Topic**: Finalized UDP beacon, TCP framing & message types, receiver-chosen resume `Offset`, NDJSON worker IPC, and HTTP/SSE contracts
- **Decision**:
  - Standardized UDP `DiscoveryBeacon` fields to `{peer_id, name, tcp_port, version, timestamp_unix}` (strictly rejecting unknown fields including `http_port`).
  - Standardized 13 TCP frame message types (`HELLO`, `LIST_REQ`, `LIST_RESP`, `PULL_REQ`, `PUSH_OFFER`, `ACCEPT`, `REJECT`, `REDIRECT`, `TOKEN_AUTH`, `CHUNK`, `HASH_REPORT`, `ACK`, `ERR`) with `LNSH` magic, version `1`, big-endian length cap, binary `[8-byte offset][bytes]` `CHUNK` payload, `Offset` carried on `PULL_REQ` and `ACCEPT` (receiver owns `.part`), and one-time `Token` bound to `TransferID`.
  - Standardized stdin/stdout NDJSON worker IPC (`ParentCommand`: `run` with `role: listen|dial` and `direction: send|receive`, and `cancel`; `WorkerEvent`: `listening`, `progress`, `completed`, `failed`).
  - Standardized local HTTP routes (`/api/state`, `/api/peers`, `/api/peers/{id}/files`, `/api/offers`, `/api/offers/{id}/accept|reject`, `/api/transfers/pull|push`, `/api/transfers/{id}/cancel`, `/api/history`, `/api/events`) and SSE event types (`snapshot`, `peers`, `offer`, `progress`, `transfer_done`, `history`).
  - Updated `ARCHITECTURE.md` with Pull and Push Mermaid sequence diagrams matching `internal/protocol` (following the Global Protocol Evolution Rule).
- **Rationale**: Single source of truth across networking, worker process supervision, and Web UI layers eliminates schema drift and enforces strict decoding against malformed/truncated inputs.
- **Files Affected**: `internal/protocol/*`, `ARCHITECTURE.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 3: Windows NTFS Junction Resolution & Local HTTP Security Guards

- **Date**: 2026-12-17
- **Topic**: Combined `os.Readlink` + `filepath.EvalSymlinks` root jailing, NTFS case-insensitive conflicts, and local HTTP anti-CSRF policy
- **Decision**:
  - Combine component-wise `os.Readlink` expansion with nearest-existing-ancestor `filepath.EvalSymlinks` inside `internal/security/path.go` and `listing.go`.
  - Enforce forward-slash relative-path-only listings (`LIST_RESP` / `/api/peers/{id}/files`), strict Windows filename/reserved-device-name (`CON`–`LPT9`, with/without extensions) checks, max file size limits, and NTFS case-insensitive conflict handling (`rename` with ` (N)` suffix, `overwrite`, `reject`).
  - Enforce loopback `Host`, loopback `Origin` (when present), and `X-LANShare-Client: 1` strictly on mutating `POST` requests (exempting `GET` / `EventSource`).
- **Rationale**: On Go 1.23+ (verified on Go 1.27.5 on Windows), `filepath.EvalSymlinks` does not follow NTFS directory junctions (`IO_REPARSE_TAG_MOUNT_POINT`), whereas `os.Readlink` resolves them. Combining `os.Readlink` expansion with `filepath.EvalSymlinks` closes a real Windows junction-escape bypass.
- **Files Affected**: `internal/security/*`, `ARCHITECTURE.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 4: Dedicated `.lock` Files via `windows.LockFileEx`, Lazy Hashing, and `.meta.json` Resume Sidecar

- **Date**: 2026-12-17
- **Topic**: Windows `LockFileEx` dedicated lock-file convention, lazy SHA-256 caching, `.part` + `.meta.json` staging, and `history.jsonl` store
- **Decision**:
  - Added `golang.org/x/sys/windows` (`v0.51.0`) as the sole justified OS dependency in `go.mod` / `go.sum`.
  - ALWAYS lock dedicated `<name>.lock` files (and `history/history.lock` for `history/history.jsonl`) via `windows.LockFileEx`/`UnlockFileEx` in `internal/storage/lock_windows.go` (`//go:build windows`), NEVER locking `.part` or target data files directly.
  - Implemented `SharedIndexer` with lazy SHA-256 computation cached by `(relPath, size, modTimeUnix)` and automatic invalidation on size/mtime changes.
  - Implemented `.part` + `.meta.json` (`TransferID`, `Size`, `ModTimeUnix`, `BytesWritten`) staging with strict resume metadata validation, `f.Sync()` before handle close, strict handle close before `os.Rename`, and brief Windows sharing-violation retries on rename/remove.
  - Placed `HistoryStore` inside `internal/storage/history.go` guarded by `history/history.lock`.
- **Rationale**: On Windows, locking a data or `.part` file directly causes sharing/lock violations on concurrent reads and `os.Rename`. Dedicated `.lock` sidecar files + closing file handles prior to atomic rename eliminate Windows sharing failures while preserving true cross-process OS mutual exclusion.
- **Files Affected**: `go.mod`, `go.sum`, `internal/storage/*`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 5: `syncstate`, Channel Send Semaphore, Windows Job Object IPC, and No-Git-Commands Policy

- **Date**: 2026-12-17
- **Topic**: Runtime state snapshots, channel-based upload semaphore, Windows Job Object + `os/exec` worker IPC, and no-git-commands constraint
- **Decision**:
  - Updated operational constraint per user instruction: work strictly locally inside `e:\Anti-Gravity\CanYou` with **no git commands, remotes, or pushes**.
  - Implemented `internal/syncstate` (`Store` with `sync.RWMutex`, multi-address peer table keyed by `PeerID` with stale-peer expiry, pending offers map with TTL + control-disconnect cleanup, active transfer registry with `TransferID` & `WorkerPID`, lock-free `PeersSnapshot()` / `TransfersSnapshot()` / `OffersSnapshot()`, and buffered-channel `SendSemaphore` gating every `send`-direction worker).
  - Implemented `internal/ipc` (`//go:build windows`): Windows `JobObject` with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, `os/exec` worker spawner with `CREATE_NEW_PROCESS_GROUP`, NDJSON `stdin`/`stdout` IPC with `slog` strictly on `stderr`, graceful `cancel` + `stdin`-EOF with `Kill()` escalation, and unconditional `cmd.Wait()` reaper treating non-zero exit codes as retryable (`ErrWorkerRetryable`).
- **Rationale**: Snapshot getters prevent holding locks across network I/O or channel sends; Windows Job Objects guarantee zero orphan workers on parent exit/crash; graceful-then-kill cancellation with unconditional reaping prevents zombie handles and preserves retryability on crash.
- **Files Affected**: `internal/syncstate/*`, `internal/ipc/*`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 6: UDP `SO_REUSEADDR` Discovery, Interface Error Isolation, and `runtime.json`

- **Date**: 2026-12-17
- **Topic**: Windows UDP socket reuse, virtual/VPN/Hyper-V/WSL adapter error isolation, and `Node` runtime metadata
- **Decision**:
  - Configured UDP discovery sockets via `net.ListenConfig.Control` setting `SO_REUSEADDR` and `SO_BROADCAST` (`internal/discovery/udp_windows.go`, `//go:build windows`) so multiple local instances can bind/listen simultaneously on Windows.
  - Enumerated active non-loopback IPv4 interfaces and computed per-interface directed broadcast addresses (`internal/discovery/interfaces.go`), isolating per-interface `Addrs()` and `WriteTo()` errors so unhealthy virtual/VPN/Hyper-V/WSL adapters never disrupt healthy LAN interfaces.
  - Implemented `internal/app.Node` (`Start(ctx)` / `Stop()`) binding TCP + UDP sockets, writing `<data-dir>/runtime.json` atomically with actual bound ports (`TCPPort`, `UDPPort`, `UIAddr` when started, `PeerID`, `PID`/`PPID`), logging `"peer discovered"` via `slog`, and removing `runtime.json` on clean `Stop()`.
- **Rationale**: Makes two-terminal local smoke tests reliable on Windows without port collisions, prevents common Windows virtual adapters from breaking LAN discovery, and gives tests and tooling deterministic port discovery when `:0` ports are used.
- **Files Affected**: `internal/discovery/*`, `internal/app/*`, `cmd/lanshare/main.go`, `ARCHITECTURE.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 7: Pure Streaming & Control Protocol Handlers in `internal/transfer`

- **Date**: 2026-12-17
- **Topic**: Pure stream/control separation, `io.TeeReader` inline hashing, context-bound deadlines, and control-disconnect monitoring during `PUSH_OFFER`
- **Decision**:
  - Kept `internal/transfer` purely focused on wire streaming and control protocol handlers (`SendFile`, `ReceiveFile`, `ExchangeHello`, `RequestFileList`/`ServeListResponse`, `SendPushOffer`/`HandlePushOffer`) with zero child-process spawning or supervisor dependencies.
  - Used `io.TeeReader` on both send and receive paths to compute SHA-256 inline while streaming `CHUNK` frames, `SetReadDeadline`/`SetWriteDeadline` + context-cancellation deadline watchers to prevent hung connections, and dedicated `.lock` file acquisition inside `ReceiveFile` (calling `f.Sync()` and closing the `.part` handle before replying `ACK`, or deleting corrupted `.part`/`.meta.json` and replying `ERR` on checksum mismatch).
  - Implemented `ExchangeHello` with concurrent write/read so it never deadlocks on synchronous unbuffered `net.Pipe` connections, and monitored `conn` in `HandlePushOffer` with short read deadlines so premature sender disconnects immediately trigger offer cleanup (`ErrControlDisconnected`).
- **Rationale**: Pure stream/control functions are fast, deterministic, reusable directly inside both parent control handlers and `--worker` processes, and thoroughly testable over both `net.Pipe` and loopback TCP.
- **Files Affected**: `internal/transfer/*`, `ARCHITECTURE.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 8: Child `--worker` Runtime, Single-`select` Supervisor Loop, `TestMain` Re-Exec, and Standing Approval

- **Date**: 2026-12-17
- **Topic**: Child worker passive-redirect enforcement, single-`select` `poll()` analogue supervisor loop, `TestMain` re-exec worker testing, and standing user approval
- **Decision**:
  - Recorded standing user directive to proceed automatically without pausing for plan approval on future prompts in this project (while continuing strictly locally with no git commands).
  - Implemented `internal/worker.Run` (`listen`/`dial`, `send`/`receive`) enforcing single-accept, expected control-peer IP verification, constant-time `TOKEN_AUTH{transfer_id, token}` validation, connect timeout cleanup, `stdin` `cancel`/EOF cancellation, `slog` strictly on `os.Stderr`, and NDJSON events on `stdout`.
  - Implemented `internal/transfer.Supervisor` with a single-`select` event loop multiplexing TCP control accepts, worker pipe events/reaper exits, periodic offer-expiry ticks, and `ctx.Done()` (documented in `OS_MAPPING.md` alongside Go's Windows IOCP netpoller as the `poll()` analogue), gating every `send`-direction worker with `SendSemaphore`, recording `WorkerPID`, and appending terminal `HistoryRecord`s to `history.jsonl`.
  - Used `WorkerExec` override + `TestMain` re-exec (`LANSHARE_TEST_WORKER=1`) in `internal/app/integration_test.go` to test real spawned child OS worker processes under `-race`.
- **Rationale**: Preserves strict process-per-transfer isolation on Windows while keeping the parent control loop non-blocking, preventing semaphore leaks on worker timeouts/crashes, and enabling full multi-process integration testing without compiling separate helper binaries.
- **Files Affected**: `cmd/lanshare/main.go`, `internal/worker/*`, `internal/transfer/supervisor.go`, `internal/app/*`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 9: Parent-Owned Retry, Verified Offset Resume, Hash Restart-Once, and Auto-Accept

- **Date**: 2026-12-17
- **Topic**: Single-attempt workers with parent-owned exponential backoff retry, prefix SHA-256 resume, hash-mismatch restart-once, and auto-accept on resumed push offers
- **Decision**:
  - Kept child workers strictly single-attempt; placed all retry decisions, exponential backoff with `crypto/rand` jitter (`RetryPolicy`), `retrying` -> `handshaking` / `failed` state transitions, and single terminal `HistoryRecord` writes inside the parent `internal/transfer.Supervisor` using a stable `TransferID`.
  - Validated `.part` + `.meta.json` (`TransferID`, `Size`, `ModTimeUnix`) before passing `Offset` on `PULL_REQ` or `ACCEPT`; seeded SHA-256 over `[0:offset)` on both sender and receiver so resumed transfers produce full-file checksums.
  - Handled final SHA-256 mismatch by deleting `.part` + `.meta.json` and restarting **once** from offset `0` (same `TransferID`); a second mismatch marks `failed` and writes one `failed` `HistoryRecord`.
  - Auto-accepted incoming `PUSH_OFFER`s whose `(TransferID, Size, ModTimeUnix)` match an existing `.part` + `.meta.json` (or previously human-accepted `TransferID` restarting after hash mismatch) with the validated offset instead of re-prompting the human, while rejecting same-`TransferID` metadata mismatches with `RESUME_META_MISMATCH`.
- **Rationale**: Eliminates double retries between parent and child, guarantees end-to-end full-file integrity across interrupted transfers, prevents infinite loops on persistent corruption, and provides seamless UX across transient LAN drops.
- **Files Affected**: `internal/transfer/retry.go`, `internal/transfer/supervisor.go`, `internal/transfer/retry_test.go`, `internal/app/node.go`, `internal/app/resume_retry_test.go`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompts 10 & 11: Non-Blocking Coalescing SSE Broker, Ordered Shutdown Coordinator, and Embedded Offline Web UI

- **Date**: 2026-12-17
- **Topic**: Deadlock-free SSE subscriber pumps with terminal preservation, deterministic shutdown sequence, and Go 1.22+ `//go:embed` local Web UI
- **Decision**:
  - Implemented `internal/progress.Broker` with per-subscriber bounded queues, ~10/sec intermediate progress throttling with EMA speed & ETA calculation, in-place intermediate coalescing for slow subscribers, guaranteed preservation of terminal events (`completed`, `failed`, `cancelled`), and an `abortCh` select path so `Broker.Close()` / `Subscription.Close()` never deadlocks on detached slow readers.
  - Implemented `internal/lifecycle.Coordinator` using `signal.NotifyContext` (`SIGINT`, `SIGTERM`, Windows Ctrl+C) and `sync.WaitGroup` enforcing deterministic shutdown order (`stop_http` -> `stop_udp` -> `stop_tcp` -> `cancel_contexts` -> `stop_workers` -> `wait_goroutines` -> `cleanup`) with `pid`/`ppid` `slog` entries.
  - Implemented `internal/web.Server` using Go 1.22+ method-pattern `http.ServeMux`, `//go:embed static/*` vanilla HTML/CSS/JS (zero external CDN/fonts, native `<dialog>` offer modal with `dialog:modal`/`::backdrop` scroll containment, drag-and-drop peer cards, SSE auto-reconnect + `/api/state` resync), `http.MaxBytesReader` streaming multipart uploads into `outbox/`, and `internal/security.LocalHTTPMiddleware` enforcing loopback `Host`/`Origin` and `X-LANShare-Client: 1` on `POST` only (allowing `EventSource` on `GET /api/events`).
  - Wired `progress.Broker`, `lifecycle.Coordinator`, and `web.Server` into `internal/app.Node` (`node.go` + `web_adapter.go`).
- **Rationale**: Keeps the local Web UI completely offline and zero-dependency, protects loopback APIs from DNS rebinding and CSRF without breaking standard `EventSource`, and guarantees leak-free shutdown with zero surviving child workers or blocked SSE streams.
- **Files Affected**: `internal/progress/*`, `internal/lifecycle/*`, `internal/web/*`, `internal/app/{node.go,web_adapter.go,node_test.go}`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 12: Compiled-Binary Loopback E2E & Live Worker-Kill Fault Injection

- **Date**: 2026-12-17
- **Topic**: `cmd/lanshare` signal wiring, loopback-only E2E test isolation, and live `Process.Kill()` fault-injection verification
- **Decision**:
  - Wired `cmd/lanshare/main.go` to use `lifecycle.WatchSignals` in both normal node mode and `--worker` mode, logging the bound `ui_url`, and honoring optional `LANSHARE_BIND_HOST` / `LANSHARE_DISABLE_IFACE_BROADCAST` env vars so compiled-binary E2E tests bind strictly to `127.0.0.1` with `:0` ports.
  - Added `cmd/lanshare/e2e_test.go` building `lanshare-test.exe` once in `TestMain` into an `os.MkdirTemp` directory (cleaned up on exit), reading `runtime.json` for actual bound ports, polling with deterministic timeouts (no blind `time.Sleep`), verifying full E2E flows (`--peer`, `HELLO`, relative `LIST`, `PULL`, `PUSH` accept & reject, `/api/state`, `/api/history`, `/api/events`), and executing live fault injection by killing an active 16 MiB sender worker (`Process.Kill()`) mid-stream and verifying reaping, backoff retry, `.part` offset resume, new sender `WorkerPID`, and final SHA-256 verification.
- **Rationale**: Proves the real compiled Windows executable satisfies every OS, networking, concurrency, integrity, and Web UI objective end-to-end under `go test -race ./...` with zero flakiness.
- **Files Affected**: `cmd/lanshare/main.go`, `cmd/lanshare/e2e_test.go`, `ARCHITECTURE.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`

---

## 2026-12-17 — Prompt 13: Final Documentation, Report Outline, and Live Viva Demo Script

- **Date**: 2026-12-17
- **Topic**: Submission-ready `README.md` and final Windows binary verification
- **Decision**: Authored `README.md` with Windows build/firewall/two-instance instructions, a Mermaid architecture flowchart, a structured 5th-semester OS lab report outline mapped across `Member 1` / `Member 2` / `Member 3`, and a 7-step live demo script, verified with `go build -o lanshare.exe ./cmd/lanshare`, `go vet ./...`, and `gofmt -l .` (strictly locally, no git commands).
- **Rationale**: Gives the team a single entry document for building, running local & LAN demos, writing the course report, and demonstrating every OS concept during grading.
- **Files Affected**: `README.md`, `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`
