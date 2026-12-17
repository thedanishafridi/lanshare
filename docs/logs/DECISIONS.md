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
