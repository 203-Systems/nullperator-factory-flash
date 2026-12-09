#pragma once

#include "mic_click.h"
#include <cstdint>

namespace npfactory {

enum class AudioOutputRoute : uint8_t {
    Off = 0,
    Speaker = 1,
    Headphone = 2,
};

struct AudioOutputStatus {
    AudioOutputRoute route = AudioOutputRoute::Off;
    bool playing = false;
    bool headphoneInserted = false;
    char activeChannel = ' '; // 'L', 'R', 'B', or ' '
    uint8_t volume = 78;
};

class AudioCapture {
public:
    bool start();
    void stopAll();
    void setListening(bool enabled, bool forceReset = false);
    void setOutputRoute(AudioOutputRoute route, bool headphoneInserted);
    void setVolume(uint8_t volume);
    void notifyButtonPress(int64_t nowMs);
    bool pollProgress(MicProgress& outProgress) const;
    AudioOutputStatus outputStatus() const;
    bool isAvailable() const { return available_; }
    bool isListening() const;
    uint32_t currentRequest() const;

private:
    static void rxTaskEntry(void* arg);
    static void txTaskEntry(void* arg);
    void rxTaskLoop();
    void txTaskLoop();

    bool available_ = false;
};

} // namespace npfactory
