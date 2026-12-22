# LANShare continuity

## Handoff (2026-12-22), newest state, supersedes older sections where they differ

- All of the work below is committed on `master` in feature commits after `8672686`.
- The user wants the main session to build everything itself: no builder agents. They judge the look; no critics.
- Done and checked in a headless browser: pencil rename with no input box, ghost mode, theme switch, batches and folder sends, history groups, Open and Show in folder, Your shared files, All devices search (201 devices), tray app (`internal/tray`, `cmd/lanshare/desktop.go`, `scripts/icons.mjs`), notification accepted by Windows, tab title count. Resume-record flush made rarer: 90 MB took 12 s, now 4 s.
- Encryption is built and tested (`internal/secure/secure.go`, `internal/transfer/peerconn.go`, key file `identity.key` protected with DPAPI).
- Paired devices are built and tested: `internal/secure/trust.go`, `internal/transfer/pairing.go`, `internal/app/trust.go`, `internal/web/pairing.go`, tests in `internal/app/trust_test.go`. Screens: pair row in the peer drawer, code dialog `#pair`, Paired devices drawer from the node popover. The outgoing flow was shot at 1440 light and looks right, and so do incoming, the Paired devices drawer (switch and remove clicked) and the ring badge. Not seen: the failed state and the name-copied warning.
- Phone join by QR is built and tested: `internal/qr`, `internal/phone` (gate, own LAN listener, phone page in `static/`), `internal/transfer/upload.go`, `internal/app/phones.go`, `internal/web/phones.go`, SSE event `phones`, `StateResponse.phones`. PC routes: POST/DELETE `/api/phones` (show or end the code), POST `/api/phones/{id}` `{allow}`, DELETE `/api/phones/{id}`.
  - Done: tests (`internal/app/phone_test.go`, `internal/qr`, `internal/web/trust_test.go`), computer screens, tray notification. The QR equals npm's `qrcode-terminal` drawing module for module. Not scanned with a real phone yet.
  - Phone page and drawer looked at in light, dark, 390 and ghost mode.
- Docs are written and `pwsh scripts/check.ps1` passes. 315 MB took 13.4 s with encryption on. Design: `D:/claude-work/tmp/lsplan/security-design.md`. Notes on what was built:
  - `internal/secure`: Ed25519 identity in `<data-dir>/identity.key`, TLS 1.3 both ways, fingerprint = SHA-256 of the public key. One dial helper in `internal/transfer`, handshake in `handleControlConn` after the ghost check, worker gets the key and the expected peer fingerprint over stdin, every later connection of a transfer must match its first fingerprint. `ProtocolVersion` goes to 2.
  - Pairing over the control connection: commit(nonceA), nonceB, reveal nonceA, 6-digit code from both fingerprints and nonces, both people confirm, then `trusted.json`. Auto-accept is on once paired, with a switch per device. Decided only by the connection's fingerprint.
- The Ubuntu terminal version is built (`linux/`). The bee flight the user asked for on 2026-12-22 is built in `internal/web/static/bee.js`: pressing the logo's bee sends it round the page with its shadow; the user approved it ("Lovely well done"). Still open: a scan with a real phone.

### Next job: Ubuntu terminal version (agreed 2026-12-22, nothing built yet)

Why: the teacher may ask for it, and `docs/proposal.md` promises a Linux app with `fork()`, POSIX semaphores, Linux file locks, signals, `waitpid()` and a command-line interface.

DECIDED 2026-12-22: build the C++17 version first, in `linux/`. The user may want the Go and C version (the plan below) after it, so keep that plan. Reason, from the submitted Word proposal: it names C++17, G++, Make, OpenSSL and Ubuntu, a terminal interface, and `fork()` children that handle clients directly, with `execve()` optional. Its flowchart shows the same: `poll()`, `accept()`, `fork()`, then LIST / GET / PUT in the child, `sem_wait()`, `flock()`, `fsync()`, `rename()`, and a pipe back to the parent. Encryption and cross-platform support are out of its scope. So `linux/` is a small separate terminal app that follows it literally, with the Go app shown as the extra. Python was considered and rejected: wrong language again, and it hides `sem_open()`.

State: `linux/` is built and tested on Ubuntu 24.04 in Docker. `make test` passes, also with the address and undefined-behaviour sanitizers. Two containers on one Docker network found each other by broadcast and moved a 1.5 GB file and a 30 MB file with matching checksums; Ctrl+C and SIGTERM end it cleanly. The receiver writes to disk every 32 MB because leaving it all to the final `fsync()` took longer than the sender waited. Not tested: VMware, two physical computers, a real Wi-Fi. The user has no VMware; a teammate's laptop does, the demo runs there, and the user can ask them for a final check with `linux/README.md`. To test again here: start Docker Desktop (`E:\Docker\Docker`), then `docker start lanshare-test`; it has the compiler and mounts `linux/` at `/src`, read only.

Later, maybe: the Go and C version. Decided with the user for it:
- Go stays ("go is fine"). No Python version and no C++ rewrite. Linux is added beside Windows; the Windows app and its page keep working as they are.
- One small C file (cgo, Linux only) makes the literal calls: `pipe()`, `fork()` then `exec()` at once, `waitpid()`, and the POSIX semaphore. The child must do nothing but async-signal-safe calls before `exec()`, because the Go parent has many threads.
- Keep the menu plain, like a normal terminal program: printed text, type a number, press Enter. No full-screen interface, colours, animation or terminal UI library (user, 2026-12-22).
- A numbered terminal menu that also works on Windows: send a file, browse a device's files, my shared files, pair a device, history, ghost mode, quit. It must also answer incoming offers and pairing requests, and show progress.
- Ubuntu and Windows nodes must transfer both ways over the existing protocol.
- Give the user a finished Linux binary, so the Ubuntu machine needs neither Go nor gcc.

Windows-only code that needs a Linux twin (`GOOS=linux go build ./...` fails today):
- `internal/ipc` (`supervisor_windows.go`, `job_windows.go`): fork and exec, SIGTERM then SIGKILL, and worker death with the parent (`PR_SET_PDEATHSIG` in place of the Job Object).
- `internal/syncstate/semaphore.go`: named POSIX semaphore, with permits recovered after a crash.
- `internal/storage/lock_windows.go`: Linux file locks.
- `internal/secure` (`secure.go`, `trust.go`): the key file uses DPAPI on Windows; on Linux use a file only the owner can read (0600).
- `internal/discovery/udp_windows.go`: socket options.
- `internal/desktop`, `internal/tray`, `cmd/lanshare/desktop.go`: tray stays Windows-only; opening files needs `xdg-open` or a clear "not available".
- Also import `x/sys/windows`: `cmd/lanshare/main.go`, `internal/app/trust.go`, `internal/app/web_files.go`, `internal/transfer/pairing.go`, `internal/transfer/peerconn.go`, `internal/web/files.go`, and some tests.

Order: Linux twins until it builds, then the C file, then the menu, then tests, then docs (`README.md`, `docs/os-mapping.md`, `docs/architecture.md`, `AGENTS.md`, which says Windows-only).

Done when: the tests pass on Windows and in an Ubuntu container; a Windows node and an Ubuntu node send a file each way with matching hashes; `strace` in the container shows the real calls; killing a worker resumes the transfer and leaves no zombie. Docker Desktop is installed but was stopped, and there is no Ubuntu in WSL. C: is nearly full, so check where Docker keeps its images before pulling one.

The user will run Ubuntu in VMware. Bridged networking gives the VM its own address on the LAN; with NAT, other PCs can't find or reach it on their own. University Wi-Fi may block device-to-device traffic, so test in the room and keep a phone hotspot ready.

Leftover: `backup-before-rebase` is fully contained in master. The safety hook blocked deleting it, so the user has to run `git branch -D backup-before-rebase`.
- User's demo: 127.0.0.1:8080 and 8081, data in `D:/claude-work/tmp/lsdemo2`; restart it on each new build. Test pair: `node D:/claude-work/tmp/lsnew/run.mjs <exe>` on 8281 and 8282.

## State (2026-12-18)

- master at `589360e`, pushed. Health pass done: 4 bug fixes, LF `.gitattributes`, `scripts/check.ps1`, Windows CI, docs moved to `docs/`, new README with `docs/media/ui.png`.
- Checks: build, vet, staticcheck, gofmt, `go test ./...` all pass. `-race` not run locally (no gcc); CI on windows-latest runs it.

## Standing rules from the user

- Do not stop midway or hand off to a fresh session; finish the work in the session it started in. Usage limit is not a reason to pause (user, 2026-12-18).
- Changed 2026-12-22: Linux support in Go, with one small C file, is now wanted beside Windows. Still no C++ rewrite. This replaces: never port the backend to Linux or C++; it stays Go on Windows (user, 2026-12-18). Drop the "Linux backend" idea from all plans and docs suggestions.
- UI must follow px-ux-craft and be modelled on the best-designed apps in this domain (LocalSend, PairDrop, Syncthing and similar), researched on the web.
- UI intake was not answered (user asleep). Calls made: dark default plus light via prefers-color-scheme, calm blue accent, Inter + JetBrains Mono, Lucide icons, all vendored offline.

## Progress (overnight run)

- Code items 1-9 and 11 done and pushed (origin/master d454f0d). The remote history had been rewritten by the owner (same trees, new shas); local was rebased onto it, and the old local tip is kept as branch `backup-before-rebase`.
- Item 10 (supervisor split): builder running.
- UI redesign: visual-builder running, files uncommitted in internal/web/static/ (+ fonts/). After it lands: review stills, run 2 critics, commit, push, retake docs/media/ui.png, update README alt text.
- Then: final `pwsh scripts/check.ps1`, H docs, report to user.

## Environment

- C: is full (about 150 MB free). Always set `GOMODCACHE=D:/claude-work/gomod GOCACHE=D:/claude-work/gocache GOTMPDIR=D:/claude-work/tmp TMP=D:/claude-work/tmp TEMP=D:/claude-work/tmp`. Tools in `D:/claude-work/gobin`.
- `gh` has write, not admin: repo description and topics need the owner.
- `docs/proposal.md` is the submitted proposal: never edit.

## User request (verbatim intent): "fix all the issues you found" and "bring the UI to a better font, icon library, proper color scheme"

### Code fixes, in order (each with a regression test, one commit each, push)

1. Upload semaphore: make it a real cross-process Win32 named semaphore (`CreateSemaphoreW` / `WaitForSingleObject` / `ReleaseSemaphore` via `x/sys/windows`), named per node, held by each send worker. Two-process test like `TestTwoProcessLockContention`. Update `docs/os-mapping.md` row 2a and `docs/lab-guide.md`.
2. Lock sidecars: `<name>.lock` files land in `downloads/` next to user files (seen: `lecture-notes.pdf.lock`). Move to `<data-dir>/.locks/` (hashed names). Update docs.
3. Manual peers keep the address as their name (`127.0.0.1:9002`) after connecting; trace why HELLO does not update the name (seen with `--discovery-port 0`).
4. Tests use `http.Get` with no timeout: `cmd/lanshare/e2e_test.go:139,157,300`, `internal/app/node_test.go:264,276`.
5. Size limits: `DefaultMaxFileSize` 10 GiB (`transfer/supervisor.go:496`, `transfer/offer.go:137`) vs `MaxUploadBytes` 2 GiB (`web/server.go:32`). Verify and use one source.
6. Discarded errors: `web/server.go:356,361,547,555`, `app/web_adapter.go:108-118` (CancelTransfer).
7. Discovery: per-source rate limit and peer-table cap in `discovery/discovery.go:345-372`.
8. Upload body has no time limit (`web/server.go:173`): per-request read deadline for push uploads.
9. Minor: `lock_windows.go:160` retries `ERROR_ACCESS_DENIED` 12 times; `history.go` 1 MiB line cap; `app.js:406` copy-then-reverse.
10. Split `transfer/supervisor.go` (1801 lines) into files by job (offers, retry, worker lifecycle) keeping the single `select` owner. Existing tests are the characterization net.
11. Try lowering `go.mod` to `go 1.26` if it builds; then govulncheck can run (it fails on the 1.27 stdlib today).

### UI redesign (runs in px-cook; refine, keep every feature and state)

- Constraints: offline, no CDN, no build step, everything embedded via `//go:embed` in `internal/web/static/`. Font = self-hosted OFL woff2; icons = vendored SVG (Lucide, ISC) as an inline sprite.
- Keep all views: peer cards with drag-drop, add peer form, shared browser, active transfers (progress, speed, ETA, worker PID, SHA-256 badge), offer dialog with TTL countdown, history table, live SSE badge.
- Known UI lint from `ui_probe.mjs shot`: default focus rings on inputs and buttons, `favicon.ico` 404, no `prefers-reduced-motion`, `.progress-fill` animates width, hover outside `@media (hover: hover)`, tap targets under 44 px.
- Before shot: `docs/media/ui.png`. Recreate demo data: two nodes from `D:/claude-work/tmp/lsdemo2` (see README run commands with `--discovery-port 0`), pull files via `POST /api/transfers/pull` with header `X-LANShare-Client: 1`.
- Intake still to ask the user once: light, dark or both; accent colour; font pick (default: Inter or IBM Plex Sans + JetBrains Mono for PIDs and hashes).

## Now

Goal: Ship the UI critique plus the seven agreed additions for LANShare

1. [todo] Persist peer ID, name, ghost and theme in data-dir settings.json (no look) Check: go test ./internal/config ./internal/app passes with a restart test showing same peer ID and name
2. [todo] Rename device live from the node popover Check: go test shows a renamed node's next beacon and HELLO carry the new name; user approves the clip
3. [todo] Ghost mode blocks beacons, HELLO, lists, pulls and offers while outbound still works Check: go test with two nodes proves each inbound path refused and an outbound push completes; user approves the clip
4. [todo] Theme switch on the orbit ring, drag, click and keyboard, remembered Check: probe shows theme persists after reload in both themes; user approves the clip
5. [todo] Drop zone art redrawn and italics removed Check: grep finds no italic in styles.css; user approves the stills
6. [todo] Logo options shown on dark and light at 16, 32 and 128 px, chosen one wired in Check: user picks one and header plus favicon use it
7. [todo] Multiple files and folders in one send Check: go test sends 5 files and a nested folder with matching hashes; user approves the clip
8. [todo] Open file and Show in folder on received transfers (no look) Check: go test proves only paths inside downloads are opened and executables are never launched
9. [todo] Windows notification and tab badge for offers Check: running exe raises a notification on an offer; tab title shows the count
10. [todo] Double-click start opens the browser, tray with ghost and quit, single instance (no look) Check: running exe with no flags opens the UI and Quit exits cleanly
11. [todo] Shared files screen with add and remove Check: go test covers add, remove and path escape; user approves the clip
12. [todo] Searchable all-devices list for crowds Check: 256 simulated peers render with no overlap at 1440 and 390 and perf p95 under 20 ms; user approves the stills
13. [todo] Encrypted and authenticated peer traffic (no look) Check: go test shows a captured stream lacks the plaintext and a wrong identity is refused
14. [todo] Trusted devices by short code Check: go test shows a paired peer auto-accepts and an unpaired or impersonating peer does not; user approves the clip
15. [todo] Phone join by QR with pairing and access control Check: go test shows an unpaired phone gets 401 on every API and a paired phone sends and receives a file; user approves the clip
16. [todo] Docs, threat notes, full checks and recorded walkthrough (no look) Check: pwsh scripts/check.ps1 exits 0

