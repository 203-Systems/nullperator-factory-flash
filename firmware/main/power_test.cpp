#include "power_test.h"
#include "board/pins.h"
#include "factory_config.h"
#include "power/power.h"
#include "system/system.h"

namespace npfactory {

bool PowerBatteryTest::init() {
    status_ = {};
    status_.initialized = (NullperatorHAL::Power::Init() == ESP_OK);
    lastSampleMs_ = -1000;
    return status_.initialized;
}

void PowerBatteryTest::reset() {
    const bool ok = status_.initialized;
    status_ = {};
    status_.initialized = ok;
    lastSampleMs_ = -1000;
}

void PowerBatteryTest::poll(int64_t nowMs) {
    if (!status_.initialized) return;
    if (nowMs - lastSampleMs_ < 250) return;
    lastSampleMs_ = nowMs;

    float v = 0.0f;
    uint8_t pct = 0;
    if (NullperatorHAL::Power::ReadBatteryState(v, pct)) {
        status_.voltageValid = true;
        status_.voltageV = v;
        status_.percent = pct;
    }

    uint16_t raw = 0;
    if (NullperatorHAL::System::ReadIOExpanderChecked(raw)) {
        // LGS4084H CHRG (bit 2) and FULL (bit 3) are active-low; both low is invalid.
        const bool chrg = (raw & (1U << PCA_BTN_CHRG)) == 0;
        const bool full = (raw & (1U << PCA_BTN_FULL)) == 0;
        if (chrg && full) status_.charge = ChargeStatus::Unknown;
        else if (chrg) status_.charge = ChargeStatus::Charging;
        else if (full) status_.charge = ChargeStatus::Full;
        else status_.charge = ChargeStatus::Idle;
    } else {
        status_.charge = ChargeStatus::Unknown;
    }

    const bool voltageInRange =
        status_.voltageValid &&
        status_.voltageV >= kBatteryMinValidV &&
        status_.voltageV <= kBatteryMaxValidV;
    const bool chargerActive =
        (status_.charge == ChargeStatus::Charging || status_.charge == ChargeStatus::Full);

    if (voltageInRange && chargerActive) {
        status_.passed = true;
    }
}

} // namespace npfactory
