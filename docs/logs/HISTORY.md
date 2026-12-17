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
