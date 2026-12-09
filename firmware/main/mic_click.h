#pragma once

#include "factory_config.h"
#include <algorithm>
#include <array>
#include <cstddef>
#include <cstdint>

namespace npfactory {

inline constexpr int kMicRate = kAudioSampleRate; // 44100 Hz on ES8389
inline constexpr int kMicWindowMs = 8;
inline constexpr int kMicWindowFrames = kMicRate * kMicWindowMs / 1000; // 352 frames (~7.98 ms)
inline constexpr int kMicAfterMs = 80;
inline constexpr int kMicPressSpacingMs = 95;
inline constexpr int kMicClicksNeeded = 3;
inline constexpr int kMicMinAttemptsAfterButtons = 14;
inline constexpr int kMicStandaloneAttempts = 20;

// Calibrated for ES8389 onboard MEMS mic @ +30.5 dB PGA2 gain (REG 0x73 = 0x5A).
// Reliably catches distant tactile switches (START/SELECT/LB/RB) even during rapid tapping,
// plus direct voice/finger-tap bursts near the mic, while strictly rejecting dead/flat mics.
inline constexpr int kMicMinClickSpan = 140;
inline constexpr uint32_t kMicMinClickPower = 28U * 28U;
inline constexpr uint32_t kMicNoiseRatio = 3U; // ~5 dB variance ratio above quieter flank
inline constexpr int kMicDirectBurstSpan = 900;
inline constexpr uint32_t kMicDirectBurstPower = 160U * 160U;
inline constexpr uint32_t kMicDirectBurstRatio = 6U;
inline constexpr int64_t kMicDirectBurstCooldownMs = 180;
inline constexpr int kMicMaxClippedSamples = 16;

struct MicWindow {
    int64_t endMs = 0;
    uint32_t power = 0;
    int span = 0;
    int clipped = 0;
};

inline MicWindow measureMicWindow(const int16_t* samples, int count, int64_t endMs) {
    if (!samples || count <= 0) return {endMs, 0, 0, 0};
    int low = 32767;
    int high = -32768;
    int64_t sum = 0;
    int64_t squares = 0;
    int clipped = 0;
    for (int i = 0; i < count; ++i) {
        const int s = samples[i];
        sum += s;
        squares += static_cast<int64_t>(s) * s;
        if (s < low) low = s;
        if (s > high) high = s;
        if (s <= -32760 || s >= 32760) ++clipped;
    }
    const int64_t meanSq = (sum / count) * (sum / count);
    const int64_t avgSq = squares / count;
    const int64_t variance = avgSq > meanSq ? (avgSq - meanSq) : 0;
    return {endMs, static_cast<uint32_t>(std::min<int64_t>(variance, UINT32_MAX)), high - low, clipped};
}

struct MicProgress {
    uint32_t request = 0;
    int attempts = 0;
    int clicks = 0;
    int strongestSpan = 0;
    uint32_t peakPower = 0;
    uint32_t noisePower = 0;
    uint32_t livePower = 0;
    int liveSpan = 0;
    bool strong = false;
    bool error = false;
};

class MicClickDetector {
    std::array<MicWindow, 36> windows_{};
    size_t next_ = 0;
    size_t count_ = 0;
    uint32_t ambientFloor_ = 0;
    bool ambientSeeded_ = false;
    int64_t lastDirectHitMs_ = -1000;

public:
    MicProgress progress{};

    void reset(uint32_t request = 0) {
        windows_ = {};
        next_ = 0;
        count_ = 0;
        ambientFloor_ = 0;
        ambientSeeded_ = false;
        lastDirectHitMs_ = -1000;
        progress = {};
        progress.request = request;
    }

    void sample(const int16_t* samples, int count, int64_t endMs) {
        const MicWindow w = measureMicWindow(samples, count, endMs);
        windows_[next_] = w;
        next_ = (next_ + 1) % windows_.size();
        count_ = std::min(count_ + 1, windows_.size());
        progress.livePower = w.power;
        progress.liveSpan = w.span;
        progress.strongestSpan = std::max(progress.strongestSpan, w.span);
        progress.peakPower = std::max(progress.peakPower, w.power);

        // Track slow ambient noise floor; fast drop on quiet frames, very slow rise on loud frames.
        if (!ambientSeeded_) {
            ambientFloor_ = w.power;
            ambientSeeded_ = true;
        } else if (w.power < ambientFloor_) {
            ambientFloor_ = (ambientFloor_ * 3U + w.power) / 4U;
        } else {
            ambientFloor_ = (ambientFloor_ * 31U + std::min(w.power, ambientFloor_ * 2U + 400U)) / 32U;
        }

        // Also accept clear direct voice / finger-tap acoustic bursts above ambient floor
        // (after at least 80 ms of baseline so boot pop cannot trigger a false hit).
        if (count_ >= 10 &&
            endMs - lastDirectHitMs_ >= kMicDirectBurstCooldownMs &&
            w.span >= kMicDirectBurstSpan &&
            w.power >= kMicDirectBurstPower &&
            w.clipped <= kMicMaxClippedSamples &&
            static_cast<uint64_t>(w.power) >= static_cast<uint64_t>(kMicDirectBurstRatio) * std::max<uint32_t>(ambientFloor_, 16U)) {
            lastDirectHitMs_ = endMs;
            progress.strong = true;
            ++progress.clicks;
        }
    }

    void press(int64_t edgeMs) {
        uint64_t before = 0;
        uint64_t after = 0;
        int beforeCount = 0;
        int afterCount = 0;
        int strongestSpan = 0;
        uint32_t peak = 0;
        MicWindow click{};

        for (size_t i = 0; i < count_; ++i) {
            const auto& w = windows_[i];
            const int64_t offset = w.endMs - edgeMs;
            if (offset >= -112 && offset <= -64) {
                before += w.power;
                ++beforeCount;
            } else if (offset >= 48 && offset <= kMicAfterMs) {
                after += w.power;
                ++afterCount;
            } else if (offset >= -56 && offset <= 40) {
                strongestSpan = std::max(strongestSpan, w.span);
                peak = std::max(peak, w.power);
                if (w.span >= kMicMinClickSpan &&
                    w.power >= kMicMinClickPower &&
                    w.clipped <= kMicMaxClippedSamples &&
                    w.power > click.power) {
                    click = w;
                }
            }
        }

        if (beforeCount < 2 || afterCount < 2) return;
        const uint64_t beforeAvg = before / static_cast<uint64_t>(beforeCount);
        const uint64_t afterAvg = after / static_cast<uint64_t>(afterCount);
        // Use the quieter flank as baseline so rapid consecutive button presses never
        // mask a valid click, while steady hum/noise still keeps both flanks high.
        const uint32_t noise = static_cast<uint32_t>(std::min(beforeAvg, afterAvg));
        ++progress.attempts;
        progress.strongestSpan = std::max(progress.strongestSpan, strongestSpan);
        progress.peakPower = std::max(progress.peakPower, peak);
        progress.noisePower = noise;
        progress.strong |= (peak >= kMicMinClickPower && strongestSpan >= kMicMinClickSpan);
        if (click.power > 0 &&
            static_cast<uint64_t>(click.power) >= static_cast<uint64_t>(kMicNoiseRatio) * noise) {
            if (edgeMs - lastDirectHitMs_ >= kMicDirectBurstCooldownMs / 2) {
                ++progress.clicks;
                lastDirectHitMs_ = edgeMs;
            }
        }
    }
};

} // namespace npfactory
