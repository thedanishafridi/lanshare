# Agent notes for LANShare

Windows-only Go 1.26+ course project: a LAN file-sharing node whose transfers run in child `--worker` processes. Read `README.md`, then `docs/development.md` for conventions.

`linux/` is a separate C++17 terminal program for Ubuntu that shares no code or protocol with the Go app. Its checks: `make test` in that folder, on Ubuntu.

## Commands

- Build: `go build -o lanshare.exe ./cmd/lanshare`
- All checks (gofmt, vet, staticcheck, tests): `pwsh scripts/check.ps1` (add `-Race` with gcc on PATH)
- One test: `go test -v ./internal/<pkg> -run <TestName>`

## Layout

- `cmd/lanshare`: entry point; `e2e_test.go` builds the binary and runs two nodes
- `internal/app`: `Node`, the composition root, and the web backend adapter
- `internal/transfer`: parent supervisor `select` loop, control protocol, offers, retry, streaming
- `internal/worker`, `internal/ipc`: the child worker and the parent side of its pipes and Job Object
- `internal/storage`: `.part` files, `LockFileEx` locks, the SHA-256 indexer, `history.jsonl`
- `internal/security`: path jail, filename sanitizing, loopback HTTP guard
- `internal/discovery`, `internal/protocol`: UDP beacons and the framed TCP wire format
- `internal/web`: HTTP API, SSE and the embedded vanilla JS UI in `static/`
- `docs/proposal.md` is the submitted course proposal: never edit it

## Boundaries

- Keep worker stdout for NDJSON IPC only; logs go to stderr.
- Every OS-specific file carries `//go:build windows`.
- No new dependencies beyond `golang.org/x/sys` without a reason in the commit message.
- Do not weaken tests or the HTTP guard to make a check pass.
