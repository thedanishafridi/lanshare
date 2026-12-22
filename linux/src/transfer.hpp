// Moving files. Every function here runs inside a child process and reports through its Channel.
//
// Between two devices, over TCP (names are percent-encoded):
//   LIST <me>                 ->  OK <count> <name>, then one "<size> <file>" line per file
//   GET <me> <file>           ->  [WAIT] OK <size>, the bytes, <sha256>   and back: DONE or ERR
//   PUT <me> <size> <file>    ->  OK, then I send [WAIT] GO, the bytes, <sha256>  and back: DONE or ERR
//   anything that goes wrong  ->  ERR <reason>
// WAIT means every upload slot is busy, so the other side should stay on the line.
//
// From child to parent, over the pipe:
//   START S|R <size> <peer> <file>, SIZE <bytes>, PROGRESS <bytes>, ASKING, WAITING, OFFER,
//   ACCEPTED, SLOT 0|1, NAME <name>, ITEM <size> <file>, DONE <file>, FAIL <reason>
#pragma once

#include <string>
#include <vector>

#include "common.hpp"
#include "process.hpp"

std::vector<FileInfo> listFolder(const std::string& path);

// Answers one connection from another device.
int serveClient(const Config& config, int conn, const Channel& parent);

// The three things a user can start.
int fetchList(const Config& config, const std::string& ip, int port, const Channel& parent);
int download(const Config& config, const std::string& ip, int port, const std::string& file, const Channel& parent);
int upload(const Config& config, const std::string& ip, int port, const std::string& path, const Channel& parent);

// Where a child keeps a file until it is complete and checked.
std::string partPath(const Config& config, pid_t pid);
void removeOldParts(const Config& config);
