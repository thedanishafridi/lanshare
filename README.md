<div align="center">
<h1>LANShare</h1>
<p>Peer-to-peer file sharing for a Windows LAN, built as an Operating Systems course project.<br>Each transfer runs in its own child process, and the parent tracks it through pipes, a semaphore, file locks and a Job Object.</p>
</div>

![Alice's LANShare page after pulling two files from Bob: worker PIDs, SHA-256 OK badges and the history table](docs/media/ui.png)

LANShare is a single Go binary. Run it on two machines on the same network (or twice on one machine) and each node finds the other over UDP broadcast. You browse a peer's `shared/` folder in a local web page, pull files from it or drag files onto it, and watch every transfer run in a separate `lanshare.exe --worker` process with a live progress bar and a SHA-256 check at the end.

The course proposal targeted C++ on Linux. This build keeps every proposal objective and OS concept and maps each one to its Windows equivalent: `fork()` becomes a self-exec worker, `pipe()` becomes anonymous stdin/stdout pipes, `flock()` becomes `LockFileEx`, and `SIGCHLD` plus `waitpid()` become a `cmd.Wait()` reaper inside a Job Object. [docs/os-mapping.md](docs/os-mapping.md) has the full table.

## How a transfer works

1. **Discovery.** Every node broadcasts a beacon on UDP 9999. Add `--peer ip:port` when the network drops broadcasts.
2. **Request.** A pull sends `PULL_REQ` on the peer's TCP control port; a push sends `PUSH_OFFER`, which the receiver accepts or rejects within 60 seconds.
3. **Worker.** The parent starts a `--worker` child, which listens on a random port. The parent replies `REDIRECT{port, token}` and goes back to accepting connections.
4. **Stream.** The other side connects to the worker with the one-time token. The worker writes `<name>.part`, hashes as it goes, reports progress over its stdout pipe, then fsyncs and renames the file into `downloads/`.
5. **Recovery.** If a worker dies, the parent reaps it, backs off and starts a new worker that resumes from the `.part` offset.

## Run it

You need Windows and Go 1.26.0 or later. `go.mod` sets `go 1.26.0`, so an older `go` (1.21 or later) downloads 1.26.0 automatically. The tests also pass on 1.27.5.

```powershell
go build -o lanshare.exe ./cmd/lanshare
```

To try it on one machine, start two nodes in two terminals:

```powershell
.\lanshare.exe --port 9001 --peer 127.0.0.1:9002 --data-dir .\data_alice --name Alice --ui-addr 127.0.0.1:8080
```

```powershell
.\lanshare.exe --port 9002 --peer 127.0.0.1:9001 --data-dir .\data_bob --name Bob --ui-addr 127.0.0.1:8081
```

Open `http://127.0.0.1:8080` for Alice and `http://127.0.0.1:8081` for Bob. Files you put in `data_bob\shared\` show up when Alice clicks **Browse** on Bob's card.

Across two PCs, allow `lanshare.exe` on **Private** networks in Windows Defender Firewall so the UDP discovery port, the TCP control port and the workers' random data ports can receive connections.

## Flags

| Flag | Default | What it sets |
| --- | --- | --- |
| `--port` | `9000` | TCP control port (`0` picks a free one) |
| `--discovery-port` | `9999` | UDP discovery port (`0` turns discovery off) |
| `--peer` | none | A peer `ip:port` to add without discovery; repeatable |
| `--data-dir` | `./data` | Root for `shared/`, `downloads/`, `outbox/`, `history/` and `runtime.json` |
| `--name` | hostname | Name shown to other peers |
| `--ui-addr` | `127.0.0.1:8080` | Web UI address; must be loopback |
| `--worker` | `false` | Internal: set by the parent when it starts a worker |

`LANSHARE_BIND_HOST` sets the host the TCP control listener binds to (default all interfaces). `LANSHARE_DISABLE_IFACE_BROADCAST=1` turns off the per-interface broadcasts. Both exist for the end-to-end tests.

## Security model

The web UI listens on loopback only. It rejects requests whose `Host` or `Origin` is not loopback and requires an `X-LANShare-Client: 1` header on every `POST`, which blocks CSRF and DNS rebinding from other sites. Peers can only read `shared/` and write `downloads/`; paths are resolved inside those roots, junctions included, and Windows reserved names are renamed. Traffic between peers is plain TCP and discovery beacons are not signed, so run it on a network you trust.

## Docs

- [docs/lab-guide.md](docs/lab-guide.md): report outline and the step-by-step viva demo
- [docs/os-mapping.md](docs/os-mapping.md): each proposal OS concept, its Windows/Go implementation, owner and test
- [docs/architecture.md](docs/architecture.md): wire protocol, sequence diagrams, state machine and package layout
- [docs/project-context.md](docs/project-context.md): the proposal objectives and the Windows/Go pivot
- [docs/proposal.md](docs/proposal.md): the original course proposal
- [docs/development.md](docs/development.md): checks, the race detector setup and repo conventions

## Team

BS (CS)-5A, Fall 2026.

- Mir Huzaifah Ali: networking, discovery and the wire protocol
- M Huzaifa: process management, IPC, synchronization and shutdown
- Danish Habib: storage, SHA-256 integrity, streaming, history and the web UI
