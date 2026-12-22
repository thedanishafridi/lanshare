#include "process.hpp"

#include <fcntl.h>
#include <semaphore.h>
#include <signal.h>
#include <sys/file.h>
#include <sys/prctl.h>
#include <sys/wait.h>
#include <unistd.h>

#include <cerrno>
#include <cstdio>

// ---- Signals ----

static int signalPipe[2] = {-1, -1};

static void onSignal(int number) {
    int saved = errno;
    char byte = number == SIGCHLD ? 'C' : 'Q';
    (void)!write(signalPipe[1], &byte, 1);
    errno = saved;
}

bool installSignals() {
    if (pipe2(signalPipe, O_CLOEXEC | O_NONBLOCK) < 0) return false;
    struct sigaction action {};
    action.sa_handler = onSignal;
    action.sa_flags = SA_RESTART;
    sigemptyset(&action.sa_mask);
    if (sigaction(SIGCHLD, &action, nullptr) < 0) return false;
    if (sigaction(SIGINT, &action, nullptr) < 0) return false;
    if (sigaction(SIGTERM, &action, nullptr) < 0) return false;
    // A write to a closed pipe or socket should fail, not kill the process.
    struct sigaction ignore {};
    ignore.sa_handler = SIG_IGN;
    return sigaction(SIGPIPE, &ignore, nullptr) == 0;
}

int signalFd() { return signalPipe[0]; }

Signals takeSignals() {
    Signals seen;
    char bytes[64];
    ssize_t got;
    while ((got = read(signalPipe[0], bytes, sizeof bytes)) > 0) {
        for (ssize_t i = 0; i < got; i++) (bytes[i] == 'C' ? seen.childEnded : seen.quit) = true;
    }
    return seen;
}

// ---- Pipes ----

void Channel::tell(const std::string& line) const {
    std::string text = line + "\n";
    const char* next = text.data();
    size_t left = text.size();
    while (left > 0) {
        ssize_t wrote = write(toParent, next, left);
        if (wrote < 0 && errno == EINTR) continue;
        if (wrote <= 0) return;  // the parent is gone, and this child is about to be stopped
        next += wrote;
        left -= static_cast<size_t>(wrote);
    }
}

// ---- fork() ----

static void resetSignals() {
    struct sigaction normal {};
    normal.sa_handler = SIG_DFL;
    sigaction(SIGCHLD, &normal, nullptr);
    sigaction(SIGINT, &normal, nullptr);
    sigaction(SIGTERM, &normal, nullptr);
    close(signalPipe[0]);
    close(signalPipe[1]);
}

bool forkChild(Child& child, const std::function<void()>& inChild,
               const std::function<int(const Channel&)>& work) {
    int up[2], down[2];
    if (pipe(up) < 0) return false;
    if (pipe(down) < 0) {
        close(up[0]);
        close(up[1]);
        return false;
    }

    // Signals wait until the child has its own handlers. Without this, a SIGTERM that reached
    // the child first would run the parent's handler and make the parent quit.
    sigset_t all, before;
    sigfillset(&all);
    sigprocmask(SIG_BLOCK, &all, &before);
    fflush(nullptr);  // or both processes would print whatever is still buffered
    pid_t parent = getpid();
    pid_t pid = fork();

    if (pid == 0) {
        resetSignals();
        prctl(PR_SET_PDEATHSIG, SIGTERM);  // stop when the parent dies, even from kill -9
        sigprocmask(SIG_SETMASK, &before, nullptr);
        if (getppid() != parent) _exit(1);
        close(up[0]);
        close(down[1]);
        inChild();
        Channel channel;
        channel.toParent = up[1];
        channel.fromParent = down[0];
        _exit(work(channel));
    }

    int saved = errno;
    sigprocmask(SIG_SETMASK, &before, nullptr);
    close(up[1]);
    close(down[0]);
    if (pid < 0) {
        close(up[0]);
        close(down[1]);
        errno = saved;
        return false;
    }
    fcntl(up[0], F_SETFL, O_NONBLOCK);
    child.pid = pid;
    child.fromChild = up[0];
    child.toChild = down[1];
    return true;
}

// ---- Semaphore ----

static sem_t* uploadSlots = SEM_FAILED;

bool openUploadSlots(int count) {
    std::string name = "/lanshare-" + std::to_string(getpid());
    uploadSlots = sem_open(name.c_str(), O_CREAT | O_EXCL, 0600, static_cast<unsigned>(count));
    if (uploadSlots == SEM_FAILED) return false;
    // Children get the open semaphore through fork(), so the name can go now. That way nothing
    // stays behind in /dev/shm if the program is killed.
    sem_unlink(name.c_str());
    return true;
}

bool tryTakeUploadSlot() { return sem_trywait(uploadSlots) == 0; }

void takeUploadSlot() {
    while (sem_wait(uploadSlots) < 0 && errno == EINTR) {
    }
}

void releaseUploadSlot() { sem_post(uploadSlots); }

int freeUploadSlots() {
    int value = 0;
    sem_getvalue(uploadSlots, &value);
    return value;
}

// ---- flock() ----

FileLock::FileLock(const std::string& path, bool wait) {
    fd_ = open(path.c_str(), O_RDWR | O_CREAT | O_CLOEXEC, 0644);
    if (fd_ < 0) return;
    int result;
    do {
        result = flock(fd_, LOCK_EX | (wait ? 0 : LOCK_NB));
    } while (result < 0 && errno == EINTR);
    if (result < 0) {
        close(fd_);
        fd_ = -1;
    }
}

FileLock::~FileLock() {
    if (fd_ < 0) return;
    flock(fd_, LOCK_UN);
    close(fd_);
}

void appendLine(const std::string& path, const std::string& line) {
    int fd = open(path.c_str(), O_WRONLY | O_CREAT | O_APPEND | O_CLOEXEC, 0644);
    if (fd < 0) return;
    if (flock(fd, LOCK_EX) == 0) {
        std::string text = line + "\n";
        (void)!write(fd, text.data(), text.size());
        flock(fd, LOCK_UN);
    }
    close(fd);
}
