#include "audio_capture.h"
#include "audio/audio.h"
#include "board/pins.h"
#include "system/system.h"
#include "test_tone.h"

#include <algorithm>
#include <atomic>
#include <driver/i2c_master.h>
#include <driver/i2s_std.h>
#include <esp_timer.h>
#include <freertos/FreeRTOS.h>
#include <freertos/queue.h>
#include <freertos/semphr.h>
#include <freertos/task.h>

namespace npfactory {

namespace {

constexpr uint32_t kModeMask = 1U;
constexpr uint32_t kModeIdle = 0U;
constexpr uint32_t kModeListen = 1U;
constexpr uint8_t kEs8389RegPga2Gain = 0x73;
// INPUT1 single-ended (0x50) + ES8389_MIC_GAIN_30_5DB (0x0A) for crisp switch click & voice SNR.
constexpr uint8_t kOnboardMicPga2Boost = 0x5A;

struct MicPressEvent {
    uint32_t request;
    int64_t atMs;
};

SemaphoreHandle_t gCodecMutex = nullptr;
std::atomic<uint32_t> gRxRequest{kModeIdle};
std::atomic<uint32_t> gRxRunning{kModeIdle};
std::atomic<uint8_t> gOutRequested{static_cast<uint8_t>(AudioOutputRoute::Off)};
std::atomic<uint8_t> gOutActive{static_cast<uint8_t>(AudioOutputRoute::Off)};
std::atomic<bool> gHeadphoneInserted{false};
std::atomic<bool> gPlaying{false};
std::atomic<char> gActiveChannel{' '};
std::atomic<uint8_t> gRequestedVolume{78};
std::atomic<uint8_t> gAppliedVolume{255};
std::atomic<bool> gStopping{false};

QueueHandle_t gPressQueue = nullptr;
QueueHandle_t gProgressQueue = nullptr;
int64_t gLastPressMs = 0;

int64_t nowMs() { return esp_timer_get_time() / 1000; }

void boostOnboardMicPga() {
    auto bus = NullperatorHAL::System::GetI2CBus();
    if (!bus) return;
    const i2c_device_config_t cfg = {
        .dev_addr_length = I2C_ADDR_BIT_LEN_7,
        .device_address = ES8389_ADDR,
        .scl_speed_hz = 400000,
        .scl_wait_us = 0,
        .flags = {},
    };
    i2c_master_dev_handle_t dev = nullptr;
    if (i2c_master_bus_add_device(bus, &cfg, &dev) == ESP_OK && dev) {
        const uint8_t cmd[2] = {kEs8389RegPga2Gain, kOnboardMicPga2Boost};
        (void)i2c_master_transmit(dev, cmd, sizeof(cmd), 40);
        (void)i2c_master_bus_rm_device(dev);
    }
}

bool enableOnboardMic(i2s_chan_handle_t& rx, bool& rxEnabled) {
    rx = NullperatorHAL::Audio::GetRxChannel();
    if (!rx) return false;
    if (xSemaphoreTake(gCodecMutex, pdMS_TO_TICKS(200)) != pdTRUE) return false;
    bool ok = false;
    if (rxEnabled) {
        (void)i2s_channel_disable(rx);
        rxEnabled = false;
    }
    if (NullperatorHAL::Audio::SetInputMode(NullperatorHAL::Audio::INPUT_ONBOARD_MIC) == ESP_OK) {
        boostOnboardMicPga();
        if (i2s_channel_enable(rx) == ESP_OK) {
            rxEnabled = true;
            ok = true;
        }
    }
    xSemaphoreGive(gCodecMutex);
    return ok;
}

void disableOnboardMic(i2s_chan_handle_t rx, bool& rxEnabled) {
    if (xSemaphoreTake(gCodecMutex, pdMS_TO_TICKS(200)) != pdTRUE) return;
    if (rx && rxEnabled) {
        (void)i2s_channel_disable(rx);
        rxEnabled = false;
    }
    (void)NullperatorHAL::Audio::SetInputMode(NullperatorHAL::Audio::INPUT_OFF);
    xSemaphoreGive(gCodecMutex);
}

bool applyOutputRoute(AudioOutputRoute route) {
    if (xSemaphoreTake(gCodecMutex, pdMS_TO_TICKS(200)) != pdTRUE) return false;
    NullperatorHAL::Audio::OutputMode_t halMode = NullperatorHAL::Audio::OUTPUT_OFF;
    if (route == AudioOutputRoute::Speaker) halMode = NullperatorHAL::Audio::OUTPUT_SPEAKER;
    else if (route == AudioOutputRoute::Headphone) halMode = NullperatorHAL::Audio::OUTPUT_HEADPHONE;
    const esp_err_t ret = NullperatorHAL::Audio::SetOutputMode(halMode);
    if (ret == ESP_OK && NullperatorHAL::Audio::GetInputMode() == NullperatorHAL::Audio::INPUT_ONBOARD_MIC) {
        boostOnboardMicPga();
    }
    if (ret == ESP_OK && route != AudioOutputRoute::Off) {
        const uint8_t vol = gRequestedVolume.load(std::memory_order_acquire);
        if (NullperatorHAL::Audio::SetVolume(vol) == ESP_OK) {
            gAppliedVolume.store(vol, std::memory_order_release);
        }
    }
    xSemaphoreGive(gCodecMutex);
    return ret == ESP_OK;
}

} // namespace

bool AudioCapture::start() {
    if (!gCodecMutex) gCodecMutex = xSemaphoreCreateMutex();
    if (!gCodecMutex) return false;
    if (NullperatorHAL::Audio::Init() != ESP_OK) {
        available_ = false;
        return false;
    }
    // Exercise shared 3.5mm audio mux switch pin (PCA9555 P09) cleanly during init, then restore safe output mode.
    (void)NullperatorHAL::System::WriteIOExpanderPin(PCA_AUDIO_MUX_SEL, true);
    vTaskDelay(pdMS_TO_TICKS(5));
    (void)NullperatorHAL::System::WriteIOExpanderPin(PCA_AUDIO_MUX_SEL, false);

    gStopping.store(false, std::memory_order_release);
    gPressQueue = xQueueCreate(16, sizeof(MicPressEvent));
    gProgressQueue = xQueueCreate(1, sizeof(MicProgress));
    if (!gPressQueue || !gProgressQueue) {
        available_ = false;
        return false;
    }
    const bool rxOk =
        xTaskCreatePinnedToCore(rxTaskEntry, "np_factory_mic", 6144, this, 6, nullptr, 1) == pdPASS;
    const bool txOk =
        xTaskCreatePinnedToCore(txTaskEntry, "np_factory_spk", 4096, this, 5, nullptr, 1) == pdPASS;
    available_ = rxOk && txOk;
    return available_;
}

void AudioCapture::stopAll() {
    gStopping.store(true, std::memory_order_release);
    setOutputRoute(AudioOutputRoute::Off, false);
    setListening(false, false);
}

void AudioCapture::setListening(bool enabled, bool forceReset) {
    const uint32_t targetMode = enabled ? kModeListen : kModeIdle;
    const uint32_t prev = gRxRequest.load(std::memory_order_acquire);
    if (!forceReset && (prev & kModeMask) == targetMode) return;
    if (targetMode == kModeListen) {
        gLastPressMs = 0;
        if (gPressQueue) xQueueReset(gPressQueue);
    }
    const uint32_t nextGen = ((prev & ~kModeMask) + (kModeMask + 1U)) | targetMode;
    gRxRequest.store(nextGen, std::memory_order_release);
}

void AudioCapture::setOutputRoute(AudioOutputRoute route, bool headphoneInserted) {
    gHeadphoneInserted.store(headphoneInserted, std::memory_order_release);
    gOutRequested.store(static_cast<uint8_t>(route), std::memory_order_release);
}

void AudioCapture::setVolume(uint8_t volume) {
    gRequestedVolume.store(std::min<uint8_t>(volume, 100), std::memory_order_release);
}

void AudioCapture::notifyButtonPress(int64_t pressMs) {
    if (!available_ || !gPressQueue) return;
    const uint32_t req = gRxRequest.load(std::memory_order_acquire);
    if ((req & kModeMask) != kModeListen) return;
    if (gRxRunning.load(std::memory_order_acquire) != req) return;
    if (pressMs - gLastPressMs < kMicPressSpacingMs) return;
    MicPressEvent ev{req, pressMs};
    if (xQueueSend(gPressQueue, &ev, 0) == pdTRUE) {
        gLastPressMs = pressMs;
    }
}

bool AudioCapture::pollProgress(MicProgress& outProgress) const {
    if (!gProgressQueue) return false;
    MicProgress latest{};
    if (xQueuePeek(gProgressQueue, &latest, 0) != pdTRUE) return false;
    if (latest.request != gRxRequest.load(std::memory_order_acquire)) return false;
    outProgress = latest;
    return true;
}

AudioOutputStatus AudioCapture::outputStatus() const {
    AudioOutputStatus st{};
    st.route = static_cast<AudioOutputRoute>(gOutActive.load(std::memory_order_acquire));
    st.playing = gPlaying.load(std::memory_order_acquire);
    st.headphoneInserted = gHeadphoneInserted.load(std::memory_order_acquire);
    st.activeChannel = gActiveChannel.load(std::memory_order_acquire);
    st.volume = gRequestedVolume.load(std::memory_order_acquire);
    return st;
}

bool AudioCapture::isListening() const {
    return (gRxRequest.load(std::memory_order_acquire) & kModeMask) == kModeListen;
}

uint32_t AudioCapture::currentRequest() const {
    return gRxRequest.load(std::memory_order_acquire);
}

void AudioCapture::rxTaskEntry(void* arg) {
    static_cast<AudioCapture*>(arg)->rxTaskLoop();
}

void AudioCapture::txTaskEntry(void* arg) {
    static_cast<AudioCapture*>(arg)->txTaskLoop();
}

void AudioCapture::rxTaskLoop() {
    i2s_chan_handle_t rx = nullptr;
    bool rxEnabled = false;
    bool captureError = false;
    uint32_t activeReq = kModeIdle;
    int timeouts = 0;
    int16_t block[kMicWindowFrames * 2] = {};
    MicClickDetector detector{};
    MicPressEvent pendingPress{};

    for (;;) {
        if (gStopping.load(std::memory_order_acquire)) {
            disableOnboardMic(rx, rxEnabled);
            vTaskDelay(pdMS_TO_TICKS(20));
            continue;
        }
        const uint32_t nextReq = gRxRequest.load(std::memory_order_acquire);
        if (nextReq != activeReq) {
            gRxRunning.store(kModeIdle, std::memory_order_release);
            disableOnboardMic(rx, rxEnabled);
            activeReq = nextReq;
            timeouts = 0;
            captureError = false;
            pendingPress = {};
            detector.reset(activeReq);
            if ((activeReq & kModeMask) == kModeListen) {
                captureError = !enableOnboardMic(rx, rxEnabled);
                detector.progress.error = captureError;
                xQueueOverwrite(gProgressQueue, &detector.progress);
            }
            gRxRunning.store(activeReq, std::memory_order_release);
        }

        if ((activeReq & kModeMask) != kModeListen || captureError || !rxEnabled) {
            vTaskDelay(pdMS_TO_TICKS(10));
            continue;
        }

        size_t got = 0;
        const esp_err_t ret = i2s_channel_read(
            rx, block, sizeof(block), &got, pdMS_TO_TICKS(40));
        if (ret != ESP_OK || got != sizeof(block)) {
            if (++timeouts > 30) {
                captureError = true;
                detector.progress.error = true;
                xQueueOverwrite(gProgressQueue, &detector.progress);
            }
            continue;
        }
        timeouts = 0;

        const int64_t end = nowMs();
        detector.sample(block, kMicWindowFrames, end - kMicWindowMs);
        detector.sample(block + kMicWindowFrames, kMicWindowFrames, end);

        for (;;) {
            if (!pendingPress.atMs && xQueueReceive(gPressQueue, &pendingPress, 0) != pdTRUE) {
                break;
            }
            if (pendingPress.request == activeReq) {
                if (end < pendingPress.atMs + kMicAfterMs) {
                    break;
                }
                detector.press(pendingPress.atMs);
            }
            pendingPress = {};
            if (gRxRequest.load(std::memory_order_acquire) != activeReq) {
                break;
            }
        }

        xQueueOverwrite(gProgressQueue, &detector.progress);
    }
}

void AudioCapture::txTaskLoop() {
    constexpr int kTxFrames = 256;
    int16_t stereoBuf[kTxFrames * 2] = {};
    StereoChimeSynth synth{};
    i2s_chan_handle_t tx = NullperatorHAL::Audio::GetTxChannel();
    auto activeRoute = AudioOutputRoute::Off;

    for (;;) {
        const auto target = gStopping.load(std::memory_order_acquire)
                                ? AudioOutputRoute::Off
                                : static_cast<AudioOutputRoute>(gOutRequested.load(std::memory_order_acquire));
        if (target != activeRoute) {
            if (applyOutputRoute(target)) {
                activeRoute = target;
                gOutActive.store(static_cast<uint8_t>(activeRoute), std::memory_order_release);
                if (activeRoute == AudioOutputRoute::Off) {
                    gPlaying.store(false, std::memory_order_release);
                    gActiveChannel.store(' ', std::memory_order_release);
                    synth.reset();
                }
            }
        }

        if (activeRoute == AudioOutputRoute::Off || !tx) {
            vTaskDelay(pdMS_TO_TICKS(15));
            continue;
        }

        const uint8_t reqVol = gRequestedVolume.load(std::memory_order_acquire);
        if (reqVol != gAppliedVolume.load(std::memory_order_acquire)) {
            if (xSemaphoreTake(gCodecMutex, pdMS_TO_TICKS(50)) == pdTRUE) {
                if (NullperatorHAL::Audio::SetVolume(reqVol) == ESP_OK) {
                    gAppliedVolume.store(reqVol, std::memory_order_release);
                }
                xSemaphoreGive(gCodecMutex);
            }
        }

        const auto mode = (activeRoute == AudioOutputRoute::Headphone)
                              ? StereoChimeSynth::ChannelMode::AlternatingLR
                              : StereoChimeSynth::ChannelMode::Both;
        const char ch = synth.render(stereoBuf, kTxFrames, mode);
        size_t written = 0;
        if (i2s_channel_write(tx, stereoBuf, sizeof(stereoBuf), &written, pdMS_TO_TICKS(60)) == ESP_OK &&
            written == sizeof(stereoBuf)) {
            gPlaying.store(true, std::memory_order_release);
            gActiveChannel.store(ch, std::memory_order_release);
        } else {
            gPlaying.store(false, std::memory_order_release);
        }
    }
}

} // namespace npfactory
