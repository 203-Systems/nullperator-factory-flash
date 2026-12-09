#pragma once

#include <cstdint>

namespace npfactory {

struct WifiStatus {
    bool initialized = false;
    bool scanning = false;
    bool passed = false;
    bool failed = false;
    int apCount = 0;
    int bestRssi = -127;
    uint32_t scansCompleted = 0;
    char bestSsid[33] = {};
    const char* reason = "";
};

class WifiScanTest {
public:
    bool start();
    void stop();
    void requestRescan();
    WifiStatus status() const;

private:
    static void taskEntry(void* arg);
    void taskLoop();
};

} // namespace npfactory
