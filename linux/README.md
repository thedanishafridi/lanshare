# LANShare for the Ubuntu terminal

The C++17 version of LANShare described in the project proposal. Each computer on the network runs it, finds the others by itself, and can browse, download and send files. Every connection is handled by its own child process, made with `fork()`.

## Run it

```bash
sudo apt install g++ make libssl-dev
make
./lanshare --name Alice
```

Type a number and press Enter:

```
  1  Devices nearby
  2  Browse a device and download
  3  Send a file
  4  My shared files
  5  Answer someone who wants to send
  6  Transfers running now
  7  History
  8  Add a device by address
  0  Quit
```

Files you share go in `~/LANShare/shared/`. Files you receive land in `~/LANShare/downloads/`.

To try it on one computer, open two terminals and give each copy its own folder:

```bash
./lanshare --name Alice --dir ~/alice
```

```bash
./lanshare --name Bob --dir ~/bob
```

`make test` starts two copies and checks downloads, sending, bad requests, the semaphore, killed processes and quitting.

## In VMware

Set **VM > Settings > Network Adapter** to **Bridged**, so the virtual machine gets its own address on the network. With NAT, other computers can't find it. If Ubuntu's firewall is on, open the two ports:

```bash
sudo ufw allow 9090:9110/tcp
sudo ufw allow 9998/udp
```

If devices don't appear, the network may block broadcasts. Run `hostname -I` on the other computer and choose 8 to type its address.

## Where each concept is

| Concept | Calls | File |
| --- | --- | --- |
| Processes | `fork()`, `waitpid()`, `getpid()`, `getppid()`, `kill()` | `src/process.cpp`, `src/node.cpp` |
| Pipes | `pipe()`, `read()`, `write()` | `src/process.cpp`, `src/node.cpp` |
| Signals | `sigaction()` for `SIGCHLD`, `SIGINT`, `SIGTERM` | `src/process.cpp` |
| Semaphore | `sem_open()`, `sem_wait()`, `sem_post()` | `src/process.cpp` |
| File locks | `flock()` | `src/process.cpp` |
| Waiting on many things | `poll()` | `src/node.cpp` |
| TCP | `socket()`, `bind()`, `listen()`, `accept4()`, `connect()`, `send()`, `recv()` | `src/net.cpp`, `src/node.cpp` |
| UDP broadcast | `sendto()`, `recvfrom()` | `src/discovery.cpp` |
| Files | `open()`, `read()`, `write()`, `lseek()`, `fstat()`, `fsync()`, `rename()` | `src/transfer.cpp`, `src/main.cpp` |
| SHA-256 | OpenSSL `EVP_Digest...` | `src/transfer.cpp` |

`execve()` isn't used. The proposal lists it as optional.

The proposal's three roles match the files:

1. Networking: `net.cpp`, `discovery.cpp`
2. Processes: `process.cpp`, `node.cpp`
3. Transfers and the menu: `transfer.cpp`, `main.cpp`

## Show it working

While a large file is moving, in another terminal:

```bash
pstree -p $(pgrep -o lanshare)
tail -f ~/LANShare/activity.log
```

The first shows the parent with one child per connection. The second shows each `fork()`, each upload slot taken and each child reaped by `waitpid()`. Three uploads run at once; a fourth waits for the semaphore.

## Limits

Transfers aren't encrypted, and anyone on the network can download what is in `shared/`. An interrupted transfer starts again from the beginning. This version doesn't talk to the Windows app, which accepts only encrypted connections.
