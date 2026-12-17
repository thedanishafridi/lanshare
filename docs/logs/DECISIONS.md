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
