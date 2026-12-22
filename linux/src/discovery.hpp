// Finding other devices with UDP broadcasts.
#pragma once

#include <map>
#include <string>

#include "common.hpp"

struct Peer {
    std::string name;
    std::string ip;
    int port = 0;
    double lastSeen = 0;
    bool manual = false;  // typed in by the user, so it never expires
};

class Discovery {
public:
    bool start(const Config& config, std::string& error);
    void stop();
    int fd() const { return fd_; }

    void broadcast();  // says "I'm here" on every network this computer is on
    void receive();    // reads everything waiting on the socket
    void expire();     // forgets devices that went quiet

    void addManual(const std::string& ip, int port);
    void learnName(const std::string& ip, int port, const std::string& name);
    const std::map<std::string, Peer>& peers() const { return peers_; }

private:
    int fd_ = -1;
    Config config_;
    std::map<std::string, Peer> peers_;  // by device id, or by address for manual ones
};
