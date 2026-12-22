#include "node.hpp"

#include <arpa/inet.h>
#include <fcntl.h>
#include <netinet/in.h>
#include <poll.h>
#include <signal.h>
#include <sys/socket.h>
#include <sys/wait.h>
#include <unistd.h>

#include <algorithm>
#include <cerrno>
#include <cstdio>
#include <cstring>

#include "net.hpp"
#include "transfer.hpp"

constexpr double kBeaconSeconds = 2;

bool Node::start(Config config, std::string& error) {
    int first = config.port ? config.port : kDefaultPort;
    int last = config.port ? config.port : kDefaultPort + 20;
    for (int port = first; port <= last && listener_ < 0; port++) {
        listener_ = tcpListen(port);
        config.port = port;
    }
    if (listener_ < 0) {
        error = "Can't listen on port " + std::to_string(first) + ": " + strerror(errno);
        return false;
    }
    config_ = config;
    if (!installSignals() || !openUploadSlots(kMaxUploads)) {
        error = std::string("Can't set up signals and the semaphore: ") + strerror(errno);
        return false;
    }
    std::string problem;
    if (!discovery_.start(config_, problem)) {
        say("Can't look for devices (" + problem + "). You can still add one by address.");
    }
    removeOldParts(config_);
    log("started on port " + std::to_string(config_.port));
    return true;
}

void Node::stop() {
    if (listener_ >= 0) close(listener_);
    listener_ = -1;
    discovery_.stop();
    for (auto& entry : jobs_) {
        if (!entry.second.finished) cancel(entry.first);
    }
    // The children have default signal handling, so SIGTERM ends them at once.
    for (auto& entry : jobs_) {
        Job& job = entry.second;
        if (job.finished) continue;
        int status = 0;
        while (waitpid(job.child.pid, &status, 0) < 0 && errno == EINTR) {
        }
        finish(job, status);
    }
    log("stopped");
}

// ---- The loop ----

void Node::run(int milliseconds, bool keyboard) {
    double end = secondsNow() + milliseconds / 1000.0;
    while (!quit_ && !(keyboard && lineTyped())) {
        double now = secondsNow();
        if (now >= nextBeacon_) {
            discovery_.broadcast();
            discovery_.expire();
            nextBeacon_ = now + kBeaconSeconds;
        }

        std::vector<pollfd> fds;
        fds.push_back({signalFd(), POLLIN, 0});
        fds.push_back({listener_, POLLIN, 0});
        fds.push_back({discovery_.fd(), POLLIN, 0});  // poll() skips it when it is -1
        fds.push_back({keyboard ? STDIN_FILENO : -1, POLLIN, 0});
        std::vector<int> ids;
        for (auto& entry : jobs_) {
            if (entry.second.child.fromChild < 0) continue;
            fds.push_back({entry.second.child.fromChild, POLLIN, 0});
            ids.push_back(entry.first);
        }

        double wake = std::min(end, nextBeacon_);
        int wait = std::max(0, static_cast<int>((wake - now) * 1000) + 1);
        int ready = poll(fds.data(), fds.size(), wait);
        if (ready < 0 && errno != EINTR) {
            quit_ = true;
            return;
        }
        if (ready > 0) {
            for (size_t i = 0; i < ids.size(); i++) {
                if (fds[i + 4].revents) readPipe(jobs_[ids[i]]);
            }
            if (fds[0].revents) {
                Signals seen = takeSignals();
                if (seen.quit) quit_ = true;
                if (seen.childEnded) reapChildren();
            }
            if (fds[1].revents) acceptClients();
            if (fds[2].revents) discovery_.receive();
            if (fds[3].revents) {
                char text[1024];
                ssize_t got = read(STDIN_FILENO, text, sizeof text);
                if (got > 0) typed_.append(text, static_cast<size_t>(got));
                if (got == 0 || (got < 0 && errno != EINTR)) quit_ = true;  // the terminal closed
            }
        }
        if (secondsNow() >= end) return;
    }
}

std::string Node::takeLine() {
    size_t end = typed_.find('\n');
    if (end == std::string::npos) return "";
    std::string line = typed_.substr(0, end);
    typed_.erase(0, end + 1);
    size_t first = line.find_first_not_of(" \t\r"), last = line.find_last_not_of(" \t\r");
    return first == std::string::npos ? "" : line.substr(first, last - first + 1);
}

bool Node::ask(const std::string& prompt, std::string& answer) {
    prompt_ = prompt;
    printf("%s", prompt.c_str());
    fflush(stdout);
    while (!quit_ && !lineTyped()) run(60000, true);
    prompt_.clear();
    if (!lineTyped()) return false;
    answer = takeLine();
    return true;
}

void Node::showProgress(const std::string& line) {
    if (!isatty(STDOUT_FILENO)) return;  // a file or a pipe can't replace a line
    if (!progress_.empty()) printf("\r%s\r", std::string(progress_.size(), ' ').c_str());
    printf("%s", line.c_str());
    fflush(stdout);
    progress_ = line;
}

void Node::say(const std::string& message) {
    if (!progress_.empty()) {
        std::string line = progress_;
        showProgress("");
        printf("%s\n", message.c_str());
        showProgress(line);
    } else if (prompt_.empty()) {
        printf("%s\n", message.c_str());
    } else {
        printf("\n%s\n%s", message.c_str(), prompt_.c_str());
    }
    fflush(stdout);
}

void Node::log(const std::string& text) {
    appendLine(config_.activity(), timeNow() + "  parent " + std::to_string(getpid()) + "  " + text);
}

// ---- Children ----

int Node::launch(Job job, const std::function<int(const Channel&)>& work, int connection) {
    auto closeParentFiles = [&] {
        if (listener_ >= 0) close(listener_);
        discovery_.stop();
        for (auto& entry : jobs_) {
            if (entry.second.child.fromChild >= 0) close(entry.second.child.fromChild);
            if (entry.second.child.toChild >= 0) close(entry.second.child.toChild);
        }
    };
    bool forked = forkChild(job.child, closeParentFiles, work);
    int problem = errno;
    if (connection >= 0) close(connection);  // the child has its own copy
    if (!forked) {
        say(std::string("Can't start another process: ") + strerror(problem));
        return 0;
    }
    job.id = nextId_++;
    job.started = secondsNow();
    log("fork() made child " + std::to_string(job.child.pid) + " for " + job.ip);
    int id = job.id;
    jobs_[id] = std::move(job);
    return id;
}

void Node::acceptClients() {
    while (true) {
        sockaddr_in from{};
        socklen_t size = sizeof from;
        int conn = accept4(listener_, reinterpret_cast<sockaddr*>(&from), &size, SOCK_CLOEXEC);
        if (conn < 0) return;
        char ip[INET_ADDRSTRLEN];
        inet_ntop(AF_INET, &from.sin_addr, ip, sizeof ip);

        int all = 0, same = 0;
        for (auto& entry : jobs_) {
            const Job& other = entry.second;
            if (other.kind != Job::Kind::Serving || other.finished) continue;
            all++;
            if (other.ip == ip) same++;
        }
        if (all >= kMaxClients || same >= kMaxClientsPerAddress) {
            std::string busy = "ERR " + encode("Too busy, try again soon") + "\n";
            (void)!send(conn, busy.data(), busy.size(), MSG_NOSIGNAL | MSG_DONTWAIT);
            close(conn);
            continue;
        }

        Job job;
        job.kind = Job::Kind::Serving;
        job.ip = ip;
        launch(job, [this, conn](const Channel& parent) { return serveClient(config_, conn, parent); }, conn);
    }
}

int Node::startList(const Peer& peer) {
    Job job;
    job.kind = Job::Kind::Listing;
    job.ip = peer.ip;
    job.port = peer.port;
    job.peer = peer.name;
    return launch(job, [this, peer](const Channel& parent) { return fetchList(config_, peer.ip, peer.port, parent); });
}

int Node::startDownload(const Peer& peer, const FileInfo& file) {
    Job job;
    job.kind = Job::Kind::Downloading;
    job.ip = peer.ip;
    job.port = peer.port;
    job.peer = peer.name;
    job.file = file.name;
    job.direction = 'R';
    job.total = file.size;
    job.state = "connecting";
    return launch(job, [this, peer, file](const Channel& parent) {
        return download(config_, peer.ip, peer.port, file.name, parent);
    });
}

int Node::startUpload(const Peer& peer, const std::string& path) {
    Job job;
    job.kind = Job::Kind::Uploading;
    job.ip = peer.ip;
    job.port = peer.port;
    job.peer = peer.name;
    job.file = path.substr(path.rfind('/') + 1);
    job.direction = 'S';
    job.state = "connecting";
    return launch(job, [this, peer, path](const Channel& parent) {
        return upload(config_, peer.ip, peer.port, path, parent);
    });
}

void Node::answerOffer(int id, bool yes) {
    Job* job = this->job(id);
    if (!job || !job->offer) return;
    char answer = yes ? 'y' : 'n';
    (void)!write(job->child.toChild, &answer, 1);
    job->offer = false;
}

void Node::cancel(int id) {
    Job* job = this->job(id);
    if (!job || job->finished) return;
    job->stopped = true;
    kill(job->child.pid, SIGTERM);
}

Job* Node::job(int id) {
    auto it = jobs_.find(id);
    return it == jobs_.end() ? nullptr : &it->second;
}

void Node::forget(int id) {
    Job* job = this->job(id);
    if (job && job->finished) jobs_.erase(id);
}

std::vector<Job*> Node::transfers() {
    std::vector<Job*> list;
    for (auto& entry : jobs_) {
        if (entry.second.isTransfer() && !entry.second.finished) list.push_back(&entry.second);
    }
    return list;
}

// ---- What children report ----

void Node::readPipe(Job& job) {
    char data[4096];
    while (job.child.fromChild >= 0) {
        ssize_t got = read(job.child.fromChild, data, sizeof data);
        if (got < 0 && errno == EINTR) continue;
        if (got < 0) return;  // empty for now
        if (got == 0) {
            close(job.child.fromChild);
            job.child.fromChild = -1;
            return;
        }
        job.pipeText.append(data, static_cast<size_t>(got));
        size_t end;
        while ((end = job.pipeText.find('\n')) != std::string::npos) {
            std::string line = job.pipeText.substr(0, end);
            job.pipeText.erase(0, end + 1);
            handleLine(job, line);
        }
    }
}

void Node::handleLine(Job& job, const std::string& line) {
    std::vector<std::string> words = splitWords(line);
    if (words.empty()) return;
    const std::string& what = words[0];
    std::string text;
    if (what == "START" && words.size() == 5) {
        job.direction = words[1][0];
        parseNumber(words[2], job.total);
        decode(words[3], job.peer);
        decode(words[4], text);
        job.file = cleanText(text, 240);
        job.state = "transferring";
        job.started = secondsNow();
    } else if (what == "SIZE" && words.size() == 2) {
        parseNumber(words[1], job.total);
    } else if (what == "PROGRESS" && words.size() == 2) {
        parseNumber(words[1], job.done);
    } else if (what == "ASKING") {
        job.state = "waiting for " + job.peer + " to accept";
    } else if (what == "WAITING") {
        job.state = "waiting for a free upload slot";
    } else if (what == "OFFER") {
        job.offer = true;
        job.state = "waiting for your answer";
        say("* " + job.peer + " (" + job.ip + ") wants to send " + job.file + ", " + formatSize(job.total) +
            ". Choose 5 to answer.");
    } else if (what == "ACCEPTED") {
        job.offer = false;
        job.state = "transferring";
        job.started = secondsNow();
    } else if (what == "SLOT" && words.size() == 2) {
        job.holdsSlot = words[1] == "1";
        if (job.holdsSlot) {
            job.state = "transferring";
            job.started = secondsNow();
            log("child " + std::to_string(job.child.pid) + " took an upload slot, " + std::to_string(freeUploadSlots()) + " free");
        }
    } else if (what == "NAME" && words.size() == 2 && decode(words[1], text)) {
        discovery_.learnName(job.ip, job.port, text);
    } else if (what == "ITEM" && words.size() == 3) {
        FileInfo item;
        if (parseNumber(words[1], item.size) && decode(words[2], item.name)) job.items.push_back(item);
    } else if ((what == "DONE" || what == "FAIL") && words.size() == 2) {
        job.ok = what == "DONE";
        decode(words[1], job.result);
        if (job.ok) job.done = job.total;
    }
}

void Node::reapChildren() {
    // One SIGCHLD can stand for several children, so keep asking until none is left.
    int status;
    pid_t pid;
    while ((pid = waitpid(-1, &status, WNOHANG)) > 0) {
        for (auto& entry : jobs_) {
            if (entry.second.child.pid == pid && !entry.second.finished) {
                finish(entry.second, status);
                break;
            }
        }
    }
    for (auto it = jobs_.begin(); it != jobs_.end();) {
        // The menu reads and forgets the jobs it started. Nobody waits for the others.
        bool done = it->second.finished && it->second.kind == Job::Kind::Serving;
        it = done ? jobs_.erase(it) : std::next(it);
    }
}

void Node::finish(Job& job, int status) {
    readPipe(job);  // the last lines may still be in the pipe
    if (job.child.fromChild >= 0) close(job.child.fromChild);
    if (job.child.toChild >= 0) close(job.child.toChild);
    job.child.fromChild = job.child.toChild = -1;
    job.finished = true;
    job.offer = false;

    std::string how = WIFSIGNALED(status) ? "was ended by signal " + std::to_string(WTERMSIG(status))
                                          : "exited with code " + std::to_string(WEXITSTATUS(status));
    log("waitpid() reaped child " + std::to_string(job.child.pid) + ", which " + how);
    unlink(partPath(config_, job.child.pid).c_str());
    if (job.holdsSlot) {  // killed in the middle of an upload
        releaseUploadSlot();
        job.holdsSlot = false;
    }
    if (WIFSIGNALED(status) && !job.ok) {
        job.result = job.stopped ? "Stopped" : "The transfer process ended unexpectedly";
    }
    if (!job.isTransfer()) return;

    std::string line = timeNow() + "  " + (job.ok ? "completed" : "failed   ") + "  " +
                       (job.direction == 'S' ? "sent to      " : "received from") + "  " + job.peer + "  " +
                       (job.ok && job.direction == 'R' ? job.result : job.file) + "  " + formatSize(job.total);
    if (!job.ok) line += "  (" + job.result + ")";
    appendLine(config_.history(), line);

    if (job.kind == Job::Kind::Serving && !quit_) {
        if (job.ok && job.direction == 'R') {
            say("* Received " + job.result + " from " + job.peer + ". The checksum matches.");
        } else if (job.ok) {
            say("* " + job.peer + " downloaded " + job.file + ".");
        } else {
            say("* " + job.file + (job.direction == 'R' ? " from " : " to ") + job.peer + " failed: " + job.result + ".");
        }
    }
}
