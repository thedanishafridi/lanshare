// The parent process: one poll() loop over the sockets, the children's pipes and the keyboard.
#pragma once

#include <functional>
#include <map>
#include <string>
#include <vector>

#include "common.hpp"
#include "discovery.hpp"
#include "process.hpp"

// What the parent knows about one child process.
struct Job {
    enum class Kind { Serving, Listing, Downloading, Uploading };
    int id = 0;
    Kind kind = Kind::Serving;
    Child child;
    std::string pipeText;  // a line that hasn't fully arrived
    std::string ip;
    int port = 0;
    std::string peer;
    std::string file;
    char direction = 0;  // 'S' sending, 'R' receiving, 0 for a list
    std::string state;   // "asking", "waiting for a free slot", "transferring"
    uint64_t total = 0;
    uint64_t done = 0;
    double started = 0;
    bool offer = false;     // waiting for the user's yes or no
    bool holdsSlot = false; // took an upload slot and hasn't given it back
    bool stopped = false;   // the user cancelled it
    bool finished = false;
    bool ok = false;
    std::string result;  // the saved name, or why it failed
    std::vector<FileInfo> items;

    bool isTransfer() const { return direction != 0; }
};

class Node {
public:
    bool start(Config config, std::string& error);
    void stop();  // ends every child and waits for it

    // Prints the prompt and waits for a line, while everything else keeps running.
    // Returns false when the program should end.
    bool ask(const std::string& prompt, std::string& answer);

    // Handles whatever happens in the next moments. With keyboard set, stops early at a typed line.
    void run(int milliseconds, bool keyboard);
    bool quitting() const { return quit_; }
    bool lineTyped() const { return typed_.find('\n') != std::string::npos; }
    std::string takeLine();

    int startList(const Peer& peer);
    int startDownload(const Peer& peer, const FileInfo& file);
    int startUpload(const Peer& peer, const std::string& path);
    void answerOffer(int id, bool yes);
    void cancel(int id);

    Job* job(int id);
    void forget(int id);  // the menu has shown this job's result
    std::vector<Job*> transfers();
    void say(const std::string& message);  // prints above the prompt or the progress line
    void showProgress(const std::string& line);  // replaces the last one; empty removes it

    const Config& config() const { return config_; }
    Discovery& discovery() { return discovery_; }

private:
    int launch(Job job, const std::function<int(const Channel&)>& work, int connection = -1);
    void acceptClients();
    void readPipe(Job& job);
    void handleLine(Job& job, const std::string& line);
    void reapChildren();
    void finish(Job& job, int status);
    void log(const std::string& text);

    Config config_;
    Discovery discovery_;
    int listener_ = -1;
    std::map<int, Job> jobs_;
    int nextId_ = 1;
    double nextBeacon_ = 0;
    std::string typed_;
    std::string prompt_;  // shown now, so say() can print it again
    std::string progress_;
    bool quit_ = false;
};
