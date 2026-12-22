<div align="center">
<h1>LANShare</h1>
<p>Peer-to-peer file sharing for a Windows LAN, built as an Operating Systems course project.<br>Each transfer runs in its own child process, and the parent tracks it through pipes, a semaphore, file locks and a Job Object.</p>
</div>

![Alice's LANShare page: her laptop in the middle with its menu open, and Bob's laptop on the ring around it](docs/media/ui.png)

LANShare is a single Go binary. Run it on two machines on the same network (or twice on one machine) and each node finds the other over UDP broadcast. You browse a peer's `shared/` folder in a local web page, pull files from it or drag files onto it, and watch every transfer run in a separate `lanshare.exe --worker` process with a live progress bar and a SHA-256 check at the end.

The course proposal targeted C++ on Linux. This build keeps every proposal objective and OS concept and maps each one to its Windows equivalent: `fork()` becomes a self-exec worker, `pipe()` becomes anonymous stdin/stdout pipes, `flock()` becomes `LockFileEx`, and `SIGCHLD` plus `waitpid()` become a `cmd.Wait()` reaper inside a Job Object. [docs/os-mapping.md](docs/os-mapping.md) has the full table.

[linux/](linux/README.md) holds the C++ version from the proposal: a separate terminal program for Ubuntu that calls `fork()`, `pipe()`, `waitpid()` and the rest directly. The two versions don't talk to each other.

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

Open `http://127.0.0.1:8080` for Alice and `http://127.0.0.1:8081` for Bob. Files you put in `data_bob\shared\` show up when Alice clicks Bob on the ring.

Double-clicking `lanshare.exe` works too: it opens the page in your browser and stays in the notification area, where the icon's menu has ghost mode and Quit. Starting it again opens the same page instead of a second node.

## What the page does

- **Send** by dropping files or folders on a device. They ask once for the whole lot, and a batch can hold up to 1000 files.
- **Share** files from the device menu in the middle of the ring. Anyone on the network can download those.
- **Ghost mode** hides this computer: nobody can see it, browse it or send to it. You can still send.
- **Pair** a device you use often by comparing a six-digit code on both screens. Its files then arrive without asking.
- **Connect a phone** by scanning a QR code with its camera. No app is needed. The phone can send files and download shared ones while its page is open.

Across two PCs, allow `lanshare.exe` on **Private** networks in Windows Defender Firewall so the UDP discovery port, the TCP control port and the workers' random data ports can receive connections. Phones need the same rule.

## Flags

| Flag | Default | What it sets |
| --- | --- | --- |
| `--port` | `9000` | TCP control port (`0` picks a free one) |
| `--discovery-port` | `9999` | UDP discovery port (`0` turns discovery off) |
| `--peer` | none | A peer `ip:port` to add without discovery; repeatable |
| `--data-dir` | `./data` | Root for `shared/`, `downloads/`, `outbox/`, `history/` and `runtime.json` |
| `--name` | hostname | Name shown to other peers |
| `--ui-addr` | `127.0.0.1:8080` | Web UI address; must be loopback |
| `--tray` | `false` | Open the page and stay in the notification area, as a double-click does |
| `--worker` | `false` | Internal: set by the parent when it starts a worker |

`LANSHARE_BIND_HOST` sets the host the TCP control listener binds to (default all interfaces). `LANSHARE_DISABLE_IFACE_BROADCAST=1` turns off the per-interface broadcasts. Both exist for the end-to-end tests.

## Security model

The web UI listens on loopback only. It rejects requests whose `Host` or `Origin` is not loopback and requires an `X-LANShare-Client: 1` header on every `POST`, which blocks CSRF and DNS rebinding from other sites. Peers can only read `shared/` and write `downloads/`; paths are resolved inside those roots, junctions included, and Windows reserved names are renamed. 

Traffic between computers runs over TLS 1.3. Each node has its own key, kept in `identity.key` and encrypted to the Windows account. An unpaired device proves only that it is the same device as earlier in the connection, so someone who controls the network could still pose as a stranger you have never met. Pairing closes that gap: both people compare a six-digit code, and from then on the name only counts with the right key behind it. Discovery beacons are not signed, so names on the ring are claims until a device is paired.

Phones are the exception: their page is plain HTTP, because a phone's browser would reject a certificate made by this app. Anyone on the same network who can capture traffic could read those files. The entrance is open only while a code is on screen or a phone is connected, a code works once and for two minutes, and somebody at the computer has to allow each phone. It has none of the control page's routes.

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
