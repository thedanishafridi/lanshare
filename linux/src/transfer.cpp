#include "transfer.hpp"

#include <dirent.h>
#include <fcntl.h>
#include <openssl/evp.h>
#include <poll.h>
#include <sys/file.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/statvfs.h>
#include <unistd.h>

#include <algorithm>
#include <cerrno>
#include <cstdio>
#include <cstring>

#include "net.hpp"

constexpr int kConnectSeconds = 5;
constexpr int kReplySeconds = 10;
constexpr int kSaveSeconds = 120;                     // the receiver may need a while to finish writing
constexpr uint64_t kSyncEvery = 32ull * 1024 * 1024;  // bytes between writes to the real disk
static const char* kPartPrefix = ".part-";

// ---- SHA-256, through OpenSSL ----

class Sha256 {
public:
    Sha256() : context_(EVP_MD_CTX_new()) { EVP_DigestInit_ex(context_, EVP_sha256(), nullptr); }
    ~Sha256() { EVP_MD_CTX_free(context_); }
    Sha256(const Sha256&) = delete;
    Sha256& operator=(const Sha256&) = delete;
    void add(const void* data, size_t size) { EVP_DigestUpdate(context_, data, size); }
    std::string finish() {
        unsigned char bytes[EVP_MAX_MD_SIZE];
        unsigned size = 0;
        EVP_DigestFinal_ex(context_, bytes, &size);
        std::string text;
        char pair[3];
        for (unsigned i = 0; i < size; i++) {
            snprintf(pair, sizeof pair, "%02x", bytes[i]);
            text += pair;
        }
        return text;
    }

private:
    EVP_MD_CTX* context_;
};

// ---- Folders ----

std::vector<FileInfo> listFolder(const std::string& path) {
    std::vector<FileInfo> files;
    DIR* dir = opendir(path.c_str());
    if (!dir) return files;
    while (dirent* entry = readdir(dir)) {
        struct stat info;
        std::string name = entry->d_name;
        if (!validFileName(name)) continue;
        // Links are skipped, so a link in shared/ can't give away a file outside it.
        if (fstatat(dirfd(dir), entry->d_name, &info, AT_SYMLINK_NOFOLLOW) < 0) continue;
        if (S_ISREG(info.st_mode)) files.push_back({name, static_cast<uint64_t>(info.st_size)});
    }
    closedir(dir);
    std::sort(files.begin(), files.end(), [](const FileInfo& a, const FileInfo& b) { return a.name < b.name; });
    return files;
}

std::string partPath(const Config& config, pid_t pid) {
    return config.downloads() + "/" + kPartPrefix + std::to_string(pid);
}

void removeOldParts(const Config& config) {
    DIR* dir = opendir(config.downloads().c_str());
    if (!dir) return;
    while (dirent* entry = readdir(dir)) {
        if (strncmp(entry->d_name, kPartPrefix, strlen(kPartPrefix)) == 0) unlinkat(dirfd(dir), entry->d_name, 0);
    }
    closedir(dir);
}

// "report.pdf" becomes "report (2).pdf" when the first name is taken.
static std::string freeName(const std::string& folder, const std::string& name) {
    size_t dot = name.rfind('.');
    if (dot == std::string::npos || dot == 0) dot = name.size();
    std::string candidate = name;
    struct stat info;
    for (int i = 2; lstat((folder + "/" + candidate).c_str(), &info) == 0; i++) {
        candidate = name.substr(0, dot) + " (" + std::to_string(i) + ")" + name.substr(dot);
    }
    return candidate;
}

// ---- Reporting ----

static int fail(const Channel& parent, const std::string& reason) {
    parent.tell("FAIL " + encode(reason));
    return 1;
}

// Tells the other device as well.
static int refuse(int conn, const Channel& parent, const std::string& reason) {
    sendLine(conn, "ERR " + encode(reason));
    return fail(parent, reason);
}

static void start(const Channel& parent, char direction, uint64_t size, const std::string& peer, const std::string& file) {
    parent.tell(std::string("START ") + direction + " " + std::to_string(size) + " " + encode(peer) + " " + encode(file));
}

// Sends at most five progress lines a second, so fast transfers don't flood the pipe.
class Progress {
public:
    explicit Progress(const Channel& parent) : parent_(parent) {}
    void update(uint64_t bytes) {
        double now = secondsNow();
        if (now - last_ < 0.2) return;
        last_ = now;
        parent_.tell("PROGRESS " + std::to_string(bytes));
    }

private:
    const Channel& parent_;
    double last_ = 0;
};

// Reads the other device's answer. An ERR line or a dropped connection becomes the error.
static bool readReply(int conn, int timeoutSeconds, std::vector<std::string>& words, std::string& error) {
    std::string line;
    if (!recvLine(conn, line, timeoutSeconds)) {
        error = "The other device stopped answering";
        return false;
    }
    words = splitWords(line);
    if (words.empty()) {
        error = "The other device sent something unexpected";
        return false;
    }
    if (words[0] == "ERR") {
        std::string reason;
        error = words.size() == 2 && decode(words[1], reason) ? cleanText(reason, 200) : "The other device refused";
        return false;
    }
    return true;
}

// ---- The bytes themselves ----

// Holds one of the upload slots. The parent hears about it too: if this child is killed, the
// parent gives the slot back.
class UploadSlot {
public:
    explicit UploadSlot(const Channel& parent, int waitingConn) : parent_(parent) {
        if (!tryTakeUploadSlot()) {
            parent.tell("WAITING");
            sendLine(waitingConn, "WAIT");
            takeUploadSlot();
        }
        parent_.tell("SLOT 1");
    }
    ~UploadSlot() {
        parent_.tell("SLOT 0");
        releaseUploadSlot();
    }
    UploadSlot(const UploadSlot&) = delete;
    UploadSlot& operator=(const UploadSlot&) = delete;

private:
    const Channel& parent_;
};

// Opens a regular file for sending. A link is refused when noLinks is set.
static int openForSending(const std::string& path, bool noLinks, uint64_t& size) {
    int fd = open(path.c_str(), O_RDONLY | O_CLOEXEC | O_NONBLOCK | (noLinks ? O_NOFOLLOW : 0));
    if (fd < 0) return -1;
    struct stat info;
    if (fstat(fd, &info) < 0 || !S_ISREG(info.st_mode)) {
        close(fd);
        return -1;
    }
    size = static_cast<uint64_t>(info.st_size);
    return fd;
}

static bool sendBody(int conn, int fd, uint64_t size, const Channel& parent, std::string& error) {
    std::vector<char> buffer(kChunkSize);
    Sha256 sha;
    Progress progress(parent);
    uint64_t done = 0;
    while (done < size) {
        size_t want = static_cast<size_t>(std::min<uint64_t>(buffer.size(), size - done));
        ssize_t got = read(fd, buffer.data(), want);
        if (got < 0 && errno == EINTR) continue;
        if (got <= 0) {
            error = "The file changed while it was being sent";
            return false;
        }
        if (!sendAll(conn, buffer.data(), static_cast<size_t>(got))) {
            error = "The connection was lost";
            return false;
        }
        sha.add(buffer.data(), static_cast<size_t>(got));
        done += static_cast<uint64_t>(got);
        progress.update(done);
    }
    parent.tell("PROGRESS " + std::to_string(done));
    if (!sendLine(conn, sha.finish())) {
        error = "The connection was lost";
        return false;
    }
    return true;
}

static bool writeAll(int fd, const char* data, size_t size) {
    while (size > 0) {
        ssize_t wrote = write(fd, data, size);
        if (wrote < 0 && errno == EINTR) continue;
        if (wrote <= 0) return false;
        data += wrote;
        size -= static_cast<size_t>(wrote);
    }
    return true;
}

static bool enoughSpace(const Config& config, uint64_t size) {
    struct statvfs disk;
    if (statvfs(config.downloads().c_str(), &disk) < 0) return true;
    return size < static_cast<uint64_t>(disk.f_bavail) * disk.f_frsize;
}

// Receives into a temporary file, and gives it its real name only when the checksum matches.
static bool receiveBody(const Config& config, int conn, const std::string& name, uint64_t size,
                        const Channel& parent, std::string& saved, std::string& error) {
    std::string part = partPath(config, getpid());
    int fd = open(part.c_str(), O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0644);
    if (fd < 0) {
        error = std::string("Can't write to the downloads folder: ") + strerror(errno);
        return false;
    }
    auto giveUp = [&](const std::string& reason) {
        close(fd);
        unlink(part.c_str());
        error = reason;
        return false;
    };

    std::vector<char> buffer(kChunkSize);
    Sha256 sha;
    Progress progress(parent);
    uint64_t done = 0, synced = 0;
    while (done < size) {
        size_t want = static_cast<size_t>(std::min<uint64_t>(buffer.size(), size - done));
        ssize_t got = recv(conn, buffer.data(), want, 0);
        if (got < 0 && errno == EINTR) continue;
        if (got <= 0) return giveUp("The connection was lost");
        if (!writeAll(fd, buffer.data(), static_cast<size_t>(got))) {
            return giveUp(std::string("Can't write the file: ") + strerror(errno));
        }
        sha.add(buffer.data(), static_cast<size_t>(got));
        done += static_cast<uint64_t>(got);
        progress.update(done);
        // Without this, memory fills with gigabytes that all have to reach the disk at the end,
        // which can take longer than the sender waits.
        if (done - synced >= kSyncEvery) {
            if (fdatasync(fd) < 0) return giveUp(std::string("Can't write the file: ") + strerror(errno));
            synced = done;
        }
    }
    parent.tell("PROGRESS " + std::to_string(done));

    std::string expected;
    if (!recvLine(conn, expected, kStallSeconds)) return giveUp("The connection was lost");
    if (expected != sha.finish()) return giveUp("The checksum didn't match, so the file was thrown away");
    if (fsync(fd) < 0) return giveUp(std::string("Can't write the file: ") + strerror(errno));
    close(fd);

    // Two children can finish files with the same name at once. The lock lets one of them pick
    // a free name and take it before the other looks.
    FileLock lock(config.downloads() + "/.lock", true);
    saved = freeName(config.downloads(), name);
    if (rename(part.c_str(), (config.downloads() + "/" + saved).c_str()) < 0) {
        error = std::string("Can't save the file: ") + strerror(errno);
        unlink(part.c_str());
        return false;
    }
    int folder = open(config.downloads().c_str(), O_RDONLY | O_DIRECTORY | O_CLOEXEC);
    if (folder >= 0) {
        fsync(folder);  // makes the new name survive a power cut as well
        close(folder);
    }
    return true;
}

// ---- Serving another device ----

static int serveList(const Config& config, int conn, const Channel& parent) {
    std::vector<FileInfo> files = listFolder(config.shared());
    std::string reply = "OK " + std::to_string(files.size()) + " " + encode(config.name) + "\n";
    for (const FileInfo& file : files) reply += std::to_string(file.size) + " " + encode(file.name) + "\n";
    if (!sendAll(conn, reply.data(), reply.size())) return fail(parent, "The connection was lost");
    parent.tell("DONE %");
    return 0;
}

static int serveGet(const Config& config, int conn, const std::string& peer, const std::string& file, const Channel& parent) {
    uint64_t size = 0;
    int fd = validFileName(file) ? openForSending(config.shared() + "/" + file, true, size) : -1;
    if (fd < 0) return refuse(conn, parent, "That file isn't shared");
    start(parent, 'S', size, peer, file);

    UploadSlot slot(parent, conn);
    std::string error;
    std::vector<std::string> reply;
    bool ok = sendLine(conn, "OK " + std::to_string(size)) && sendBody(conn, fd, size, parent, error) &&
              readReply(conn, kSaveSeconds, reply, error);
    close(fd);
    if (!ok) return fail(parent, error.empty() ? "The connection was lost" : error);
    parent.tell("DONE " + encode(file));
    return 0;
}

// Waits for the user's answer, and notices when the sender gives up first.
static bool waitForAnswer(int conn, const Channel& parent, std::string& error) {
    pollfd waiters[2] = {{parent.fromParent, POLLIN, 0}, {conn, POLLIN, 0}};
    double deadline = secondsNow() + kOfferSeconds;
    while (true) {
        int left = static_cast<int>((deadline - secondsNow()) * 1000);
        if (left <= 0) {
            error = "Nobody answered";
            return false;
        }
        int ready = poll(waiters, 2, left);
        if (ready < 0 && errno == EINTR) continue;
        if (waiters[0].revents) {
            char answer = 'n';
            if (read(parent.fromParent, &answer, 1) == 1 && answer == 'y') return true;
            error = "Declined";
            return false;
        }
        if (waiters[1].revents) {  // nothing should arrive before the OK, so this is a hang-up
            error = "The sender cancelled";
            return false;
        }
    }
}

static int servePut(const Config& config, int conn, const std::string& peer, const std::string& file, uint64_t size,
                    const Channel& parent) {
    if (!validFileName(file)) return refuse(conn, parent, "That file name isn't allowed");
    start(parent, 'R', size, peer, file);
    if (!enoughSpace(config, size)) return refuse(conn, parent, "Not enough disk space");

    std::string error, saved;
    parent.tell("OFFER");
    if (!waitForAnswer(conn, parent, error)) return refuse(conn, parent, error);
    parent.tell("ACCEPTED");
    if (!sendLine(conn, "OK")) return fail(parent, "The connection was lost");
    std::vector<std::string> words;
    if (!readReply(conn, kReplySeconds, words, error)) return fail(parent, error);
    if (words[0] == "WAIT") {  // the sender already runs as many uploads as it allows
        parent.tell("WAITING");
        if (!readReply(conn, 0, words, error)) return fail(parent, error);
        parent.tell("ACCEPTED");
    }
    if (words[0] != "GO") return refuse(conn, parent, "The request wasn't understood");
    if (!receiveBody(config, conn, file, size, parent, saved, error)) return refuse(conn, parent, error);
    sendLine(conn, "DONE");
    parent.tell("DONE " + encode(saved));
    return 0;
}

int serveClient(const Config& config, int conn, const Channel& parent) {
    fcntl(conn, F_SETFL, fcntl(conn, F_GETFL) & ~O_NONBLOCK);
    setTimeouts(conn, kStallSeconds);
    std::string line, peer, file;
    uint64_t size = 0;
    if (!recvLine(conn, line, kReplySeconds)) return fail(parent, "No request arrived");
    std::vector<std::string> words = splitWords(line);
    if (words.size() >= 2 && decode(words[1], peer)) {
        peer = cleanText(peer, 32);
        if (words[0] == "LIST" && words.size() == 2) return serveList(config, conn, parent);
        if (words[0] == "GET" && words.size() == 3 && decode(words[2], file)) {
            return serveGet(config, conn, peer, file, parent);
        }
        if (words[0] == "PUT" && words.size() == 4 && parseNumber(words[2], size) && decode(words[3], file)) {
            return servePut(config, conn, peer, file, size, parent);
        }
    }
    return refuse(conn, parent, "The request wasn't understood");
}

// ---- What the user starts ----

int fetchList(const Config& config, const std::string& ip, int port, const Channel& parent) {
    std::string error, line, name;
    std::vector<std::string> words;
    int conn = tcpConnect(ip, port, kConnectSeconds, error);
    if (conn < 0) return fail(parent, error);
    sendLine(conn, "LIST " + encode(config.name));
    if (!readReply(conn, kReplySeconds, words, error)) return fail(parent, error);
    uint64_t count = 0;
    if (words.size() != 3 || words[0] != "OK" || !parseNumber(words[1], count) || !decode(words[2], name)) {
        return fail(parent, "The other device sent something unexpected");
    }
    parent.tell("NAME " + encode(name));
    for (uint64_t i = 0; i < count && i < 10000; i++) {
        if (!recvLine(conn, line, kReplySeconds)) return fail(parent, "The connection was lost");
        words = splitWords(line);
        uint64_t size;
        std::string file;
        if (words.size() != 2 || !parseNumber(words[0], size) || !decode(words[1], file) || !validFileName(file)) continue;
        parent.tell("ITEM " + words[0] + " " + words[1]);
    }
    parent.tell("DONE %");
    return 0;
}

int download(const Config& config, const std::string& ip, int port, const std::string& file, const Channel& parent) {
    std::string error, saved;
    std::vector<std::string> words;
    uint64_t size = 0;
    int conn = tcpConnect(ip, port, kConnectSeconds, error);
    if (conn < 0) return fail(parent, error);
    sendLine(conn, "GET " + encode(config.name) + " " + encode(file));
    if (!readReply(conn, kReplySeconds, words, error)) return fail(parent, error);
    if (words[0] == "WAIT") {  // the other device already runs as many uploads as it allows
        parent.tell("WAITING");
        if (!readReply(conn, 0, words, error)) return fail(parent, error);
    }
    if (words.size() != 2 || words[0] != "OK" || !parseNumber(words[1], size)) {
        return fail(parent, "The other device sent something unexpected");
    }
    parent.tell("ACCEPTED");
    parent.tell("SIZE " + std::to_string(size));
    if (!enoughSpace(config, size)) return refuse(conn, parent, "Not enough disk space");
    if (!receiveBody(config, conn, file, size, parent, saved, error)) return refuse(conn, parent, error);
    sendLine(conn, "DONE");
    parent.tell("DONE " + encode(saved));
    return 0;
}

int upload(const Config& config, const std::string& ip, int port, const std::string& path, const Channel& parent) {
    std::string error;
    std::string file = path.substr(path.rfind('/') + 1);
    std::vector<std::string> words;
    uint64_t size = 0;
    int fd = openForSending(path, false, size);
    if (fd < 0) return fail(parent, "Can't open that file");
    parent.tell("SIZE " + std::to_string(size));
    int conn = tcpConnect(ip, port, kConnectSeconds, error);
    if (conn < 0) return fail(parent, error);
    sendLine(conn, "PUT " + encode(config.name) + " " + std::to_string(size) + " " + encode(file));
    parent.tell("ASKING");
    if (!readReply(conn, kOfferSeconds + kReplySeconds, words, error)) return fail(parent, error);

    // The slot is taken only after a yes, so an unanswered question doesn't use one up.
    parent.tell("ACCEPTED");
    UploadSlot slot(parent, conn);
    if (!sendLine(conn, "GO")) return fail(parent, "The connection was lost");
    if (!sendBody(conn, fd, size, parent, error)) return fail(parent, error);
    if (!readReply(conn, kSaveSeconds, words, error)) return fail(parent, error);
    parent.tell("DONE " + encode(file));
    return 0;
}
