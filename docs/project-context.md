# LANShare — Project Context

This document pairs the verbatim course proposal objectives and operating-system concepts from [proposal.md](proposal.md) with the approved **Windows / Go / Local Web UI** implementation pivot.

---

## 1. Verbatim Project Objectives (from Proposal)

1. To develop a practical peer-to-peer file-sharing application for computers connected to the same local network.
2. To implement automatic device discovery using UDP broadcast communication.
3. To establish reliable file transfers using TCP socket programming.
4. To demonstrate process creation and concurrent client handling using Linux fork().
5. To implement inter-process communication using pipes.
6. To demonstrate process synchronization using POSIX semaphores and Linux file locking.
7. To understand Linux signal handling and child-process management.
8. To implement efficient file management using Linux file operations and system calls.
9. To ensure file integrity through SHA-256 checksum verification.
10. To demonstrate the practical application of operating system concepts in a real-world software project.

---

## 2. Verbatim Main Concepts to be used (from Proposal)

1. **Process Management**: fork() — Create separate child processes for handling individual client connections; waitpid() — Monitor and reap terminated child processes; getpid() and getppid() — Identify running processes; execve() — Optional demonstration of process replacement through a separate helper executable; not required for the main architecture.
2. **Process Synchronization**: POSIX semaphores (sem_open(), sem_wait(), sem_post()) to control the number of simultaneous upload operations; flock() to prevent conflicting file operations when multiple processes access shared resources.
3. **Inter-Process Communication (IPC)**: pipe() — Establish communication between the parent server process and its child processes; child processes send transfer status and completion notifications to the parent process through the pipe.
4. **Signal Handling**: sigaction() — Handle signals such as SIGCHLD, SIGINT, and SIGTERM; waitpid() — Reap terminated child processes; kill() — Optionally send termination signals to specific child processes.
5. **Network Communication**: TCP sockets for reliable file transfers; UDP sockets for automatic device discovery; socket(), bind(), listen(), accept(), connect(), send(), and recv() for network communication.
6. **File Management**: Linux file operations such as open(), read(), write(), lseek(), fstat(), fsync(), rename(), and close(); temporary files and atomic renaming to prevent incomplete uploads from appearing as completed files.
7. **Concurrency and Multiprocessing**: Multiple child processes operating independently; parent process continues accepting new client connections while existing transfers are being handled.
8. **I/O Multiplexing**: poll() to monitor multiple file descriptors, including network sockets and IPC pipes.
9. **File Integrity**: SHA-256 checksum generation and verification using the OpenSSL cryptographic library.

---

## 3. Windows / Go / Web Pivot

While the academic proposal was written targeting C++/Linux/CLI, the implementation preserves **every single OS concept** faithfully on **Windows using Go 1.26+** and upgrades the user experience with a zero-dependency local browser UI. See [os-mapping.md](os-mapping.md) for the exact 1-to-1 concept mapping.

### 3.1 Platform & Language Constraints
- **Toolchain**: Go 1.26.0 or later (`go.mod` sets `go 1.26.0`; an older `go` downloads it automatically; also tested on 1.27.5) on Windows (`GOOS=windows`, `CGO_ENABLED=1` with MinGW/MSYS2 `gcc` for `go test -race`).
- **Build tags**: Use `//go:build windows` on all Windows-specific files (`LockFileEx`, Job Objects, console/signal helpers).
- **Dependencies**:
  - Standard library first (`net`, `os`, `os/exec`, `os/signal`, `crypto/sha256`, `crypto/rand`, `net/http`, `encoding/json`, `io`, etc.).
  - **UUID v4**: Generated directly via `crypto/rand` (no external UUID package needed).
  - **OS dependency**: `golang.org/x/sys/windows` is the sole justified third-party dependency for native Win32 synchronization, file locking, and Job Object syscalls.

### 3.2 Local Browser Web UI
- Served locally by the node (default `--ui-addr 127.0.0.1:8080`).
- **Zero build step & offline-first**: Pure vanilla HTML/CSS/JS embedded or served locally — no npm/bundler, no external CDNs, and no external fonts.
- **Required Views & Interactions**:
  1. **Peer Cards & Manual Add**: Live list of UDP-discovered peers plus a manual `ip:port` add form (backing the `--peer` fallback when LAN UDP broadcast is restricted).
  2. **Drag-and-Drop Send**: Drag and drop a file directly onto a peer card to stage it in `outbox/` and initiate a `PUSH_OFFER`.
  3. **Shared File Browser**: Browse a selected peer's `shared/` directory (filename, size, modified time) and trigger a `PULL` download.
  4. **Active Transfers List**: Real-time progress bar & percentage, bytes transferred, transfer speed, ETA, SHA-256 verification badge, and active **worker PID** (making the multi-process architecture visibly demonstrable).
  5. **Incoming Offer Modal**: Prompt to accept or reject incoming `PUSH_OFFER` requests with an active **~60-second TTL** countdown (auto-expires/rejects on timeout).
  6. **Transfer History View**: Persistent log of completed, failed, rejected, and integrity-failed transfers backed by `history/history.jsonl`.

### 3.3 CLI Interface & Flags
Single binary `lanshare.exe` supporting both normal node mode and spawned child worker mode:

| Flag | Purpose | Default / Notes |
| --- | --- | --- |
| `--port` | TCP control listener port | e.g. `9000` (or `0` for ephemeral in tests) |
| `--discovery-port` | UDP broadcast discovery port | e.g. `9999` |
| `--peer` | Manual peer `ip:port` fallback | Repeatable (`--peer 192.168.1.5:9000 --peer ...`) |
| `--data-dir` | Root directory for node data & state | e.g. `./data` |
| `--name` | Human-readable peer display name | Hostname if omitted |
| `--ui-addr` | Local HTTP bind address for Web UI | `127.0.0.1:8080` |
| `--worker` | Internal flag to launch binary in child transfer-worker mode | `false` (used by parent `os/exec`) |

### 3.4 Data Directory Layout (`--data-dir`)
All file access is strictly confined to subdirectories under `--data-dir` (with path-traversal protection):

```text
<data-dir>/
├── shared/               # Read-only shared files browsable & downloadable by peers
├── downloads/            # Final atomically renamed incoming files (+ transient *.part files during transfer)
├── outbox/               # Staged outbound files (e.g., from Web UI drag-and-drop) for PUSH transfers
├── history/
│   └── history.jsonl     # Append-only NDJSON transfer history (protected by OS file lock)
└── runtime.json          # Ephemeral node runtime info (PID, bound ports, UI URL); ignored in git
```

### 3.5 Passive Redirect Transfer Flow
Because Windows does not support `fork()` with inherited connected TCP sockets in the same way POSIX does, LANShare uses a **self-exec passive redirect architecture** that preserves strict process-per-transfer isolation while keeping the parent control loop completely non-blocking:

1. The **parent process** accepts an incoming TCP control connection and reads the initial protocol frame:
   - **`PULL_REQ`**: Remote peer wants to download a file from our `shared/` directory (`send`-direction on our side).
   - **`PUSH_OFFER`**: Remote peer wants to upload a file to our `downloads/` directory. Parent presents an incoming-offer prompt (60s TTL) to the user; only after **`ACCEPT`** does the transfer proceed.
2. **Upload Semaphore Gating**: Every **`send`-direction** worker (whether serving a remote `PULL_REQ` or sending an outbound `PUSH` after remote `ACCEPT`) is gated by the parent's **upload semaphore** (`SendSemaphore`) before spawning/streaming, bounding concurrent outbound transfers.
3. **Worker Spawn (`--worker`)**: The parent spawns a dedicated child process (`lanshare.exe --worker`) attached to its Windows Job Object and connected via anonymous stdin/stdout pipes.
4. **Ephemeral Bind (`:0`)**: The child worker opens a dedicated TCP listener on `:0`, reports its bound ephemeral port to the parent over its stdout IPC pipe, and waits for a single data connection.
5. **Control Redirect (`REDIRECT{port, token}`)**: The parent sends `REDIRECT{port, token}` on the control connection — where `token` is a cryptographically random one-time token bound strictly to `TransferID` — and immediately returns to accepting new control connections.
6. **Hardened Data Handshake**: The connecting peer dials `<host>:<port>`, presents `token` + `TransferID`, and the worker enforces:
   - **Single-accept** (listener closes immediately after the first valid connection),
   - **Source-IP check** (data peer IP must match the control peer IP),
   - **One-time token + `TransferID` binding**, and
   - **Connect timeout** (worker aborts cleanly if no valid connection arrives within the deadline).
7. **Streaming, Verification & Cleanup**: The worker transfers chunks, streams NDJSON progress/speed/SHA-256/status events back to the parent over its stdout pipe, uses `.part` + `fsync` + atomic rename + `LockFileEx` on writes, verifies SHA-256 integrity, and exits so the parent reaps it and releases any upload semaphore permit.

---

## 4. Team Ownership Alignment

- **Member 1 (Networking)**: UDP broadcast discovery, manual peer fallback, TCP control/data protocol (`internal/protocol`, `internal/discovery`, `internal/transfer/control.go`).
- **Member 2 (OS Process Management & Synchronization)**: Worker process spawning & reaping, anonymous pipe IPC, Windows Job Object & signal handling, OS upload semaphore, `LockFileEx` file locking (`internal/worker`, `internal/ipc`, `internal/lifecycle`, `internal/syncstate`).
- **Member 3 (File Transfer, Integrity & UI)**: Safe storage & atomic `.part` rename, chunked streaming & SHA-256 verification, transfer progress/speed/ETA tracking, `history.jsonl`, local HTTP/SSE API & vanilla Web UI (`internal/storage`, `internal/progress`, `internal/web`, `internal/web/static`).
