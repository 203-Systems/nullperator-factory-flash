#pragma once

#include <cstdint>

namespace npfactory {

enum class ChargeStatus : uint8_t {
    Unknown = 0,
    Idle = 1,
    Charging = 2,
    Full = 3,
};

inline constexpr const char* chargeStatusName(ChargeStatus st) {
    switch (st) {
    case ChargeStatus::Charging: return "charging";
    case ChargeStatus::Full: return "full";
    case ChargeStatus::Idle: return "idle";
    default: return "unknown";
    }
}

struct PowerStatus {
    bool initialized = false;
    bool voltageValid = false;
    float voltageV = 0.0f;
    uint8_t percent = 0;
    ChargeStatus charge = ChargeStatus::Unknown;
    bool passed = false;
    bool failed = false;
    const char* reason = "";
};

class PowerBatteryTest {
public:
    bool init();
    void reset();
    void poll(int64_t nowMs);
    PowerStatus status() const { return status_; }

private:
    PowerStatus status_{};
    int64_t lastSampleMs_ = -1000;
    uint32_t faultStreak_ = 0;
};

} // namespace npfactory
