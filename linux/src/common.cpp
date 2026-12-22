#include "common.hpp"

#include <cctype>
#include <cstdio>
#include <ctime>
#include <limits>
#include <sstream>

std::string encode(const std::string& text) {
    static const char* digits = "0123456789ABCDEF";
    std::string out;
    for (unsigned char c : text) {
        bool plain = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
                     c == '-' || c == '_' || c == '.';
        if (plain) {
            out += static_cast<char>(c);
        } else {
            out += '%';
            out += digits[c >> 4];
            out += digits[c & 15];
        }
    }
    return out.empty() ? "%" : out;  // a lone % stands for empty text
}

static int hexValue(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
}

bool decode(const std::string& text, std::string& out) {
    out.clear();
    if (text == "%") return true;
    for (size_t i = 0; i < text.size(); i++) {
        if (text[i] != '%') {
            out += text[i];
            continue;
        }
        if (i + 2 >= text.size()) return false;
        int high = hexValue(text[i + 1]), low = hexValue(text[i + 2]);
        if (high < 0 || low < 0) return false;
        out += static_cast<char>(high * 16 + low);
        i += 2;
    }
    return true;
}

// Control characters are 0-31, 127, and U+0080 to U+009F, which UTF-8 writes as C2 80 to C2 9F.
static bool isControl(const std::string& text, size_t i) {
    unsigned char c = text[i];
    if (c < 32 || c == 127) return true;
    if (c != 0xC2 || i + 1 >= text.size()) return false;
    unsigned char next = text[i + 1];
    return next >= 0x80 && next <= 0x9F;
}

bool validFileName(const std::string& name) {
    if (name.empty() || name.size() > 240 || name[0] == '.') return false;
    for (size_t i = 0; i < name.size(); i++) {
        if (name[i] == '/' || isControl(name, i)) return false;
    }
    return true;
}

std::string cleanText(const std::string& text, size_t maxLength) {
    std::string out;
    for (size_t i = 0; i < text.size() && out.size() < maxLength; i++) {
        out += isControl(text, i) ? '?' : text[i];
    }
    return out;
}

bool parseNumber(const std::string& text, uint64_t& out) {
    if (text.empty()) return false;
    uint64_t value = 0;
    for (char c : text) {
        if (c < '0' || c > '9') return false;
        uint64_t digit = c - '0';
        if (value > (std::numeric_limits<uint64_t>::max() - digit) / 10) return false;
        value = value * 10 + digit;
    }
    out = value;
    return true;
}

std::vector<std::string> splitWords(const std::string& line) {
    std::istringstream in(line);
    std::vector<std::string> words;
    for (std::string word; in >> word;) words.push_back(word);
    return words;
}

std::string formatSize(uint64_t bytes) {
    const char* units[] = {"B", "KB", "MB", "GB", "TB"};
    double value = static_cast<double>(bytes);
    int unit = 0;
    while (value >= 1000 && unit < 4) {
        value /= 1000;
        unit++;
    }
    char text[32];
    snprintf(text, sizeof text, unit == 0 ? "%.0f %s" : "%.1f %s", value, units[unit]);
    return text;
}

std::string timeNow() {
    time_t now = time(nullptr);
    struct tm parts;
    localtime_r(&now, &parts);
    char text[32];
    strftime(text, sizeof text, "%Y-%m-%d %H:%M:%S", &parts);
    return text;
}

double secondsNow() {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return ts.tv_sec + ts.tv_nsec / 1e9;
}
