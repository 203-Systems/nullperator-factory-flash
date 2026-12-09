#pragma once

#include <cstdint>

namespace npfactory {

struct SdCardStatus {
    bool mounted = false;
    bool writeOk = false;
    bool readOk = false;
    bool passed = false;
    bool failed = false;
    uint32_t capacityMb = 0;
    const char* reason = "waiting";
};

class SdCardTest {
public:
    bool start();
    void stop();
    void requestRetest();
    SdCardStatus status() const;

private:
    static void taskEntry(void* arg);
    void taskLoop();
    bool runReadWriteVerify(uint32_t& outCapMb, const char*& outReason);
};

} // namespace npfactory
