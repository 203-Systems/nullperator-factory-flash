#pragma once

#include <cstddef>
#include <cstdint>

namespace npfactory {

inline constexpr const char* kProductName = "NullPeratorFactoryTest";
inline constexpr const char* kProtocolVersion = "1";
inline constexpr const char* kBoardId = "nullperator";
inline constexpr const char* kHardwareRevision = "v4-es8389-lcdrst0-phonedet9";
inline constexpr const char* kSerialPrefix = "NPFT ";
inline constexpr const char* kLauncherProjectName = "launcher203";
inline constexpr const char* kFactoryPartitionLabel = "factory_test";
inline constexpr const char* kProductPartitionLabel = "nullperator";

inline constexpr uint32_t kRequiredFlashBytes = 16U * 1024U * 1024U;
inline constexpr uint32_t kRequiredPsramBytes = 8U * 1024U * 1024U;
inline constexpr uint32_t kLauncherOffset = 0x10000U;
inline constexpr uint32_t kLauncherSize = 0x180000U;
inline constexpr uint32_t kProductAppOffset = 0x1A0000U;
inline constexpr uint32_t kFactoryAppOffset = 0x700000U;
inline constexpr uint32_t kFactoryAppSize = 0x180000U;

inline constexpr int kDisplayWidth = 240;
inline constexpr int kDisplayHeight = 240;

inline constexpr int kAudioSampleRate = 44100;
inline constexpr int kFinishHoldMs = 1000;
inline constexpr bool kFinishUseFuncKey = false;
inline constexpr bool kFinishUseStartKey = true;
inline constexpr int kOverlayHoldDelayMs = 180;
inline constexpr int kDebounceMs = 30;
inline constexpr int kReleaseQuietMs = 50;

// Battery voltage & charger thresholds (USB-C plugged in during factory test).
inline constexpr float kBatteryMinValidV = 2.80f;
inline constexpr float kBatteryMaxValidV = 4.45f;

// IMU (LSM6DS3TR-C) gravity sanity window (g) & dynamic gyro response threshold (dps).
inline constexpr float kImuMinGravityG = 0.55f;
inline constexpr float kImuMaxGravityG = 1.55f;
inline constexpr float kImuMinMotionDps = 25.0f;

// Wi-Fi RF scan sanity threshold.
inline constexpr int kWifiMinRssiDbm = -90;

} // namespace npfactory
