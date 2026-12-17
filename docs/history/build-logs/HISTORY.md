# Activity History

Chronological activity log recording updates, completed steps, verification runs, files touched, and unexpected issues/fixes.

---

## 2026-12-17 — Init: Add Recovery Logs

- **Step**: Pre-Prompt 0 (Recovery logs scaffolding)
- **Summary**:
  - Initialized git repository in the empty workspace.
  - Added `.gitignore` rule for `docs/logs/*.tmp` while keeping `STATE.md`, `DECISIONS.md`, and `HISTORY.md` tracked.
  - Created `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, and `docs/logs/HISTORY.md`.
  - Recorded reminder for Prompt 0 to add the session-recovery update rule to `ARCHITECTURE.md` (file not yet present).
- **Files Touched**:
  - `.gitignore` (created)
  - `docs/logs/STATE.md` (created)
  - `docs/logs/DECISIONS.md` (created)
  - `docs/logs/HISTORY.md` (created)
- **Verification / Test Runs**:
  - `go vet ./...`: Skipped — no Go files exist yet (`go` not on `PATH`).
  - `gofmt -l .`: Not run — no `.go` files exist yet (`gofmt` not on `PATH`).
- **Issues & Notes**:
  - Workspace had no `.git` repository yet; ran `git init` before committing.
  - `go` / `gofmt` were not found on `PATH`; noted in `STATE.md` for upcoming Go steps.

---

## 2026-12-17 — Policy Update: Local-Only Git Workflow

- **Step**: Pre-Prompt 0 (Workflow constraint recorded)
- **Summary**:
  - Recorded strict local-only constraint: operate only within `e:\Anti-Gravity\CanYou` with local git checkpoints; no remotes, no GitHub pushes/uploads, and no interaction with the `critech` account.
- **Files Touched**:
  - `docs/logs/DECISIONS.md` (updated)
  - `docs/logs/STATE.md` (updated)
  - `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - N/A (documentation-only update; no Go files exist yet).

---

## 2026-12-17 — Environment Verification: Go Toolchain Ready

- **Step**: Pre-Prompt 0 (Verification & blocker cleared)
- **Summary**:
  - Confirmed `go` (`go1.27.5 windows/amd64`) and `gofmt` are now installed and available on `PATH`.
  - Cleared the Go toolchain blocker in `docs/logs/STATE.md`.
  - Confirmed no git remotes exist and workspace remains strictly local with no Go application code yet.
- **Files Touched**:
  - `docs/logs/STATE.md` (updated)
  - `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go version`: `go version go1.27.5 windows/amd64` (passed)
  - `gofmt -l .`: empty output, exit 0 (passed)
  - `go vet ./...`: skipped — no Go files exist yet.
  - `git remote -v`: empty (local-only verified).

---

## 2026-12-17 — Prompt 0: Pre-checks, Proposal, Context, Architecture, and OS Mapping

- **Step**: Prompt 0
- **Summary**:
  - Ran and passed all 5 required environment pre-checks (`GOOS=windows`, `go1.27.5`, `CGO_ENABLED=1`, MSYS2 `gcc 16.2.0`, git `user.name` and `user.email` configured).
  - Updated `.gitignore` to ignore `*.exe`, `data*/`, `*.part`, `*.lock`, and `runtime.json` while keeping `docs/logs/*.tmp` ignored and recovery logs tracked.
  - Created `docs/proposal.md` with the exact extracted course proposal text.
  - Created `PROJECT_CONTEXT.md` pairing the verbatim 10 objectives and 9 main concepts with the Windows/Go/Web pivot, CLI flags, data dirs, and passive redirect transfer flow.
  - Created `ARCHITECTURE.md` documenting the v5 architecture, `internal/app` incremental `Node.Start/Stop` wiring, `internal/lifecycle`, `internal/worker`, wire protocol, session-recovery log update rules, and the Global Protocol Evolution Rule.
  - Created `OS_MAPPING.md` mapping all 9 Main Concepts and proposal items to Windows/Go equivalents, team owners (`Member 1`, `Member 2`, `Member 3`), and demo/verification commands.
- **Files Touched**:
  - `.gitignore` (updated)
  - `docs/proposal.md` (created)
  - `PROJECT_CONTEXT.md` (created)
  - `ARCHITECTURE.md` (created)
  - `OS_MAPPING.md` (created)
  - `docs/logs/STATE.md` (updated)
  - `docs/logs/DECISIONS.md` (updated)
  - `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go env GOOS`: `windows` (passed)
  - `go version`: `go version go1.27.5 windows/amd64` (passed, >= 1.22)
  - `go env CGO_ENABLED`: `1` (passed)
  - `gcc --version`: `gcc.exe (Rev4, Built by MSYS2 project) 16.2.0` (passed)
  - `git config user.name` / `user.email`: both configured (passed)
  - `gofmt -l .`: empty output, exit 0 (passed)
  - `go vet ./...`: exit 1 (`directory prefix . does not contain main module or its selected dependencies`) — expected because no Go code / `go.mod` is permitted in Prompt 0.
- **Issues & Notes**:
  - Strictly stayed within allowed file set; no Go files written yet.
  - Confirmed zero git remotes (`git remote -v` empty).

---

## 2026-12-17 — Prompt 1: Base Layout, Domain Models, State Machine, and Config

- **Step**: Prompt 1
- **Summary**:
  - Initialized local Go module (`go.mod` -> `module lanshare`, `go 1.27.5`).
  - Implemented `internal/model`: `Peer`, `FileEntry`, `IncomingOffer` (`DefaultOfferTTL = 60s`, `ExpiresAt`, `IsExpired`, `RemainingTTL`), `TransferJob` (stable `TransferID`, `WorkerPID`, `Transition`, `ApplyProgress`, `ProgressPercent`, `ToHistoryRecord`), `ProgressEvent` (with `WorkerPID`), `HistoryRecord`, `TransferState` finite state machine (`queued`, `awaiting_accept`, `handshaking`, `transferring`, `retrying`, `verifying`, `completed`, `failed`, `cancelled`) with strict transition validation, and RFC 4122 UUID v4 generator via `crypto/rand`.
  - Implemented `internal/config`: `Config`, `DataDirs` (`shared/`, `downloads/`, `outbox/`, `history/`, `history.jsonl`, `runtime.json`), CLI flag parsing & validation (`--port`, `--discovery-port`, repeatable `--peer`, `--data-dir`, `--name`, `--ui-addr`, `--worker`), and `slog` factory writing to `os.Stderr` with `pid` and `ppid` on every log line.
  - Implemented `cmd/lanshare/main.go` wiring CLI flag parsing, `DataDirs.Ensure()`, and `slog` (`pid`/`ppid`).
  - Wrote unit tests across `internal/model/*_test.go` and `internal/config/config_test.go`.
  - Updated `ARCHITECTURE.md` with `internal/model`, `internal/config`, and the repository directory tree.
- **Files Touched**:
  - `go.mod` (created)
  - `cmd/lanshare/main.go` (created)
  - `internal/model/uuid.go`, `internal/model/state.go`, `internal/model/model.go` (created)
  - `internal/model/uuid_test.go`, `internal/model/state_test.go`, `internal/model/model_test.go` (created)
  - `internal/config/config.go`, `internal/config/logger.go`, `internal/config/config_test.go` (created)
  - `ARCHITECTURE.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -v ./internal/model/... ./internal/config/...`: PASS (all model, UUID v4, offer TTL, state transition, config/data-dir, and logger tests passed with race detector).
  - `go vet ./...`: PASS (exit 0).
  - `gofmt -l .`: empty (exit 0).
  - `go run ./cmd/lanshare --worker`: PASS (logged `pid` & `ppid` to stderr).
- **Issues & Notes**:
  - First `go test -race` run took ~95s to compile and cache the Windows CGO race runtime; subsequent runs are fast.
  - Stayed strictly within allowed scope (`go.mod`, `cmd/lanshare`, `internal/model`, `internal/config`, `ARCHITECTURE.md`, `docs/logs/`).

---

## 2026-12-17 — Prompt 2: Wire Protocol, IPC Envelopes, HTTP/SSE Contracts, and Sequence Diagrams

- **Step**: Prompt 2
- **Summary**:
  - Implemented `internal/protocol/discovery.go`: `DiscoveryBeacon` (`PeerID`, `Name`, `TCPPort`, `Version`, `TimestampUnix`; rejects unknown fields such as `http_port`) + strict `EncodeBeacon`/`DecodeBeacon`.
  - Implemented `internal/protocol/frame.go` and `internal/protocol/messages.go`: binary TCP framing (`LNSH` magic, version, 13 message types `HELLO`..`ERR`, bounded length), `FileMeta` (`Name`, `RelPath`, `Size`, `ModTimeUnix`, `SHA256`), `Offset` on `PULL_REQ` and `ACCEPT`, one-time `Token` bound to `TransferID`, binary `CHUNK` offset+data codec, and `GenerateToken()`.
  - Implemented `internal/protocol/ipc.go`: NDJSON stdin/stdout `ParentCommand` (`run` with `role`/`direction` and `cancel`) and `WorkerEvent` (`listening`, `progress`, `completed`, `failed`) with strict validation.
  - Implemented `internal/protocol/http.go`: local HTTP route constants & request/response contracts plus `FormatSSE`/`ParseSSE` for all 6 SSE event types (`snapshot`, `peers`, `offer`, `progress`, `transfer_done`, `history`).
  - Wrote comprehensive tests in `internal/protocol/protocol_test.go` covering round-trip encode/decode, truncated header/payload frames, invalid magic/version/message types, oversized frames, and malformed JSON.
  - Updated `ARCHITECTURE.md` to align all protocol/IPC/HTTP specs with `internal/protocol` and added Pull & Push Mermaid `sequenceDiagram`s.
- **Files Touched**:
  - `internal/protocol/discovery.go`, `internal/protocol/frame.go`, `internal/protocol/messages.go`, `internal/protocol/ipc.go`, `internal/protocol/http.go`, `internal/protocol/protocol_test.go` (created)
  - `ARCHITECTURE.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race ./internal/protocol/...`: PASS
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty (formatted `internal/protocol/http.go` with `gofmt -w`)
- **Issues & Notes**:
  - `gofmt -l .` initially flagged struct tag alignment in `internal/protocol/http.go`; fixed via `gofmt -w ./internal/protocol` and re-verified.
  - Stayed strictly within allowed scope (`internal/protocol`, `ARCHITECTURE.md`, `docs/logs/`).

---

## 2026-12-17 — Prompt 3: Security Hardening, Relative Listing Paths, and Local HTTP Checks

- **Step**: Prompt 3
- **Summary**:
  - Implemented `internal/security/path.go`: `ResolveWithinRoot` and `ResolveSafeFilePath` using component-wise `os.Readlink` + nearest-existing-ancestor `filepath.EvalSymlinks` to block `..` traversal, absolute/UNC paths, symlinks, and NTFS directory junctions escaping the allowed root.
  - Implemented `internal/security/filename.go`: `IsReservedWindowsName`, `ValidateFilename`, `SanitizeFilename`, and `SplitStemAndExt` blocking/cleaning illegal chars (`<>:"/\|?*`), ASCII control chars, trailing dots/spaces, and Windows reserved device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`, case-insensitive with or without extensions).
  - Implemented `internal/security/policy.go`: `ValidateFileSize` and `ResolveConflictPath` (`rename`, `overwrite`, `reject`) with NTFS case-insensitive collision detection.
  - Implemented `internal/security/listing.go`: `NormalizeListingRelPath`, `ValidateListingRelPath`, `SanitizeListing`, and `ListSharedFiles` guaranteeing relative forward-slash paths only in `LIST_RESP` and `/api/peers/{id}/files`.
  - Implemented `internal/security/http.go`: `ValidateLocalRequest` and `LocalHTTPMiddleware` enforcing loopback `Host`, loopback `Origin` (when present), and `X-LANShare-Client: 1` on mutating `POST` requests only (not `GET` / `EventSource`).
  - Wrote unit tests in `internal/security/security_test.go` using `t.TempDir()` (including live Windows NTFS junction escape tests via `mklink /J`).
  - Updated `ARCHITECTURE.md` and `docs/logs/`.
- **Files Touched**:
  - `internal/security/path.go`, `internal/security/filename.go`, `internal/security/policy.go`, `internal/security/listing.go`, `internal/security/http.go`, `internal/security/security_test.go` (created)
  - `ARCHITECTURE.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race ./internal/security/...`: PASS
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Real Windows NTFS junction testing (`mklink /J`) revealed that Go 1.27's `filepath.EvalSymlinks` does not follow NTFS mount-point junctions (`IO_REPARSE_TAG_MOUNT_POINT`), while `os.Readlink` does. Added `expandLinksAndJunctions` using `os.Readlink` ahead of `filepath.EvalSymlinks` and updated `ListSharedFiles` to guard junctions as well as symlinks; all tests subsequently passed with `-race`.
  - Stayed strictly within allowed scope (`internal/security`, `ARCHITECTURE.md`, `docs/logs/`).

---

## 2026-12-17 — Prompt 4: Storage, Dedicated LockFileEx Lock Files, Part Metadata, fsync, and History

- **Step**: Prompt 4
- **Summary**:
  - Added `golang.org/x/sys` (`v0.51.0`) to `go.mod` / `go.sum`.
  - Implemented `internal/storage/lock_windows.go` (`//go:build windows`): `AcquireFileLock`, `FileLock.Unlock`, `LockPathFor`, and `RetrySharingViolation` using `windows.LockFileEx` / `windows.UnlockFileEx` strictly against dedicated `<name>.lock` and `history/history.lock` files.
  - Implemented `internal/storage/indexer.go`: `SharedIndexer` scanning `shared/` lazily without pre-hashing, caching SHA-256 by `(relPath, size, modTimeUnix)` with invalidation on size/mtime change.
  - Implemented `internal/storage/part.go`: `PartStore` & `PartWriter` managing `.part` + `.meta.json` (`TransferID`, `Size`, `ModTimeUnix`, `BytesWritten`) guarded by `<file>.lock`, validating resume metadata, seeking to `Offset`, calling `f.Sync()`, closing handles before `os.Rename`, retrying brief Windows sharing violations, and atomically renaming only after SHA-256 verification.
  - Implemented `internal/storage/history.go`: `HistoryStore` persisting `completed`, `failed`, and `cancelled` records to `history/history.jsonl` guarded by `history/history.lock`.
  - Wrote unit and two-process contention tests in `internal/storage/storage_test.go` (including `TestTwoProcessLockContention` + `TestHelperProcess`).
  - Updated `ARCHITECTURE.md`, `OS_MAPPING.md`, and `docs/logs/`.
- **Files Touched**:
  - `go.mod`, `go.sum` (updated / created)
  - `internal/storage/lock_windows.go`, `internal/storage/indexer.go`, `internal/storage/part.go`, `internal/storage/history.go`, `internal/storage/storage_test.go` (created)
  - `ARCHITECTURE.md`, `OS_MAPPING.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race ./internal/storage/...`: PASS (including `TestTwoProcessLockContention` via `TestHelperProcess`)
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Preserved caller's sanitized filename casing (`origName`) on `PartWriter` so NTFS conflict-rename produces `Notes (1).TXT` rather than inheriting the existing file's on-disk casing from `EvalSymlinks`.
  - Stayed strictly within allowed scope (`go.mod`, `go.sum`, `internal/storage`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/`).

---

## 2026-12-17 — Prompt 5: `syncstate`, Send Semaphore, Windows Job Object, and `os/exec` IPC

- **Step**: Prompt 5
- **Summary**:
  - Implemented `internal/syncstate/semaphore.go` (`SendSemaphore` backed by `chan struct{}` gating every `send`-direction worker) and `internal/syncstate/state.go` (`Store` with multi-address peer table, heartbeat/TTL expiry, pending offers with TTL & control-disconnect cleanup, active transfer registry tracking `TransferID` and `WorkerPID`, and lock-free `PeersSnapshot()` / `TransfersSnapshot()` / `OffersSnapshot()`).
  - Implemented `internal/ipc/job_windows.go` (`JobObject` with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`) and `internal/ipc/supervisor_windows.go` (`SpawnWorker`, `WorkerProcess`, `Supervisor` using `CREATE_NEW_PROCESS_GROUP`, NDJSON `stdin`/`stdout`, `stderr` diagnostics, graceful `cancel` + `stdin`-EOF with `cmd.Process.Kill()` escalation, and unconditional `cmd.Wait()` reaper classifying non-zero exit codes as `ErrWorkerRetryable`).
  - Wrote multi-goroutine `-race` stress tests in `internal/syncstate/syncstate_test.go` and `TestHelperProcess` integration tests in `internal/ipc/ipc_test.go` covering stdout/stderr separation, graceful stop, kill escalation, Job Object / stdin-EOF termination, and non-zero exit reaping.
  - Updated `ARCHITECTURE.md`, `OS_MAPPING.md`, and `docs/logs/` (without running any git commands per user instruction).
- **Files Touched**:
  - `internal/syncstate/semaphore.go`, `internal/syncstate/state.go`, `internal/syncstate/syncstate_test.go` (created)
  - `internal/ipc/job_windows.go`, `internal/ipc/supervisor_windows.go`, `internal/ipc/ipc_test.go` (created)
  - `ARCHITECTURE.md`, `OS_MAPPING.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -v ./internal/syncstate/... ./internal/ipc/...`: PASS
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Observed Windows kernel behavior in `TestWorkerJobObjectAndStdinEOFTermination/job_object_kill_on_close`: closing the last `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` handle terminates the 30s sleeper in ~30ms with kernel exit code `0`. Updated test to verify prompt termination (<3s), `Killed == false`, and that the sleeper never reaches its completion event.
  - Strictly followed no-git-commands constraint.

---

## 2026-12-17 — Prompt 6: UDP Discovery, Manual Peers, `runtime.json`, and `internal/app` Skeleton

- **Step**: Prompt 6
- **Summary**:
  - Implemented `internal/discovery/udp_windows.go` (`//go:build windows`): `ListenUDPReuse` using `net.ListenConfig.Control` with `SO_REUSEADDR` and `SO_BROADCAST`.
  - Implemented `internal/discovery/interfaces.go`: `ComputeBroadcastIPv4` and `EnumerateBroadcastTargets` isolating per-interface errors on virtual/VPN/Hyper-V/WSL adapters.
  - Implemented `internal/discovery/discovery.go`: periodic UDP beacon broadcasting, manual `--peer ip:port` registration, self `PeerID` filtering, `syncstate.Store` upsert, stale-peer expiry, and clean `context.Context` shutdown.
  - Implemented `internal/app/node.go`: `Node.Start(ctx)` / `Node.Stop()` wiring `config`, `syncstate`, and `discovery`, atomically writing `<data-dir>/runtime.json` with actual bound TCP/UDP ports & `PeerID`, and logging `"peer discovered"` via `slog` (`pid`, `ppid`, `peer_id`, `name`, `addr`).
  - Wired `cmd/lanshare/main.go` to start `app.Node` and handle `os.Interrupt`/`SIGTERM` cleanly.
  - Wrote deterministic loopback UDP and `Node.Start/Stop` tests in `internal/discovery/discovery_test.go` and `internal/app/node_test.go`.
  - Updated `ARCHITECTURE.md` and `docs/logs/`.
- **Files Touched**:
  - `internal/discovery/udp_windows.go`, `internal/discovery/interfaces.go`, `internal/discovery/discovery.go`, `internal/discovery/discovery_test.go` (created)
  - `internal/app/node.go`, `internal/app/node_test.go` (created)
  - `cmd/lanshare/main.go` (updated)
  - `ARCHITECTURE.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -v ./internal/discovery/... ./internal/app/...`: PASS (`discovery` 3.880s, `app` 4.346s)
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Stayed strictly within allowed scope (`internal/discovery`, `internal/app`, `cmd/lanshare`, `ARCHITECTURE.md`, `docs/logs/`); zero git commands executed.

---

## 2026-12-17 — Prompt 7: Pure Transfer Streaming, Control Handshakes, and Offer Handlers

- **Step**: Prompt 7
- **Summary**:
  - Implemented `internal/transfer/stream.go`: `SendFile(ctx, conn, filePath, startOffset, hashSeed)` and `ReceiveFile(ctx, conn, partPath, metaPath, lockPath, startOffset, totalSize, modTimeUnix, expectedSHA256, hashSeed, onProgress)` using `SetDeadline`/`SetReadDeadline`/`SetWriteDeadline`, `io.TeeReader` inline SHA-256 computation, dedicated `.lock` acquisition via `internal/storage`, `.meta.json` updates, `f.Sync()` + close before `ACK`, and corrupted `.part`/`.meta.json` cleanup + `ERR` on checksum mismatch.
  - Implemented `internal/transfer/control.go`: `ExchangeHello` (`HELLO` handshake) and `RequestFileList`/`ServeListResponse` (`LIST_REQ`/`LIST_RESP` enforcing relative paths via `internal/security.SanitizeListing`).
  - Implemented `internal/transfer/offer.go`: `SendPushOffer` and `HandlePushOffer` (`PUSH_OFFER` -> `ACCEPT`/`REJECT`, enforcing offer TTL and cancelling/cleaning up immediately if the control connection drops while waiting for human approval).
  - Wrote unit/integration tests over `net.Pipe` and `127.0.0.1` TCP in `internal/transfer/transfer_test.go`.
  - Updated `ARCHITECTURE.md` and `docs/logs/`.
- **Files Touched**:
  - `internal/transfer/stream.go`, `internal/transfer/control.go`, `internal/transfer/offer.go`, `internal/transfer/transfer_test.go` (created)
  - `ARCHITECTURE.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -v ./internal/transfer/...`: PASS (`4.266s`)
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Stayed strictly within allowed scope (`internal/transfer`, `ARCHITECTURE.md`, `docs/logs/`); zero git commands executed.

---

## 2026-12-17 — Prompt 8: Child `--worker`, Single-`select` Supervisor Loop, and Passive Redirect Wiring

- **Step**: Prompt 8
- **Summary**:
  - Implemented `internal/worker/worker.go`: `Run(ctx, in, out)` reading JSON `run` command, watching `stdin` for `cancel`/EOF, logging `slog` strictly to `os.Stderr`, emitting NDJSON `listening`/`progress`/`completed`/`failed` on `out`, and enforcing `:0` single-accept, control-peer IP verification, constant-time `TOKEN_AUTH{transfer_id, token}`, connect timeout, and atomic commit into `downloads/`.
  - Wired `--worker` in `cmd/lanshare/main.go` to call `worker.RunWithOptions` with `slog` strictly on `os.Stderr`.
  - Implemented `internal/transfer/supervisor.go`: configurable `WorkerExec` (defaulting to running executable + `--worker`, overridable for `TestMain` re-exec), single-`select` parent supervisor loop (`acceptCh`, `workerMsgCh`, offer-expiry ticker, `ctx.Done()`), passive `REDIRECT{port, token}` handling for `PULL_REQ` and accepted `PUSH_OFFER`, `SendSemaphore` gating on every `send`-direction worker with guaranteed permit release on exit, `WorkerPID` tracking, and `history.jsonl` persistence.
  - Wired `transfer.Supervisor`, `storage.SharedIndexer`, and `storage.HistoryStore` into `internal/app/node.go`.
  - Wrote unit tests in `internal/worker/worker_test.go` and real re-exec child-worker integration tests via `TestMain` in `internal/app/integration_test.go` covering PULL, PUSH, one-time token validation, wrong-IP rejection, connect timeout, and upload semaphore gating.
  - Updated `ARCHITECTURE.md`, `OS_MAPPING.md`, and `docs/logs/`.
- **Files Touched**:
  - `cmd/lanshare/main.go` (updated)
  - `internal/worker/worker.go`, `internal/worker/worker_test.go` (created)
  - `internal/transfer/supervisor.go` (created)
  - `internal/app/node.go` (updated), `internal/app/integration_test.go` (created)
  - `ARCHITECTURE.md`, `OS_MAPPING.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -v ./internal/worker/... ./internal/transfer/... ./internal/app/...`: PASS (`worker` 4.779s, `transfer` 5.371s, `app` 9.070s)
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Stayed strictly within allowed scope (`cmd/lanshare`, `internal/worker`, `internal/transfer`, `internal/app`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/`); zero git commands executed.

---

## 2026-12-17 — Prompt 9: Resumable Transfers, Prefix SHA-256, Auto-Accept, and Parent-Owned Retry

- **Step**: Prompt 9
- **Summary**:
  - Added `internal/transfer/retry.go`: `RetryPolicy` (exponential backoff with `crypto/rand` jitter, `MaxHashRestarts = 1`), `SeedSHA256Prefix` (`[0:offset)` prefix hashing helper), and `inspectResumePart` (validating `.part` + `.meta.json` under `<file>.lock`).
  - Extended `internal/transfer/supervisor.go` and `internal/app/node.go`: parent-owned retry loops (`StartPullWithOptions`, `StartPushWithOptions`) preserving stable `TransferID` across attempts, driving `retrying -> handshaking -> transferring / failed`, deleting `.part`/`.meta.json` and restarting **once** from offset `0` on SHA-256 mismatch (failing to history on 2nd mismatch), and auto-accepting matching resumed incoming `PUSH_OFFER`s with existing offset without re-prompting the human (rejecting same-`TransferID` metadata mismatches with `RESUME_META_MISMATCH`).
  - Added unit tests in `internal/transfer/retry_test.go` and full `127.0.0.1` real-worker integration tests in `internal/app/resume_retry_test.go` (resume from offset + prefix SHA-256, metadata mismatch rejection, auto-accept on resumed push offer, hash-mismatch delete-and-restart-once both succeeding and failing twice, and parent-owned retry/backoff after mid-stream disconnect).
  - Updated `ARCHITECTURE.md`, `OS_MAPPING.md`, and `docs/logs/`.
- **Files Touched**:
  - `internal/transfer/retry.go`, `internal/transfer/retry_test.go` (created)
  - `internal/transfer/supervisor.go` (updated)
  - `internal/app/node.go` (updated), `internal/app/resume_retry_test.go` (created)
  - `ARCHITECTURE.md`, `OS_MAPPING.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -v ./internal/transfer/... ./internal/app/...`: PASS (`transfer` 4.389s, `app` 15.712s)
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Stayed strictly within allowed scope (`internal/transfer`, `internal/app`, `ARCHITECTURE.md`, `OS_MAPPING.md`, `docs/logs/`); zero git commands executed.

---

## 2026-12-17 — Prompts 10 & 11: SSE Progress Broker, Lifecycle Shutdown Coordinator, and Embedded Local Web UI

- **Step**: Prompts 10 & 11
- **Summary**:
  - Implemented `internal/progress/broker.go` & `broker_test.go`: fan-out SSE `Broker` with bounded per-subscriber queues, ~10/sec per-job throttling, EMA speed & ETA calculation, slow-client intermediate progress coalescing, guaranteed terminal-event preservation, and deadlock-free `abortCh` shutdown.
  - Implemented `internal/lifecycle/shutdown.go` & `lifecycle_test.go`: `WatchSignals` (`signal.NotifyContext`) and `Coordinator` (`sync.WaitGroup`, strict ordered shutdown: HTTP -> UDP -> TCP -> cancel -> workers -> WaitGroup -> cleanup) logging `pid` & `ppid` via `slog`.
  - Implemented `internal/web/server.go`, `server_test.go`, and embedded offline vanilla UI (`internal/web/static/{index.html,styles.css,app.js}`): all 12 REST/SSE endpoints, `http.MaxBytesReader` streaming multipart push uploads into `outbox/`, `internal/security` `Host`/`Origin`/POST `X-LANShare-Client: 1` enforcement (exempting `GET /api/events`), native `<dialog>` incoming offer modal with TTL countdown, peer cards with drag-and-drop & manual add, shared file browser, live transfers list, history table, and SSE auto-reconnect + `/api/state` refresh.
  - Wired `progress.Broker`, `lifecycle.Coordinator`, and `web.Server` into `internal/app/node.go` and `internal/app/web_adapter.go`, with live tests in `internal/app/node_test.go`.
  - Updated `ARCHITECTURE.md`, `OS_MAPPING.md`, and `docs/logs/`.
- **Files Touched**:
  - `internal/progress/broker.go`, `internal/progress/broker_test.go` (created)
  - `internal/lifecycle/shutdown.go`, `internal/lifecycle/lifecycle_test.go` (created)
  - `internal/web/server.go`, `internal/web/server_test.go`, `internal/web/static/{index.html,styles.css,app.js}` (created)
  - `internal/app/node.go` (updated), `internal/app/web_adapter.go` (created), `internal/app/node_test.go` (updated)
  - `ARCHITECTURE.md`, `OS_MAPPING.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -timeout 45s -v ./internal/progress/... ./internal/lifecycle/... ./internal/web/... ./internal/app/...`: PASS (`progress` 3.594s, `lifecycle` 3.620s, `web` 5.268s, `app` 27.032s)
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Caught and fixed a deadlock during Prompt 10 testing where `Broker.Close()` waited on a detached slow subscriber's `pump()` blocked sending on `s.out`; added `abortCh` to `Subscription` so `Close()` / `Broker.Close()` always terminate promptly without blocking.
  - Zero git commands executed.

---

## 2026-12-17 — Prompt 12: Complete `cmd/lanshare/main.go` Wiring & Compiled-Binary E2E + Fault-Injection Tests

- **Step**: Prompt 12
- **Summary**:
  - Finalized `cmd/lanshare/main.go` wiring `lifecycle.WatchSignals`, `app.Node` (normal mode with all CLI flags + startup `ui_url` log), and `worker.RunWithOptions` (`--worker` mode).
  - Created `cmd/lanshare/e2e_test.go` with `TestMain` building the `lanshare` binary once into `os.MkdirTemp` (cleaned up on exit), reading `runtime.json` for `:0` bound ports on `127.0.0.1` only, and polling with timeouts:
    - `TestE2ETwoCompiledNodesPullPushAcceptRejectAndSSE`: two compiled instances linked via `--peer` exercising `HELLO`, relative `LIST`, `PULL`, `PUSH` reject & accept, SHA-256 verification, `/api/state`, `/api/history`, and `/api/events` SSE.
    - `TestE2EFaultInjectionKillSenderWorkerRetryResumeAndVerifySHA256`: starts a 16 MiB PULL, reads the active sender `WorkerPID` from `/api/state` once bytes have streamed into `.part`, kills that worker OS process (`Process.Kill()`), and verifies parent reaping, backoff retry, `.part` offset resume with a new sender `WorkerPID`, and final full-file SHA-256 verification.
  - Verified full repository suite (`go test -race ./...`, `go vet ./...`, `gofmt -l .`).
  - Updated `ARCHITECTURE.md` and `docs/logs/`.
- **Files Touched**:
  - `cmd/lanshare/main.go` (updated)
  - `cmd/lanshare/e2e_test.go` (created)
  - `ARCHITECTURE.md` (updated)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go test -race -timeout 120s ./...`: PASS (all 15 packages passed, including `lanshare/cmd/lanshare` in 41.700s)
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Zero git commands executed; all packages green under `-race`.

---

## 2026-12-17 — Prompt 13: `README.md` & Final Windows Build Verification

- **Step**: Prompt 13
- **Summary**:
  - Created `README.md` covering Windows build instructions (`go build -o lanshare.exe ./cmd/lanshare`), firewall/loopback/LAN guidance, two-instance PowerShell startup commands, a Mermaid end-to-end architecture flowchart, a structured 5th-semester OS lab report outline across `Member 1` / `Member 2` / `Member 3`, and a 7-step live lab demo script.
  - Updated `docs/logs/{STATE.md,DECISIONS.md,HISTORY.md}`.
  - Verified `go build -o lanshare.exe ./cmd/lanshare`, `go vet ./...`, and `gofmt -l .`.
- **Files Touched**:
  - `README.md` (created)
  - `docs/logs/STATE.md`, `docs/logs/DECISIONS.md`, `docs/logs/HISTORY.md` (updated)
- **Verification / Test Runs**:
  - `go build -o lanshare.exe ./cmd/lanshare`: PASS
  - `go vet ./...`: PASS
  - `gofmt -l .`: empty
- **Issues & Notes**:
  - Strictly within allowed scope (`README.md`, `docs/logs/`); zero git commands executed. `lanshare.exe` is gitignored via `.gitignore`.
