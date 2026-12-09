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
#include <cstdint>

namespace npfactory {

struct UiState {
    const char* deviceMac = "";
    const char* firmwareVersion = "";
    const TestRun* run = nullptr;
    uint64_t buttonsDown = 0;
    uint64_t buttonsDone = 0;
    int buttonCount = 0;
    MicProgress mic{};
    bool micListening = false;
    const char* micReason = "";
    AudioOutputStatus audio{};
    MidiStatus midi{};
    SdCardStatus sd{};
    PowerStatus power{};
    ImuStatus imu{};
    WifiStatus wifi{};
    PsramStatus psram{};
    InstallStage installStage = InstallStage::Idle;
    HoldSnapshot hold{};
    TriggerKey activatedBy = TriggerKey::None;
    int64_t nowMs = 0;
};

class DisplayUi {
public:
    bool init();
    bool render(const UiState& state);
    bool isOk() const { return ok_; }

private:
    bool present();
    void fill(uint16_t color);
    void rect(int x, int y, int w, int h, uint16_t color);
    void frameRect(int x, int y, int w, int h, uint16_t color);
    void ascii(int x, int y, const char* text, uint16_t color, int scale = 1);
    void cnText(int x, int y, const char* utf8, uint16_t color, int scale = 1);
    void drawMiniCard(int x, int y, int w, int h, int8_t verdict,
                      const char* titleCn, const char* valueAscii, bool valueIsCn = false);
    void drawButtonBox(int x, int y, int w, int h, const char* label,
                       bool down, bool done, bool finishKey);
    void renderOverlay(const UiState& state);

    bool ok_ = false;
    uint16_t* canvas_ = nullptr;
    uint16_t* stripe_ = nullptr;
    void* frameDoneSem_ = nullptr;
};

} // namespace npfactory
