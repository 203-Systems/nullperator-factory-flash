#pragma once

#include "factory_config.h"
#include <algorithm>
#include <array>
#include <cstdint>

namespace npfactory {

namespace chime_detail {

constexpr std::array<int16_t, 256> makeSineTable() {
    std::array<int16_t, 256> t{};
    constexpr double pi = 3.141592653589793;
    for (int i = 0; i < 256; ++i) {
        const double angle = (i < 128 ? i : i - 256) * pi / 128.0;
        double term = angle;
        double sum = angle;
        for (int ord = 3; ord <= 17; ord += 2) {
            term *= -angle * angle / (ord * (ord - 1));
            sum += term;
        }
        t[i] = static_cast<int16_t>(sum * 14000.0);
    }
    return t;
}

constexpr uint32_t hzToInc(double hz, int sampleRate) {
    return static_cast<uint32_t>(hz * 4294967296.0 / sampleRate + 0.5);
}

inline constexpr std::array<int16_t, 256> kSine = makeSineTable();

} // namespace chime_detail

// Compile-time integer sine table + stereo L/R alternating chime synthesizer.
// Zero heap allocations, zero SD card dependency, clean soft fade envelope.
class StereoChimeSynth {
public:
    static constexpr int kSampleRate = kAudioSampleRate; // 44100 Hz
    static constexpr int kHalfCycleFrames = kSampleRate * 85 / 100; // 0.85 s per side

    enum class ChannelMode : uint8_t { Both = 0, AlternatingLR = 1 };

    // Returns 'L' or 'R' indicating which channel is currently active in AlternatingLR mode.
    char render(int16_t* stereoOut, int frames, ChannelMode mode) {
        char active = 'B';
        for (int i = 0; i < frames; ++i) {
            const bool rightHalf = (cyclePos_ >= kHalfCycleFrames);
            const int local = rightHalf ? (cyclePos_ - kHalfCycleFrames) : cyclePos_;

            // Left half: warm C5 (523 Hz) + E5 (659 Hz); Right half: crisp G5 (784 Hz) + C6 (1046 Hz).
            const uint32_t inc1 = rightHalf ? kIncG5 : kIncC5;
            const uint32_t inc2 = rightHalf ? kIncC6 : kIncE5;

            const int s1 = chime_detail::kSine[p1_ >> 24];
            const int s2 = chime_detail::kSine[p2_ >> 24];
            p1_ += inc1;
            p2_ += inc2;

            // Smooth attack/release envelope + short silence gap between L and R.
            constexpr int kActiveLen = kHalfCycleFrames * 78 / 100;
            constexpr int kFade = 440; // ~10 ms fade
            int env = 0;
            if (local < kActiveLen) {
                env = std::min({local, kActiveLen - local, kFade});
            }
            const int mixed = ((s1 + s2 / 2) * env) / (kFade * 2);
            const int16_t sample = static_cast<int16_t>(std::clamp(mixed, -24000, 24000));

            if (mode == ChannelMode::AlternatingLR) {
                stereoOut[2 * i] = rightHalf ? 0 : sample;
                stereoOut[2 * i + 1] = rightHalf ? sample : 0;
                active = rightHalf ? 'R' : 'L';
            } else {
                stereoOut[2 * i] = sample;
                stereoOut[2 * i + 1] = sample;
                active = 'B';
            }

            if (++cyclePos_ >= kHalfCycleFrames * 2) {
                cyclePos_ = 0;
            }
        }
        return active;
    }

    void reset() {
        cyclePos_ = 0;
        p1_ = 0;
        p2_ = 0;
    }

private:
    static inline constexpr uint32_t kIncC5 = chime_detail::hzToInc(523.25, kSampleRate);
    static inline constexpr uint32_t kIncE5 = chime_detail::hzToInc(659.25, kSampleRate);
    static inline constexpr uint32_t kIncG5 = chime_detail::hzToInc(783.99, kSampleRate);
    static inline constexpr uint32_t kIncC6 = chime_detail::hzToInc(1046.50, kSampleRate);

    int cyclePos_ = 0;
    uint32_t p1_ = 0;
    uint32_t p2_ = 0;
};

} // namespace npfactory
