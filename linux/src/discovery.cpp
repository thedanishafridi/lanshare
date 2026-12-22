#include "discovery.hpp"

#include <arpa/inet.h>
#include <ifaddrs.h>
#include <net/if.h>
#include <netinet/in.h>
#include <sys/socket.h>
#include <unistd.h>

#include <cerrno>
#include <cstring>

static const char* kGreeting = "LANSHARE1";
constexpr double kExpireSeconds = 10;
constexpr size_t kMaxPeers = 64;

bool Discovery::start(const Config& config, std::string& error) {
    config_ = config;
    fd_ = socket(AF_INET, SOCK_DGRAM | SOCK_CLOEXEC | SOCK_NONBLOCK, 0);
    if (fd_ < 0) {
        error = strerror(errno);
        return false;
    }
    int on = 1;
    setsockopt(fd_, SOL_SOCKET, SO_BROADCAST, &on, sizeof on);
    // Lets two copies on one computer both hear the broadcasts.
    setsockopt(fd_, SOL_SOCKET, SO_REUSEADDR, &on, sizeof on);
    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_addr.s_addr = htonl(INADDR_ANY);
    addr.sin_port = htons(static_cast<uint16_t>(config.discoveryPort));
    if (bind(fd_, reinterpret_cast<sockaddr*>(&addr), sizeof addr) < 0) {
        error = strerror(errno);
        stop();
        return false;
    }
    return true;
}

void Discovery::stop() {
    if (fd_ >= 0) close(fd_);
    fd_ = -1;
}

void Discovery::broadcast() {
    if (fd_ < 0) return;
    std::string message = std::string(kGreeting) + " " + config_.id + " " +
                          std::to_string(config_.port) + " " + encode(config_.name);
    auto sendTo = [&](in_addr target) {
        sockaddr_in addr{};
        addr.sin_family = AF_INET;
        addr.sin_addr = target;
        addr.sin_port = htons(static_cast<uint16_t>(config_.discoveryPort));
        // A network that is down now is tried again at the next broadcast.
        (void)!sendto(fd_, message.data(), message.size(), MSG_NOSIGNAL,
                      reinterpret_cast<sockaddr*>(&addr), sizeof addr);
    };
    bool sent = false;
    ifaddrs* list = nullptr;
    if (getifaddrs(&list) == 0) {
        for (ifaddrs* i = list; i; i = i->ifa_next) {
            if (!i->ifa_addr || i->ifa_addr->sa_family != AF_INET) continue;
            if (!(i->ifa_flags & IFF_UP) || !(i->ifa_flags & IFF_BROADCAST) || !i->ifa_broadaddr) continue;
            sendTo(reinterpret_cast<sockaddr_in*>(i->ifa_broadaddr)->sin_addr);
            sent = true;
        }
        freeifaddrs(list);
    }
    if (!sent) {  // offline: two copies on this computer can still find each other
        in_addr loopback{};
        inet_pton(AF_INET, "127.255.255.255", &loopback);
        sendTo(loopback);
    }
}

void Discovery::receive() {
    // Bounded, so a flood of packets can't keep the parent from its other work.
    for (int i = 0; i < 100; i++) {
        char data[1024];
        sockaddr_in from{};
        socklen_t fromSize = sizeof from;
        ssize_t got = recvfrom(fd_, data, sizeof data, 0, reinterpret_cast<sockaddr*>(&from), &fromSize);
        if (got < 0) return;

        std::vector<std::string> words = splitWords(std::string(data, static_cast<size_t>(got)));
        uint64_t port = 0;
        std::string name;
        if (words.size() != 4 || words[0] != kGreeting || words[1].size() != 16) continue;
        if (words[1] == config_.id || !parseNumber(words[2], port) || port < 1 || port > 65535) continue;
        if (!decode(words[3], name) || name.empty()) continue;
        if (!peers_.count(words[1]) && peers_.size() >= kMaxPeers) continue;

        char ip[INET_ADDRSTRLEN];
        inet_ntop(AF_INET, &from.sin_addr, ip, sizeof ip);
        Peer& peer = peers_[words[1]];
        peer.name = cleanText(name, 32);
        peer.ip = ip;
        peer.port = static_cast<int>(port);
        peer.lastSeen = secondsNow();
        peers_.erase(peer.ip + ":" + std::to_string(peer.port));  // no longer needs its manual entry
    }
}

void Discovery::expire() {
    for (auto it = peers_.begin(); it != peers_.end();) {
        bool gone = !it->second.manual && secondsNow() - it->second.lastSeen > kExpireSeconds;
        it = gone ? peers_.erase(it) : std::next(it);
    }
}

void Discovery::addManual(const std::string& ip, int port) {
    std::string address = ip + ":" + std::to_string(port);
    for (const auto& entry : peers_) {
        if (entry.second.ip == ip && entry.second.port == port) return;
    }
    Peer peer;
    peer.name = address;
    peer.ip = ip;
    peer.port = port;
    peer.manual = true;
    peers_[address] = peer;
}

void Discovery::learnName(const std::string& ip, int port, const std::string& name) {
    auto it = peers_.find(ip + ":" + std::to_string(port));
    if (it != peers_.end() && !name.empty()) it->second.name = cleanText(name, 32);
}
