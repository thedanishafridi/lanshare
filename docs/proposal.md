# Software Project Proposal — LANShare

- **Course & Semester**: 5th Semester, Fall, BS (CS)-5A, 2026.
- **Title**: LANShare: A P2P Multi-Process File Sharing System for LANs.
- **Group Members**:
  - Mir Huzaifah Ali (02-134242-103)
  - M Huzaifa (02-134242-050)
  - Danish Habib (02-134242-108)

## Introduction

LANShare is a Linux-based peer-to-peer file-sharing application that enables multiple computers connected to the same Wi-Fi or Local Area Network (LAN) to discover one another and exchange files without requiring an internet connection or cloud storage. Each computer running LANShare can act as both a client and a server. The application uses UDP broadcast communication for automatic device discovery and TCP sockets for reliable file transfers. Users can discover nearby devices, browse their shared directories, and upload or download files directly. The system implements a multi-process architecture using Linux process management, where the server creates separate child processes using fork() to handle multiple client connections simultaneously. Inter-process communication, synchronization mechanisms, Linux file operations, and signal handling are incorporated to demonstrate fundamental operating system concepts in a practical application.

## Scope

The project focuses on developing a local network file-sharing solution that allows multiple devices to discover and exchange files efficiently. The system will support automatic device discovery, shared-directory browsing, peer-to-peer file uploads and downloads, simultaneous transfers, transfer progress monitoring, and file-integrity verification. The application will be developed in C++ using Linux system calls and POSIX APIs. Its primary environment will be Linux-based computers connected to the same local network. The initial implementation will provide a command-line interface and support reliable file transfers between multiple devices. Advanced functionality such as interrupted transfer recovery and bandwidth management may be introduced as additional improvements.

## Project Objectives (10)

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

## Main Features (7)

1. **Automatic Device Discovery**: Detect other LANShare devices connected to the same local network; use UDP broadcast communication to discover available devices; display discovered devices and their IP addresses.
2. **Shared File Browsing**: Browse files available in another device's designated shared directory; display filenames and file sizes; allow users to select files for downloading.
3. **File Upload and Download**: Send files directly between connected devices; download files from discovered peers; transfer files in chunks using TCP sockets; avoid unnecessary cloud storage or internet connectivity.
4. **Concurrent File Transfers**: Support multiple connected devices simultaneously; create separate child processes using fork() to handle individual client connections; allow multiple file transfers to occur concurrently.
5. **Transfer Monitoring**: Display transfer progress and percentage; display transferred data and transfer speed; maintain a record of completed and failed transfers.
6. **File Integrity Verification**: Generate SHA-256 checksums for transferred files; verify received files against their original checksums; reject incomplete or corrupted transfers.
7. **Connection and Process Management**: Detect disconnected clients and handle failed connections; reap completed child processes using waitpid(); handle process termination through Linux signals.

## Main Concepts to be used (9)

1. **Process Management**: fork() — Create separate child processes for handling individual client connections; waitpid() — Monitor and reap terminated child processes; getpid() and getppid() — Identify running processes; execve() — Optional demonstration of process replacement through a separate helper executable; not required for the main architecture.
2. **Process Synchronization**: POSIX semaphores (sem_open(), sem_wait(), sem_post()) to control the number of simultaneous upload operations; flock() to prevent conflicting file operations when multiple processes access shared resources.
3. **Inter-Process Communication (IPC)**: pipe() — Establish communication between the parent server process and its child processes; child processes send transfer status and completion notifications to the parent process through the pipe.
4. **Signal Handling**: sigaction() — Handle signals such as SIGCHLD, SIGINT, and SIGTERM; waitpid() — Reap terminated child processes; kill() — Optionally send termination signals to specific child processes.
5. **Network Communication**: TCP sockets for reliable file transfers; UDP sockets for automatic device discovery; socket(), bind(), listen(), accept(), connect(), send(), and recv() for network communication.
6. **File Management**: Linux file operations such as open(), read(), write(), lseek(), fstat(), fsync(), rename(), and close(); temporary files and atomic renaming to prevent incomplete uploads from appearing as completed files.
7. **Concurrency and Multiprocessing**: Multiple child processes operating independently; parent process continues accepting new client connections while existing transfers are being handled.
8. **I/O Multiplexing**: poll() to monitor multiple file descriptors, including network sockets and IPC pipes.
9. **File Integrity**: SHA-256 checksum generation and verification using the OpenSSL cryptographic library.

## Team Profile

- **Group Member 1**: Responsible for developing the networking components of LANShare (TCP client/server socket implementation, UDP broadcast-based device discovery, network communication protocol, device identification and connection establishment, communication testing between multiple computers).
- **Group Member 2**: Responsible for implementing operating system process-management functionality (process creation using fork(), concurrent client handling, parent and child process management, inter-process communication using pipes, process synchronization using semaphores and file locks, signal handling and child-process monitoring using waitpid()).
- **Group Member 3**: Responsible for implementing file-transfer functionality and the command-line interface (file uploads and downloads, shared-directory browsing, chunk-based file transfers, transfer progress monitoring, SHA-256 integrity verification, transfer history and activity logging, testing file-transfer reliability).

## Assumptions and Constraints

All participating computers must be connected to the same local Wi-Fi or LAN network; the application will initially support Linux-based operating systems; UDP broadcast traffic must be permitted by the local network for automatic device discovery; TCP communication must be permitted through the computers' firewall settings; each device must have LANShare running to participate in file sharing; file access will be restricted to designated shared and download directories; the application will initially provide a terminal-based interface; the application will not require cloud services or an internet connection for file transfers; file transfers will be handled using TCP connections and multiple processes; encryption, internet-based transfers, Bluetooth discovery, and cross-platform support are outside the initial project scope; advanced features will depend on available development time and project requirements.

## Project Deliverables Not Changeable

Software Project Proposal; Project progress; Project report; Team member's work, as per their contribution, you should have to be honest with your future.
