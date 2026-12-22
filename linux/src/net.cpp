#include "net.hpp"

#include <arpa/inet.h>
#include <fcntl.h>
#include <netinet/in.h>
#include <poll.h>
#include <sys/socket.h>
#include <unistd.h>

#include <cerrno>
#include <cstring>

#include "common.hpp"

int tcpListen(int port) {
    int fd = socket(AF_INET, SOCK_STREAM | SOCK_CLOEXEC | SOCK_NONBLOCK, 0);
    if (fd < 0) return -1;
    int on = 1;
    setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &on, sizeof on);
    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_addr.s_addr = htonl(INADDR_ANY);
    addr.sin_port = htons(static_cast<uint16_t>(port));
    if (bind(fd, reinterpret_cast<sockaddr*>(&addr), sizeof addr) < 0 || listen(fd, 16) < 0) {
        int saved = errno;
        close(fd);
        errno = saved;
        return -1;
    }
    return fd;
}

int tcpConnect(const std::string& ip, int port, int timeoutSeconds, std::string& error) {
    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_port = htons(static_cast<uint16_t>(port));
    if (inet_pton(AF_INET, ip.c_str(), &addr.sin_addr) != 1) {
        error = "Not a valid address";
        return -1;
    }
    int fd = socket(AF_INET, SOCK_STREAM | SOCK_CLOEXEC | SOCK_NONBLOCK, 0);
    if (fd < 0) {
        error = strerror(errno);
        return -1;
    }
    int problem = 0;
    if (connect(fd, reinterpret_cast<sockaddr*>(&addr), sizeof addr) < 0) {
        problem = errno;
        if (problem == EINPROGRESS) {
            pollfd waiter{fd, POLLOUT, 0};
            if (poll(&waiter, 1, timeoutSeconds * 1000) == 1) {
                socklen_t size = sizeof problem;
                getsockopt(fd, SOL_SOCKET, SO_ERROR, &problem, &size);
            } else {
                problem = ETIMEDOUT;
            }
        }
    }
    if (problem != 0) {
        error = std::string("Can't connect: ") + strerror(problem);
        close(fd);
        return -1;
    }
    fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) & ~O_NONBLOCK);
    setTimeouts(fd, kStallSeconds);
    return fd;
}

void setTimeouts(int fd, int seconds) {
    timeval limit{seconds, 0};
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &limit, sizeof limit);
    setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &limit, sizeof limit);
    int on = 1;  // notices a computer that vanished, even with no time limit
    setsockopt(fd, SOL_SOCKET, SO_KEEPALIVE, &on, sizeof on);
}

bool sendAll(int fd, const void* data, size_t size) {
    const char* next = static_cast<const char*>(data);
    while (size > 0) {
        ssize_t sent = send(fd, next, size, MSG_NOSIGNAL);
        if (sent < 0 && errno == EINTR) continue;
        if (sent <= 0) return false;
        next += sent;
        size -= static_cast<size_t>(sent);
    }
    return true;
}

bool sendLine(int fd, const std::string& line) {
    std::string text = line + "\n";
    return sendAll(fd, text.data(), text.size());
}

bool recvLine(int fd, std::string& line, int timeoutSeconds) {
    line.clear();
    double deadline = secondsNow() + timeoutSeconds;
    // One byte at a time, because the bytes after the newline may be file contents.
    while (line.size() < 2048) {
        int wait = -1;
        if (timeoutSeconds > 0) {
            wait = static_cast<int>((deadline - secondsNow()) * 1000);
            if (wait <= 0) return false;
        }
        pollfd waiter{fd, POLLIN, 0};
        int ready = poll(&waiter, 1, wait);
        if (ready < 0 && errno == EINTR) continue;
        if (ready <= 0) return false;
        char c;
        ssize_t got = recv(fd, &c, 1, 0);
        if (got < 0 && errno == EINTR) continue;
        if (got <= 0) return false;
        if (c == '\n') return true;
        line += c;
    }
    return false;
}
