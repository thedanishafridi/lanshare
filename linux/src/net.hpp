// TCP sockets: listening, connecting, and sending or receiving whole messages.
#pragma once

#include <cstddef>
#include <string>

int tcpListen(int port);  // returns the socket, or -1 with errno set
int tcpConnect(const std::string& ip, int port, int timeoutSeconds, std::string& error);

// Drops a connection that stays silent for this many seconds. 0 waits for ever.
void setTimeouts(int fd, int seconds);

bool sendAll(int fd, const void* data, size_t size);
bool sendLine(int fd, const std::string& line);

// Reads one line without its newline. Fails when it takes longer than timeoutSeconds in all
// (0 waits for ever), so a slow sender can't hold a child process open one byte at a time.
bool recvLine(int fd, std::string& line, int timeoutSeconds);
