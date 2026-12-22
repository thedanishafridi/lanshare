# LANShare for the Ubuntu terminal

The C++17 version of LANShare described in the project proposal. Each computer on the network runs it, finds the others by itself, and can browse, download and send files. Every connection is handled by its own child process, made with `fork()`.

## Set it up on a new Ubuntu computer

Tested on Ubuntu 24.04. Run everything as your normal user; only `apt` and `ufw` need `sudo`.

1. Install the tools. `procps` and `psmisc` are only for the tests and the demo.

   ```bash
   sudo apt update
   sudo apt install -y git g++ make libssl-dev procps psmisc
   ```

2. Get the code. The repo is private, so sign in with a GitHub account that has access to it. GitHub wants a personal access token here, not your password. You can also download the ZIP from the GitHub page, unpack it and open its `linux` folder.

   ```bash
   git clone https://github.com/thedanishafridi/lanshare
   cd lanshare/linux
   ```

3. Build it and check it. This takes a minute or two and must end with `All checks passed.`

   ```bash
   make
   make test
   ```

   If it doesn't, `SHOW_OUTPUT=1 make test` also prints what each copy showed.

4. In a virtual machine, do the [VMware](#in-vmware) steps.

5. Start it. Use a different name on each computer.

   ```bash
   ./lanshare --name Alice
   ```

6. Do steps 1 to 5 on a second Ubuntu computer on the same network. Within a few seconds, choosing 1 on each should list the other. Then put a file in `~/LANShare/shared/` on one and download it on the other with 2.

## Use it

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

If a device doesn't appear:

1. Run `hostname -I` on both. The addresses should start the same, like `192.168.1.20` and `192.168.1.31`. If they don't, a network adapter isn't on Bridged, or the computers are on different networks.
2. Run `ping` with the other computer's address. If nothing comes back, the network may block devices from reaching each other, as some university Wi-Fi does. Use a phone hotspot.
3. If `ping` works, choose 8 and type the other computer's address and port. The port is shown when it starts.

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
