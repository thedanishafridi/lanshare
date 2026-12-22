// Settings and small helpers every other file uses.
#pragma once

#include <cstdint>
#include <string>
#include <vector>

constexpr int kDefaultPort = 9090;           // TCP, for file transfers
constexpr int kDefaultDiscoveryPort = 9998;  // UDP, for finding devices
constexpr int kMaxUploads = 3;               // uploads running at once (the semaphore's start value)
constexpr int kMaxClients = 32;              // child processes serving other devices at once
constexpr int kMaxClientsPerAddress = 8;
constexpr int kOfferSeconds = 60;            // how long a sender waits for a yes or no
constexpr int kStallSeconds = 30;            // a connection silent for this long is dropped
constexpr size_t kChunkSize = 64 * 1024;

struct Config {
    std::string name;  // shown to other devices
    std::string id;    // random, so a node can ignore its own broadcasts
    std::string dir;   // holds shared/, downloads/ and the logs
    int port = 0;      // 0 means the first free port from kDefaultPort
    int discoveryPort = kDefaultDiscoveryPort;

    std::string shared() const { return dir + "/shared"; }
    std::string downloads() const { return dir + "/downloads"; }
    std::string history() const { return dir + "/history.log"; }
    std::string activity() const { return dir + "/activity.log"; }
};

struct FileInfo {
    std::string name;
    uint64_t size = 0;
};

// Names travel percent-encoded, so a space or a newline can't break a message apart.
std::string encode(const std::string& text);
bool decode(const std::string& text, std::string& out);

// A file name from another device must be a plain name: no folders, not hidden, no control
// characters. This is what keeps a peer inside shared/ and downloads/.
bool validFileName(const std::string& name);

// Replaces control characters, so text from a peer can't move the cursor or fake a prompt.
std::string cleanText(const std::string& text, size_t maxLength);

bool parseNumber(const std::string& text, uint64_t& out);
std::vector<std::string> splitWords(const std::string& line);
std::string formatSize(uint64_t bytes);
std::string timeNow();
double secondsNow();  // monotonic, for speeds and timeouts
