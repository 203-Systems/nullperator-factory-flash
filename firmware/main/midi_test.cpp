#include "midi_test.h"
#include "midi/midi.h"

#include <cstring>

namespace npfactory {

namespace {
constexpr int64_t kProbeIntervalMs = 110;
constexpr int64_t kRxTimeoutMs = 35; // 11 bytes @ 31,250 bps takes ~3.5 ms.
constexpr uint32_t kRequiredConsecutive = 2;
} // namespace

bool MidiLoopbackTest::init() {
    status_ = {};
    status_.initialized = (NullperatorHAL::MIDI::Init() == ESP_OK);
    lastProbeMs_ = 0;
    txSentMs_ = 0;
    waitingRx_ = false;
    rxLen_ = 0;
    seq_ = 1;
    return status_.initialized;
}

void MidiLoopbackTest::reset() {
    const bool ok = status_.initialized;
    status_ = {};
    status_.initialized = ok;
    lastProbeMs_ = 0;
    txSentMs_ = 0;
    waitingRx_ = false;
    rxLen_ = 0;
    seq_ = 1;
}

void MidiLoopbackTest::poll(int64_t nowMs) {
    if (!status_.initialized || status_.passed) return;

    if (waitingRx_) {
        // Non-blocking drain (0 ms timeout) so the UI/button/mic loop never stalls.
        if (rxLen_ < static_cast<int>(rxBuf_.size())) {
            const int n = NullperatorHAL::MIDI::Receive(
                rxBuf_.data() + rxLen_, rxBuf_.size() - static_cast<size_t>(rxLen_), 0);
            if (n > 0) {
                rxLen_ += n;
                status_.rxBytesTotal += static_cast<uint32_t>(n);
            }
        }

        if (rxLen_ >= static_cast<int>(kFrameLen)) {
            for (int off = 0; off + static_cast<int>(kFrameLen) <= rxLen_; ++off) {
                if (std::memcmp(rxBuf_.data() + off, expectedTx_.data(), kFrameLen) == 0) {
                    waitingRx_ = false;
                    ++status_.matchedFrames;
                    ++status_.consecutiveMatches;
                    if (status_.consecutiveMatches >= kRequiredConsecutive) {
                        status_.passed = true;
                    }
                    return;
                }
            }
        }

        if (nowMs - txSentMs_ >= kRxTimeoutMs) {
            waitingRx_ = false;
            status_.consecutiveMatches = 0;
        }
        return;
    }

    if (nowMs - lastProbeMs_ < kProbeIntervalMs) return;
    lastProbeMs_ = nowMs;

    // Drain any stale bytes before sending a fresh sequence frame.
    uint8_t drain[64];
    while (NullperatorHAL::MIDI::Receive(drain, sizeof(drain), 0) > 0) {}

    // Rolling 11-byte MIDI sequence (Note On + Note Off + SysEx with rolling seq).
    const uint8_t s = static_cast<uint8_t>((seq_ & 0x7FU) | 0x01U);
    seq_ = static_cast<uint8_t>((seq_ % 125U) + 1U);
    expectedTx_ = {
        0x90, 0x3C, 0x64,
        0x80, 0x3C, 0x00,
        0xF0, 0x7D, 0x20, s, 0xF7
    };

    if (NullperatorHAL::MIDI::Send(expectedTx_.data(), expectedTx_.size()) != ESP_OK) {
        status_.consecutiveMatches = 0;
        return;
    }
    ++status_.sentFrames;
    rxLen_ = 0;
    txSentMs_ = nowMs;
    waitingRx_ = true;
}

} // namespace npfactory
