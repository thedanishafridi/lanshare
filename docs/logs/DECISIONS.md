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
