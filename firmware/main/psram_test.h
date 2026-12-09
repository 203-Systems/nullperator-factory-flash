#pragma once

#include <cstdint>

namespace npfactory {

struct PsramStatus {
    bool initialized = false;
    uint32_t sizeBytes = 0;
    uint32_t sizeMb = 0;
    uint32_t testedKb = 0;
    bool passed = false;
    bool failed = false;
    const char* reason = "";
};

class PsramMemoryTest {
public:
    bool run();
    PsramStatus status() const { return status_; }

private:
    PsramStatus status_{};
};

} // namespace npfactory
