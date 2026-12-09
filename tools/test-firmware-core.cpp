#include "mic_click.h"
#include "test_core.h"
#include "test_tone.h"

#include <cassert>
#include <cmath>
#include <cstdio>
#include <vector>

using namespace npfactory;

static void testDualHoldTrigger() {
    DualHoldTrigger trigger;

    // 1. Key held at boot must remain unarmed until released.
    auto s = trigger.sample(true, false, 0);
    assert(s.action == HoldAction::None);
    s = trigger.sample(true, false, 1500);
    assert(s.action == HoldAction::None);
    trigger.sample(false, false, 1600);
    trigger.sample(false, false, 1660);
    assert(trigger.allReleased(1660));

    // 2. Short press on FUNC (< 1000 ms) must not activate.
    trigger.sample(true, false, 2000);
    s = trigger.sample(true, false, 2050);
    assert(!s.showOverlay && s.action == HoldAction::None);
    s = trigger.sample(true, false, 2300);
    assert(s.showOverlay && s.activeKey == TriggerKey::Func && s.holdPercent == 30);
    s = trigger.sample(false, false, 2500);
    assert(s.action == HoldAction::None);
    trigger.sample(false, false, 2560);
    assert(trigger.allReleased(2560));

    // 3. Long press on START (>= 1000 ms) activates with TriggerKey::Start.
    trigger.sample(false, true, 3000);
    trigger.sample(false, true, 3040);
    s = trigger.sample(false, true, 3600);
    assert(s.showOverlay && s.activeKey == TriggerKey::Start && s.holdPercent == 60);
    s = trigger.sample(false, true, 4000);
    assert(s.action == HoldAction::Activate && s.activeKey == TriggerKey::Start);
    assert(trigger.sample(false, true, 4300).action == HoldAction::None);
    assert(!trigger.allReleased(4300));
    trigger.sample(false, false, 4400);
    assert(!trigger.allReleased(4420));
    trigger.sample(false, false, 4460);
    assert(trigger.allReleased(4460));

    // 4. Long press on FUNC (>= 1000 ms) activates with TriggerKey::Func.
    trigger.sample(true, false, 5000);
    trigger.sample(true, false, 5040);
    s = trigger.sample(true, false, 6000);
    assert(s.action == HoldAction::Activate && s.activeKey == TriggerKey::Func);
    trigger.sample(false, false, 6100);
    trigger.sample(false, false, 6160);
    assert(trigger.allReleased(6160));
}

static void testButtonCoverage() {
    NullPeratorCoverage cov;
    // All 9 buttons one by one.
    cov.sample(0);
    for (int i = 0; i < BtnCount; ++i) {
        const uint64_t bit = 1ULL << i;
        assert(cov.sample(bit) == bit);
        assert(cov.count() == i); // Not done until released.
        cov.sample(0);
        assert(cov.count() == i + 1);
    }
    assert(cov.complete());
}

static void feedNoise(MicClickDetector& det, int64_t& tMs, int windows, int amp) {
    std::vector<int16_t> buf(kMicWindowFrames);
    for (int w = 0; w < windows; ++w) {
        for (int i = 0; i < kMicWindowFrames; ++i) {
            buf[i] = static_cast<int16_t>(((i * 37 + w * 13) % 7 - 3) * amp);
        }
        tMs += kMicWindowMs;
        det.sample(buf.data(), kMicWindowFrames, tMs);
    }
}

static void feedClick(MicClickDetector& det, int64_t& tMs, int clickAmp) {
    std::vector<int16_t> buf(kMicWindowFrames);
    for (int i = 0; i < kMicWindowFrames; ++i) {
        const double env = std::exp(-static_cast<double>(i) / 40.0);
        const double wave = std::sin(static_cast<double>(i) * 0.45);
        buf[i] = static_cast<int16_t>(clickAmp * env * wave);
    }
    tMs += kMicWindowMs;
    det.sample(buf.data(), kMicWindowFrames, tMs);
}

static void testMicClickDetector() {
    // 1. Valid clicks pass after 3 detections (even moderate clicks from distant keys).
    MicClickDetector det;
    det.reset(1);
    int64_t t = 0;
    for (int k = 0; k < 3; ++k) {
        feedNoise(det, t, 16, 6); // 128 ms quiet baseline
        const int64_t pressAt = t;
        feedClick(det, t, 600);
        feedNoise(det, t, 12, 6); // 96 ms post baseline
        det.press(pressAt);
    }
    assert(det.progress.attempts == 3);
    assert(det.progress.clicks >= 3);
    assert(det.progress.strong);

    // 1b. Direct tap/voice burst passes even without a button press.
    MicClickDetector voice;
    voice.reset(10);
    t = 0;
    feedNoise(voice, t, 16, 6);
    for (int k = 0; k < 3; ++k) {
        feedClick(voice, t, 2400);
        feedNoise(voice, t, 26, 6); // > 180 ms cooldown
    }
    assert(voice.progress.clicks >= 3);
    assert(voice.progress.strong);

    // 2. Flat DC silence fails with zero clicks and low span.
    MicClickDetector flat;
    flat.reset(2);
    t = 0;
    std::vector<int16_t> dc(kMicWindowFrames, 500);
    for (int k = 0; k < 3; ++k) {
        for (int w = 0; w < 16; ++w) {
            t += kMicWindowMs;
            flat.sample(dc.data(), kMicWindowFrames, t);
        }
        const int64_t pressAt = t;
        for (int w = 0; w < 14; ++w) {
            t += kMicWindowMs;
            flat.sample(dc.data(), kMicWindowFrames, t);
        }
        flat.press(pressAt);
    }
    assert(flat.progress.attempts == 3);
    assert(flat.progress.clicks == 0);
    assert(flat.progress.strongestSpan == 0);

    // 3. Steady loud hum without transient produces 0 clicks.
    MicClickDetector hum;
    hum.reset(3);
    t = 0;
    for (int k = 0; k < 3; ++k) {
        feedNoise(hum, t, 16, 400);
        const int64_t pressAt = t;
        feedNoise(hum, t, 14, 400);
        hum.press(pressAt);
    }
    assert(hum.progress.attempts == 3);
    assert(hum.progress.clicks == 0);
}

static void testStereoChimeAndTestRun() {
    StereoChimeSynth synth;
    std::vector<int16_t> buf(256 * 2, 0);

    // 1. AlternatingLR starts on Left channel (right must be silent).
    char ch = synth.render(buf.data(), 256, StereoChimeSynth::ChannelMode::AlternatingLR);
    assert(ch == 'L');
    int maxL = 0, maxR = 0;
    for (int i = 0; i < 256; ++i) {
        maxL = std::max(maxL, std::abs(static_cast<int>(buf[2 * i])));
        maxR = std::max(maxR, std::abs(static_cast<int>(buf[2 * i + 1])));
    }
    assert(maxL > 500 && maxR == 0);

    // 2. Advance past half cycle into Right channel (left must be silent).
    int frames = 256;
    while (frames < StereoChimeSynth::kHalfCycleFrames + 512) {
        ch = synth.render(buf.data(), 256, StereoChimeSynth::ChannelMode::AlternatingLR);
        frames += 256;
    }
    assert(ch == 'R');
    maxL = 0;
    maxR = 0;
    for (int i = 0; i < 256; ++i) {
        maxL = std::max(maxL, std::abs(static_cast<int>(buf[2 * i])));
        maxR = std::max(maxR, std::abs(static_cast<int>(buf[2 * i + 1])));
    }
    assert(maxL == 0 && maxR > 500);

    // 3. TestRun requires all 6 auto tests to pass before passed() is true.
    TestRun run;
    assert(run.start(kAllTestsMask));
    assert(!run.passed());
    for (int i = 0; i < TestCount - 1; ++i) {
        assert(run.judgeAutomatic(static_cast<TestId>(i), true));
        assert(!run.passed());
    }
    assert(run.judgeAutomatic(static_cast<TestId>(TestCount - 1), true));
    assert(run.passed());
    assert(run.passedCount() == TestCount);
}

int main() {
    testDualHoldTrigger();
    testButtonCoverage();
    testMicClickDetector();
    testStereoChimeAndTestRun();
    std::puts("PASS: NullPerator factory core C++ unit tests");
    return 0;
}
