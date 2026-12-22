// The terminal menu.
#include <arpa/inet.h>
#include <fcntl.h>
#include <getopt.h>
#include <sys/stat.h>
#include <unistd.h>

#include <algorithm>
#include <cerrno>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <random>

#include "node.hpp"
#include "transfer.hpp"

static const char* kUsage =
    "Usage: ./lanshare [options]\n"
    "  --name NAME            the name other devices see (default: this computer's name)\n"
    "  --dir FOLDER           where shared/ and downloads/ live (default: ~/LANShare)\n"
    "  --port N               TCP port (default: the first free one from 9090)\n"
    "  --discovery-port N     UDP port, the same on every device (default: 9998)\n"
    "  --help                 show this\n";

// ---- Choosing from a list ----

// Returns the chosen index, or -1 for "back".
static int choose(Node& node, const std::string& prompt, size_t count) {
    std::string answer;
    while (node.ask(prompt, answer)) {
        uint64_t number;
        if (answer.empty() || answer == "0") return -1;
        if (parseNumber(answer, number) && number <= count) return static_cast<int>(number) - 1;
        printf("Type a number from 1 to %zu, or 0 to go back.\n", count);
    }
    return -1;
}

static std::vector<Peer> printDevices(Node& node) {
    std::vector<Peer> peers;
    for (const auto& entry : node.discovery().peers()) peers.push_back(entry.second);
    std::sort(peers.begin(), peers.end(), [](const Peer& a, const Peer& b) {
        return a.name != b.name ? a.name < b.name : a.ip + std::to_string(a.port) < b.ip + std::to_string(b.port);
    });
    if (peers.empty()) {
        printf("\nNo devices yet. Start LANShare on another computer on this network,\n"
               "or choose 8 to add one by its address.\n");
        return peers;
    }
    printf("\nDevices nearby\n");
    for (size_t i = 0; i < peers.size(); i++) {
        printf("  %zu  %s  (%s:%d)\n", i + 1, peers[i].name.c_str(), peers[i].ip.c_str(), peers[i].port);
    }
    return peers;
}

static bool chooseDevice(Node& node, Peer& peer) {
    std::vector<Peer> peers = printDevices(node);
    if (peers.empty()) return false;
    int index = choose(node, "Device number (0 to go back): ", peers.size());
    if (index < 0) return false;
    peer = peers[index];
    return true;
}

// ---- Progress ----

static std::string describe(const Job& job) {
    std::string text = job.file + (job.direction == 'S' ? " to " : " from ") + job.peer + "  ";
    if (job.state != "transferring") return text + job.state;
    if (job.total > 0 && job.done >= job.total) return text + "100%  saving and checking";
    double seconds = std::max(0.001, secondsNow() - job.started);
    int percent = job.total == 0 ? 100 : static_cast<int>(100.0 * job.done / job.total);
    return text + std::to_string(percent) + "%  " + formatSize(job.done) + " of " + formatSize(job.total) + "  " +
           formatSize(static_cast<uint64_t>(job.done / seconds)) + "/s";
}

static void printResult(const Job& job) {
    if (!job.ok) {
        printf("%s failed: %s.\n", job.file.c_str(), job.result.c_str());
    } else if (job.direction == 'R') {
        printf("Saved as downloads/%s. The checksum matches.\n", job.result.c_str());
    } else {
        printf("Sent %s. %s checked it and it matches.\n", job.file.c_str(), job.peer.c_str());
    }
}

// Shows one transfer until it ends. Enter goes back to the menu and leaves it running.
static void watch(Node& node, int id) {
    if (id == 0) return;
    printf("Press Enter to go back to the menu. The transfer keeps running.\n");
    while (!node.quitting()) {
        node.run(250, true);
        Job* job = node.job(id);
        if (!job || job->finished) break;
        if (node.lineTyped()) {
            node.takeLine();
            node.showProgress("");
            return;
        }
        node.showProgress(describe(*job));
    }
    node.showProgress("");
    if (Job* job = node.job(id)) {
        if (job->finished) printResult(*job);
        node.forget(id);
    }
}

// Results of transfers that ended while the user was doing something else.
static void printFinished(Node& node, const std::vector<int>& started) {
    for (int id : started) {
        Job* job = node.job(id);
        if (job && job->finished) {
            printf("\n");
            printResult(*job);
            node.forget(id);
        }
    }
}

// ---- Menu choices ----

static void browse(Node& node, std::vector<int>& started) {
    Peer peer;
    if (!chooseDevice(node, peer)) return;
    int id = node.startList(peer);
    if (id == 0) return;
    while (!node.quitting() && !node.job(id)->finished) node.run(100, false);
    if (node.quitting()) return;
    Job list = *node.job(id);
    node.forget(id);
    if (!list.ok) {
        printf("%s: %s.\n", peer.name.c_str(), list.result.c_str());
        return;
    }
    if (list.items.empty()) {
        printf("%s isn't sharing any files.\n", peer.name.c_str());
        return;
    }
    printf("\nFiles on %s\n", peer.name.c_str());
    for (size_t i = 0; i < list.items.size(); i++) {
        printf("  %zu  %s  (%s)\n", i + 1, list.items[i].name.c_str(), formatSize(list.items[i].size).c_str());
    }
    int index = choose(node, "File to download (0 to go back): ", list.items.size());
    if (index < 0) return;
    int transfer = node.startDownload(peer, list.items[index]);
    if (transfer) started.push_back(transfer);
    watch(node, transfer);
}

static void sendFile(Node& node, std::vector<int>& started) {
    Peer peer;
    if (!chooseDevice(node, peer)) return;
    std::string path;
    if (!node.ask("File to send, with its path (Enter to go back): ", path) || path.empty()) return;
    // Dragging a file into the terminal puts quotes around its path.
    if (path.size() > 1 && (path[0] == '\'' || path[0] == '"') && path.back() == path[0]) {
        path = path.substr(1, path.size() - 2);
    }
    const char* home = getenv("HOME");
    if (home && path.compare(0, 2, "~/") == 0) path = home + path.substr(1);
    struct stat info;
    if (stat(path.c_str(), &info) < 0) {
        printf("Can't open %s: %s.\n", path.c_str(), strerror(errno));
        return;
    }
    if (!S_ISREG(info.st_mode)) {
        printf("%s isn't a file. To send a folder, zip it first.\n", path.c_str());
        return;
    }
    int transfer = node.startUpload(peer, path);
    if (transfer) started.push_back(transfer);
    watch(node, transfer);
}

static void myFiles(Node& node) {
    std::vector<FileInfo> files = listFolder(node.config().shared());
    printf("\nEveryone on this network can download what is in\n  %s\n", node.config().shared().c_str());
    if (files.empty()) printf("It's empty. Copy files there to share them.\n");
    for (const FileInfo& file : files) printf("  %s  (%s)\n", file.name.c_str(), formatSize(file.size).c_str());
}

static void answerOffers(Node& node) {
    std::vector<int> ids;
    for (Job* job : node.transfers()) {
        if (!job->offer) continue;
        if (ids.empty()) printf("\nFiles waiting for your answer\n");
        ids.push_back(job->id);
        printf("  %zu  %s (%s) from %s, %s\n", ids.size(), job->file.c_str(), formatSize(job->total).c_str(),
               job->peer.c_str(), job->ip.c_str());
    }
    if (ids.empty()) {
        printf("\nNobody is asking to send you a file.\n");
        return;
    }
    int index = ids.size() == 1 ? 0 : choose(node, "File number (0 to go back): ", ids.size());
    if (index < 0) return;
    std::string answer;
    if (!node.ask("Accept it? (y/n): ", answer) || answer.empty()) return;
    Job* job = node.job(ids[index]);
    if (!job || !job->offer) {
        printf("Too late, the sender is gone.\n");
        return;
    }
    bool yes = answer[0] == 'y' || answer[0] == 'Y';
    node.answerOffer(ids[index], yes);
    printf(yes ? "Receiving it now. Choose 6 to follow it.\n" : "Declined.\n");
}

static void showTransfers(Node& node) {
    std::vector<Job*> list = node.transfers();
    if (list.empty()) {
        printf("\nNothing is being transferred.\n");
        return;
    }
    printf("\nTransfers running now (parent process %d)\n", getpid());
    std::vector<int> ids;
    for (Job* job : list) {
        ids.push_back(job->id);
        printf("  %zu  %s  [process %d]\n", ids.size(), describe(*job).c_str(), job->child.pid);
    }
    int index = choose(node, "Number to stop (Enter to go back): ", ids.size());
    if (index >= 0) node.cancel(ids[index]);
}

// Reads only the end of the file, so a long history opens as fast as a short one.
static void showHistory(Node& node) {
    std::string text;
    int fd = open(node.config().history().c_str(), O_RDONLY | O_CLOEXEC);
    if (fd >= 0) {
        off_t size = lseek(fd, 0, SEEK_END);
        off_t from = std::max<off_t>(0, size - 8192);
        lseek(fd, from, SEEK_SET);
        char data[4096];
        ssize_t got;
        while ((got = read(fd, data, sizeof data)) > 0) text.append(data, static_cast<size_t>(got));
        close(fd);
        if (from > 0) text.erase(0, text.find('\n') + 1);
    }
    if (text.empty()) {
        printf("\nNo transfers yet.\n");
        return;
    }
    size_t start = text.size();
    int ends = 0;  // the text ends with a newline, so the 21st from the back is before line 20
    while (start > 0 && !(text[start - 1] == '\n' && ++ends > 20)) start--;
    printf("\nLast transfers\n%s", text.c_str() + start);
}

static void addDevice(Node& node) {
    std::string answer;
    if (!node.ask("Address, like 192.168.1.20 or 192.168.1.20:9090 (Enter to go back): ", answer) || answer.empty()) return;
    uint64_t port = kDefaultPort;
    size_t colon = answer.find(':');
    std::string ip = answer.substr(0, colon);
    in_addr parsed;
    bool valid = inet_pton(AF_INET, ip.c_str(), &parsed) == 1;
    if (colon != std::string::npos) valid = valid && parseNumber(answer.substr(colon + 1), port) && port >= 1 && port <= 65535;
    if (!valid) {
        printf("That isn't an address.\n");
        return;
    }
    node.discovery().addManual(ip, static_cast<int>(port));
    printf("Added. Choose 2 to see its files.\n");
}

// ---- Start ----

static bool makeFolder(const std::string& path) {
    if (mkdir(path.c_str(), 0755) == 0 || errno == EEXIST) return true;
    fprintf(stderr, "Can't make the folder %s: %s\n", path.c_str(), strerror(errno));
    return false;
}

static std::string randomId() {
    std::random_device random;
    std::string id;
    while (id.size() < 16) id += "0123456789abcdef"[random() % 16];
    return id;
}

static void readOptions(int argc, char** argv, Config& config) {
    char host[256] = "";
    gethostname(host, sizeof host - 1);
    config.name = host;
    const char* home = getenv("HOME");
    config.dir = std::string(home ? home : ".") + "/LANShare";

    static const option options[] = {{"name", required_argument, nullptr, 'n'},
                                     {"dir", required_argument, nullptr, 'd'},
                                     {"port", required_argument, nullptr, 'p'},
                                     {"discovery-port", required_argument, nullptr, 'u'},
                                     {"help", no_argument, nullptr, 'h'},
                                     {nullptr, 0, nullptr, 0}};
    int found;
    while ((found = getopt_long(argc, argv, "", options, nullptr)) != -1) {
        uint64_t number = 0;
        if (found == 'n') {
            config.name = optarg;
        } else if (found == 'd') {
            config.dir = optarg;
        } else if ((found == 'p' || found == 'u') && parseNumber(optarg, number) && number >= 1 && number <= 65535) {
            (found == 'p' ? config.port : config.discoveryPort) = static_cast<int>(number);
        } else {
            fputs(kUsage, found == 'h' ? stdout : stderr);
            exit(found == 'h' ? 0 : 2);
        }
    }
    config.name = cleanText(config.name, 32);
    if (config.name.empty()) config.name = "LANShare";
    config.id = randomId();
}

int main(int argc, char** argv) {
    Config config;
    readOptions(argc, argv, config);
    if (!makeFolder(config.dir) || !makeFolder(config.shared()) || !makeFolder(config.downloads())) return 1;
    FileLock onlyCopy(config.dir + "/.running", false);
    if (!onlyCopy.held()) {
        fprintf(stderr, "LANShare already runs with the folder %s. Use --dir to start a second copy.\n", config.dir.c_str());
        return 1;
    }

    Node node;
    std::string error;
    if (!node.start(config, error)) {
        fprintf(stderr, "%s\n", error.c_str());
        return 1;
    }
    printf("LANShare: this device is %s, on port %d.\n", node.config().name.c_str(), node.config().port);

    std::vector<int> started;
    std::string answer;
    while (true) {
        printFinished(node, started);
        printf("\n"
               "  1  Devices nearby\n"
               "  2  Browse a device and download\n"
               "  3  Send a file\n"
               "  4  My shared files\n"
               "  5  Answer someone who wants to send\n"
               "  6  Transfers running now\n"
               "  7  History\n"
               "  8  Add a device by address\n"
               "  0  Quit\n");
        if (!node.ask("> ", answer)) break;
        if (answer == "0") {
            if (node.transfers().empty()) break;
            if (!node.ask("Files are still moving. Stop them and quit? (y/n): ", answer)) break;
            if (!answer.empty() && (answer[0] == 'y' || answer[0] == 'Y')) break;
        } else if (answer == "1") printDevices(node);
        else if (answer == "2") browse(node, started);
        else if (answer == "3") sendFile(node, started);
        else if (answer == "4") myFiles(node);
        else if (answer == "5") answerOffers(node);
        else if (answer == "6") showTransfers(node);
        else if (answer == "7") showHistory(node);
        else if (answer == "8") addDevice(node);
        else if (!answer.empty()) printf("Type a number from 0 to 8.\n");
        if (node.quitting()) break;
    }
    printf("\nStopping.\n");
    node.stop();
    return 0;
}
