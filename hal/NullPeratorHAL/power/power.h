#pragma once

#include "esp_err.h"
#include <cstdint>

namespace NullperatorHAL::Power {
esp_err_t Init();
// Filtered, shared 1 Hz sample. A failed ADC/calibration read returns zero.
float GetBatteryVoltage();
uint8_t GetBatteryPercentage();
// Reads a coherent pair; output arguments are unchanged if sampling fails.
bool ReadBatteryState(float &voltage, uint8_t &percentage);
// Returns false for an unavailable sample; charging is unchanged on failure.
bool ReadChargingState(bool &charging);
// Compatibility helper: an unavailable sample never reports charging.
bool IsCharging();
} // namespace NullperatorHAL::Power
