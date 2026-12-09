#pragma once

#include "activation.h"
#include "audio_capture.h"
#include "imu_test.h"
#include "mic_click.h"
#include "midi_test.h"
#include "power_test.h"
#include "psram_test.h"
#include "sd_test.h"
#include "test_core.h"
#include "wifi_test.h"
#include <cJSON.h>
#include <cstdint>

namespace npfactory {

struct ProtocolCallbacks {
    void (*onHello)(void* ctx) = nullptr;
    void (*onStart)(const char* session, uint16_t mask, void* ctx) = nullptr;
    void (*onStatus)(void* ctx) = nullptr;
    void (*onSelect)(int test, void* ctx) = nullptr;
    void (*onNext)(void* ctx) = nullptr;
    void (*onRetry)(int test, void* ctx) = nullptr;
    void (*onVolume)(uint8_t volume, void* ctx) = nullptr;
    void (*onResult)(int test, bool pass, void* ctx) = nullptr;
    void (*onFinish)(void* ctx) = nullptr;
    void* ctx = nullptr;
};

struct StateSnapshot {
    const char* session = "";
    const TestRun* run = nullptr;
    uint64_t buttonsDown = 0;
    uint64_t buttonsDone = 0;
    int buttonCount = 0;
    MicProgress mic{};
    bool micListening = false;
    const char* micOutcome = "";
    AudioOutputStatus audio{};
    MidiStatus midi{};
    SdCardStatus sd{};
    PowerStatus power{};
    ImuStatus imu{};
    WifiStatus wifi{};
    PsramStatus psram{};
    HoldSnapshot hold{};
    bool launcherBootReady = false;
};

class FactoryProtocol {
public:
    bool init();
    bool isOk() const { return usbOk_; }

    void sendHello(const char* deviceMac, const char* firmwareVersion,
                   const FlashInfo& flash, bool launcherBootReady);
    void sendStarted(const char* session);
    void sendState(const StateSnapshot& snap);
    void sendResultAck(const char* session, int test, bool pass);
    void sendInstalling(const char* session, TriggerKey key, int64_t holdMs);
    void sendFinished(const char* session, bool onDeviceInstall, bool physical,
                      TriggerKey key, bool installationOnly, bool launcherReady,
                      const char* detail);

    void poll(const char* currentSession, bool busyActivating,
              const ProtocolCallbacks& cbs);

    static const char* micDetailText(int8_t verdict, const char* outcome,
                                     bool listening, bool buttonsComplete);

private:
    void sendJson(cJSON* msg);
    void handleCommand(cJSON* msg, const char* currentSession,
                       bool busyActivating, const ProtocolCallbacks& cbs);

    bool usbOk_ = false;
    char lineBuf_[2048] = {};
    size_t lineUsed_ = 0;
    bool dropping_ = false;
};

} // namespace npfactory
