#pragma once

#include <array>
#include <cstddef>
#include <cstdint>

namespace npfactory {

struct MidiStatus {
    bool initialized = false;
    bool passed = false;
    uint32_t sentFrames = 0;
    uint32_t matchedFrames = 0;
    uint32_t consecutiveMatches = 0;
    uint32_t rxBytesTotal = 0;
};

class MidiLoopbackTest {
public:
    bool init();
    void reset();
    void poll(int64_t nowMs);
    MidiStatus status() const { return status_; }

private:
    static constexpr size_t kFrameLen = 11;

    MidiStatus status_{};
    int64_t lastProbeMs_ = 0;
    int64_t txSentMs_ = 0;
    bool waitingRx_ = false;
    uint8_t seq_ = 1;
    std::array<uint8_t, kFrameLen> expectedTx_{};
    std::array<uint8_t, 32> rxBuf_{};
    int rxLen_ = 0;
};

} // namespace npfactory
