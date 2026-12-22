# Development

## Setup

- Windows 10 or 11. Every OS-specific file is `//go:build windows`; the code does not build on Linux or macOS yet.
- Go 1.26.0 or later, set in `go.mod` (also tested on 1.27.5). An older `go` downloads 1.26.0 on first use. `govulncheck` built with 1.26 cannot load the 1.27 standard library, so run it with `GOTOOLCHAIN=go1.26.12`; it reports no vulnerabilities there (go1.26.0 reports standard-library issues fixed in later 1.26 patches). The toolchain is about 250 MB; set `GOMODCACHE` to another drive if C: is short on space.
- For `go test -race`: `CGO_ENABLED=1` and a `gcc` on `PATH` (MSYS2 or MinGW-w64). Plain `go test ./...` needs no C compiler.

The only dependency outside the standard library is `golang.org/x/sys/windows` (for `LockFileEx`, Job Objects and socket options).

## Checks

One command runs what CI runs:

```powershell
pwsh scripts/check.ps1
```

It runs `gofmt -l`, `go vet`, `staticcheck` and `go test`. Add `-Race` to run the tests under the race detector, as CI does on `windows-latest` (`.github/workflows/ci.yml`). The full suite takes about 80 seconds; `cmd/lanshare` builds the real binary and runs two nodes end to end.

To run one package or one test:

```powershell
go test -v ./internal/storage -run TestTwoProcessLockContention
```

## Conventions

- Line endings are LF everywhere (`.gitattributes`). Without that, Git's `core.autocrlf=true` on Windows checks files out with CRLF and `gofmt -l` lists every Go file.
- Workers log only to stderr. Stdout is the NDJSON IPC channel to the parent, so a stray `fmt.Println` in worker code breaks the protocol.
- Every file operation on peer-supplied names goes through `internal/security` (`ResolveWithinRoot`, `SanitizeFilename`). Lock the dedicated hashed lock file in `<data-dir>/.locks/` (`storage.LockPathFor`), never the `.part` or the final file, and never write lock files next to user files.
- Close a file before `os.Rename` on Windows. `os.Rename` already replaces an existing target, so do not remove the target first.
- Any `send` worker holds a `SendSemaphore` permit for its whole life; release it on every exit path.

## Manual test checklist

1. Start Alice and Bob as in the README and confirm each appears on the other's peer list.
2. Pull a file from Bob's `shared/` and check the SHA-256 badge and the history row.
3. Push a file to Bob, reject it, push again and accept it.
4. Start a large transfer, kill its worker in Task Manager, and confirm a new worker PID resumes it.
5. Pair Alice with Bob, compare the codes, and confirm the next file arrives without a dialog.
6. Double-click `lanshare.exe`, connect a real phone by its QR code, and send a photo each way.
7. Press Ctrl+C on both nodes and confirm `Get-Process lanshare` finds nothing.

`docs/history/build-logs/` holds the decision and history logs from the original build; they describe the code as it was then.
