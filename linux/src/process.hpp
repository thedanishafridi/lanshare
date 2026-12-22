// The operating system part: fork(), pipe(), waitpid(), signals, the POSIX semaphore and flock().
#pragma once

#include <sys/types.h>

#include <functional>
#include <string>

// ---- Signals ----
// The handler only writes a byte to a pipe. The main loop reads that pipe with poll(), so the
// real work happens outside the handler, where every function is safe to call.
bool installSignals();
int signalFd();
struct Signals {
    bool childEnded = false;  // SIGCHLD
    bool quit = false;        // SIGINT or SIGTERM
};
Signals takeSignals();

// ---- Pipes ----
// A child reports to its parent in text lines, for example "PROGRESS 65536".
struct Channel {
    int toParent = -1;
    int fromParent = -1;  // carries only the yes or no for an incoming file
    void tell(const std::string& line) const;
};

// ---- fork() ----
struct Child {
    pid_t pid = -1;
    int fromChild = -1;  // read end, non-blocking
    int toChild = -1;    // write end
};
// Runs work in a new process and returns its pipes to the parent. The child never returns.
// inChild runs first in the child, to close what belongs to the parent.
bool forkChild(Child& child, const std::function<void()>& inChild,
               const std::function<int(const Channel&)>& work);

// ---- Semaphore: at most kMaxUploads uploads at once, across all child processes ----
bool openUploadSlots(int count);
bool tryTakeUploadSlot();
void takeUploadSlot();  // waits for a free one
void releaseUploadSlot();
int freeUploadSlots();

// ---- flock() ----
// Holds an exclusive lock on a file until it goes out of scope.
class FileLock {
public:
    FileLock(const std::string& path, bool wait);
    ~FileLock();
    FileLock(const FileLock&) = delete;
    FileLock& operator=(const FileLock&) = delete;
    bool held() const { return fd_ >= 0; }

private:
    int fd_ = -1;
};

// Adds one line to a log that several processes write to.
void appendLine(const std::string& path, const std::string& line);
