#pragma once

#include "factory_config.h"
#include <array>
#include <cstddef>
#include <cstdint>

namespace npfactory {

enum ButtonId : int {
    BtnUp = 0,
    BtnDown = 1,
    BtnLeft = 2,
    BtnRight = 3,
    BtnB = 4,      // Option
    BtnA = 5,      // Enter
    BtnSelect = 6, // Play
    BtnStart = 7,  // Shift (front bottom-right; hold 1s to finish & enter NullPerator)
    BtnLb = 8,     // Back-left shoulder/rear button (PCA9555 P08)
    BtnRb = 9,     // Back-right shoulder/rear button (PCA9555 P04)
    BtnFunc = 10,  // Power / Launcher entry (bottom-right edge, GPIO8)
    BtnCount = 11,
};

inline constexpr std::array<const char*, BtnCount> kButtonNames = {
    "up", "down", "left", "right", "b", "a", "select", "start", "lb", "rb", "func"
};

inline constexpr std::array<const char*, BtnCount> kButtonLabels = {
    "UP", "DN", "LT", "RT", "B", "A", "SEL", "STA", "LB", "RB", "FUNC"
};

// All 8 automatic hardware test items displayed simultaneously on ONE 240x240 screen.
// Display visual inspection (8-color bar + corner markers) and speaker/headphone audio
// listening happen on the exact same screen with zero page switches and zero PC monitor needed.
enum TestId : int {
    TestButtons = 0,
    TestMicrophone = 1,
    TestMidi = 2,
    TestSdCard = 3,
    TestBattery = 4,
    TestImu = 5,
    TestWifi = 6,
    TestPsram = 7,
    TestCount = 8,
};

inline constexpr std::array<const char*, TestCount> kTestIds = {
    "buttons", "microphone", "midi", "sdcard", "battery", "imu", "wifi", "psram"
};

inline constexpr std::array<TestId, TestCount> kTestOrder = {
    TestButtons, TestMicrophone, TestMidi, TestSdCard, TestBattery, TestImu, TestWifi, TestPsram
};

inline constexpr uint16_t kAllTestsMask = (1U << TestCount) - 1U;

constexpr bool isAutomaticOnlyPass(TestId) { return true; }

constexpr bool allowsManualFail(TestId test) {
    return test == TestButtons || test == TestMidi || test == TestSdCard ||
           test == TestBattery || test == TestWifi;
}

// Tracks full press-and-release coverage for N physical keys.
template <size_t N>
struct ButtonCoverage {
    static_assert(N > 0 && N <= 64, "ButtonCoverage supports 1..64 buttons");
    static constexpr uint64_t kMask = (N == 64) ? ~uint64_t{0} : ((uint64_t{1} << N) - 1ULL);

    uint64_t previous = 0;
    uint64_t released = 0;
    uint64_t pending = 0;
    uint64_t completed = 0;

    constexpr void reset() {
        previous = 0;
        released = 0;
        pending = 0;
        completed = 0;
    }

    constexpr uint64_t sample(uint64_t down) {
        down &= kMask;
        const uint64_t risingEdges = (down & ~previous) & released;
        pending |= risingEdges;
        completed |= (previous & ~down) & pending;
        pending &= down;
        released |= (~down) & kMask;
        previous = down;
        return risingEdges;
    }

    constexpr int count() const {
        int total = 0;
        for (size_t i = 0; i < N; ++i) {
            if (completed & (uint64_t{1} << i)) ++total;
        }
        return total;
    }

    constexpr bool complete() const { return completed == kMask; }
};

using NullPeratorCoverage = ButtonCoverage<BtnCount>;

enum class TriggerKey : uint8_t { None = 0, Func = 1, Start = 2 };
enum class HoldAction : uint8_t { None = 0, Activate = 1 };

inline constexpr const char* triggerKeyName(TriggerKey key) {
    switch (key) {
    case TriggerKey::Func: return "func";
    case TriggerKey::Start: return "start";
    default: return "";
    }
}

struct SingleKeyHold {
    bool raw = false;
    bool stable = false;
    bool armed = false;
    bool triggered = false;
    int64_t edgeMs = 0;
    int64_t pressedMs = 0;
    int64_t releasedMs = 0;

    constexpr bool sample(bool down, int64_t nowMs, int holdMs = kFinishHoldMs, int debounceMs = kDebounceMs) {
        if (down != raw) {
            raw = down;
            edgeMs = nowMs;
        }
        if (nowMs - edgeMs >= debounceMs && stable != raw) {
            stable = raw;
            if (stable) {
                pressedMs = edgeMs;
                triggered = false;
            } else {
                releasedMs = edgeMs;
                const bool crossedBetweenSamples = armed && !triggered && (edgeMs - pressedMs >= holdMs);
                armed = true;
                if (crossedBetweenSamples) {
                    triggered = true;
                    return true;
                }
            }
        }
        if (!raw && !stable && nowMs - edgeMs >= debounceMs) {
            armed = true;
        }
        if (raw && stable && armed && !triggered && (nowMs - pressedMs >= holdMs)) {
            triggered = true;
            return true;
        }
        return false;
    }

    constexpr int64_t holdDurationMs(int64_t nowMs) const {
        if (!armed || !stable) return 0;
        const int64_t end = raw ? nowMs : edgeMs;
        return end > pressedMs ? (end - pressedMs) : 0;
    }

    constexpr int holdPercent(int64_t nowMs, int holdMs = kFinishHoldMs) const {
        const int64_t duration = holdDurationMs(nowMs);
        if (duration <= 0) return 0;
        return duration >= holdMs ? 100 : static_cast<int>(duration * 100 / holdMs);
    }

    constexpr bool stablyReleased(int64_t nowMs, int quietMs = kReleaseQuietMs) const {
        return !raw && !stable && (nowMs - edgeMs >= quietMs);
    }
};

struct HoldSnapshot {
    HoldAction action = HoldAction::None;
    TriggerKey activeKey = TriggerKey::None;
    int64_t holdMs = 0;
    int holdPercent = 0;
    bool showOverlay = false;
    bool anyDown = false;
};

struct DualHoldTrigger {
    SingleKeyHold funcKey{};
    SingleKeyHold startKey{};

    constexpr HoldSnapshot sample(bool funcDown, bool startDown, int64_t nowMs,
                                  int holdMs = kFinishHoldMs,
                                  int overlayDelayMs = kOverlayHoldDelayMs) {
        const bool funcFired = funcKey.sample(funcDown, nowMs, holdMs);
        const bool startFired = startKey.sample(startDown, nowMs, holdMs);

        HoldSnapshot out{};
        out.anyDown = funcKey.raw || funcKey.stable || startKey.raw || startKey.stable;

        if (funcFired || startFired) {
            out.action = HoldAction::Activate;
            out.activeKey = funcFired ? TriggerKey::Func : TriggerKey::Start;
            const SingleKeyHold& winner = funcFired ? funcKey : startKey;
            out.holdMs = winner.holdDurationMs(nowMs);
            if (out.holdMs < holdMs) out.holdMs = holdMs;
            out.holdPercent = 100;
            out.showOverlay = true;
            return out;
        }

        const int64_t funcDur = funcKey.holdDurationMs(nowMs);
        const int64_t startDur = startKey.holdDurationMs(nowMs);
        if (funcDur > 0 || startDur > 0) {
            const bool chooseFunc = funcDur >= startDur;
            out.activeKey = chooseFunc ? TriggerKey::Func : TriggerKey::Start;
            out.holdMs = chooseFunc ? funcDur : startDur;
            out.holdPercent = chooseFunc ? funcKey.holdPercent(nowMs, holdMs)
                                         : startKey.holdPercent(nowMs, holdMs);
            out.showOverlay = out.holdMs >= overlayDelayMs;
        }
        return out;
    }

    constexpr bool allReleased(int64_t nowMs, int quietMs = kReleaseQuietMs) const {
        return funcKey.stablyReleased(nowMs, quietMs) &&
               startKey.stablyReleased(nowMs, quietMs);
    }
};

struct TestRun {
    uint16_t selected = kAllTestsMask;
    std::array<int8_t, TestCount> results = {-1, -1, -1, -1, -1, -1, -1, -1};
    int current = TestButtons;

    constexpr bool isSelected(int test) const {
        return test >= 0 && test < TestCount && ((selected & (1U << test)) != 0);
    }

    constexpr bool pending(TestId test) const {
        return isSelected(test) && results[test] < 0;
    }

    constexpr bool start(uint16_t mask) {
        if (mask == 0 || (mask & ~kAllTestsMask) != 0) return false;
        selected = mask;
        for (auto& value : results) value = -1;
        for (TestId id : kTestOrder) {
            if (selected & (1U << id)) {
                current = id;
                break;
            }
        }
        return true;
    }

    constexpr int passedCount() const {
        int n = 0;
        for (int i = 0; i < TestCount; ++i) {
            if (isSelected(i) && results[i] == 1) ++n;
        }
        return n;
    }

    constexpr int selectedCount() const {
        int n = 0;
        for (int i = 0; i < TestCount; ++i) {
            if (isSelected(i)) ++n;
        }
        return n;
    }

    constexpr bool complete() const {
        for (int i = 0; i < TestCount; ++i) {
            if (isSelected(i) && results[i] < 0) return false;
        }
        return true;
    }

    constexpr bool passed() const {
        if (!complete()) return false;
        for (int i = 0; i < TestCount; ++i) {
            if (isSelected(i) && results[i] != 1) return false;
        }
        return true;
    }

    constexpr void next(bool unfinishedOnly = false) {
        int pos = 0;
        while (pos < TestCount && kTestOrder[pos] != current) ++pos;
        for (int step = 1; step <= TestCount; ++step) {
            const TestId id = kTestOrder[(pos + step) % TestCount];
            if (isSelected(id) && (!unfinishedOnly || results[id] < 0)) {
                current = id;
                return;
            }
        }
    }

    constexpr bool select(int test) {
        if (!isSelected(test) || complete()) return false;
        current = test;
        return true;
    }

    constexpr bool judgeAutomatic(TestId test, bool pass) {
        if (!pending(test)) return false;
        if (!pass && test == TestButtons) return false;
        results[test] = pass ? 1 : 0;
        if (current == test) next(true);
        return true;
    }

    constexpr bool judgeManual(int test, bool pass, bool ready) {
        if (!isSelected(test)) return false;
        const auto id = static_cast<TestId>(test);
        if (pass && isAutomaticOnlyPass(id)) return false;
        if (!pass && !allowsManualFail(id)) return false;
        if (results[test] >= 0) return results[test] == (pass ? 1 : 0);
        if (test != current || (pass && !ready)) return false;
        results[test] = pass ? 1 : 0;
        if (current == test) next(true);
        return true;
    }
};

constexpr bool runCoreSelfChecks() {
    TestRun r;
    if (r.complete() || r.passed() || r.start(0) || r.start(1U << TestCount)) return false;
    if (!r.start(kAllTestsMask) || r.current != TestButtons || r.selectedCount() != TestCount) return false;
    if (r.judgeManual(TestButtons, true, true)) return false;
    if (!r.judgeAutomatic(TestMidi, true) || !r.judgeAutomatic(TestSdCard, true) ||
        !r.judgeAutomatic(TestBattery, true) || !r.judgeAutomatic(TestImu, true) ||
        !r.judgeAutomatic(TestWifi, true) || !r.judgeAutomatic(TestPsram, true) ||
        !r.judgeAutomatic(TestMicrophone, true) || r.complete()) return false;
    if (!r.judgeAutomatic(TestButtons, true) || !r.complete() || !r.passed()) return false;
    if (r.passedCount() != TestCount) return false;

    NullPeratorCoverage cov;
    cov.sample(1ULL << BtnFunc);
    cov.sample(0);
    if (cov.count() != 0) return false;
    if (cov.sample(1ULL << BtnLb) != (1ULL << BtnLb)) return false;
    cov.sample(0);
    if (cov.count() != 1) return false;
    cov.sample(NullPeratorCoverage::kMask);
    cov.sample(0);
    if (!cov.complete() || cov.count() != BtnCount) return false;

    DualHoldTrigger hold;
    if (hold.sample(false, true, 0).action != HoldAction::None) return false;
    if (hold.sample(false, true, 1500).action != HoldAction::None) return false;
    hold.sample(false, false, 1600);
    hold.sample(false, false, 1660);
    if (!hold.allReleased(1660)) return false;
    hold.sample(false, true, 2100);
    hold.sample(false, true, 2140);
    const auto activated = hold.sample(false, true, 3100);
    if (activated.action != HoldAction::Activate || activated.activeKey != TriggerKey::Start) return false;
    hold.sample(false, false, 3600);
    hold.sample(false, false, 3660);
    return hold.allReleased(3660);
}

static_assert(runCoreSelfChecks(), "NullPerator factory core state checks failed");

} // namespace npfactory
