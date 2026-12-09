#include "imu_test.h"
#include "factory_config.h"
#include "system/system.h"

#include <cmath>
#include <driver/i2c_master.h>

namespace npfactory {

namespace {
constexpr uint8_t kRegWhoAmI = 0x0F;
constexpr uint8_t kExpectedWhoAmI = 0x6A;
constexpr uint8_t kRegCtrl1Xl = 0x10;
constexpr uint8_t kRegCtrl2G = 0x11;
constexpr uint8_t kRegCtrl3C = 0x12;
constexpr uint8_t kRegOutXLG = 0x22;

// Full scale: ±2g -> 0.061 mg/LSB; ±250 dps -> 8.75 mdps/LSB.
constexpr float kAccelLsbToG = 0.000061f;
constexpr float kGyroLsbToDps = 0.00875f;
} // namespace

bool ImuSensorTest::writeReg(uint8_t reg, uint8_t val) {
    if (!devHandle_) return false;
    const uint8_t buf[2] = {reg, val};
    return i2c_master_transmit(
               static_cast<i2c_master_dev_handle_t>(devHandle_),
               buf, sizeof(buf), 50) == ESP_OK;
}

bool ImuSensorTest::readRegs(uint8_t startReg, uint8_t* buf, size_t len) {
    if (!devHandle_ || !buf || len == 0) return false;
    return i2c_master_transmit_receive(
               static_cast<i2c_master_dev_handle_t>(devHandle_),
               &startReg, 1, buf, len, 50) == ESP_OK;
}

bool ImuSensorTest::init() {
    status_ = {};
    readErrors_ = 0;
    lastSampleMs_ = 0;

    i2c_master_bus_handle_t bus = NullperatorHAL::System::GetI2CBus();
    if (!bus) {
        status_.failed = true;
        status_.reason = "no_i2c_bus";
        return false;
    }

    constexpr uint8_t kAddrs[] = {0x6A, 0x6B};
    for (uint8_t addr : kAddrs) {
        if (i2c_master_probe(bus, addr, 40) != ESP_OK) continue;
        const i2c_device_config_t cfg = {
            .dev_addr_length = I2C_ADDR_BIT_LEN_7,
            .device_address = addr,
            .scl_speed_hz = 400000,
            .scl_wait_us = 0,
            .flags = {},
        };
        i2c_master_dev_handle_t dev = nullptr;
        if (i2c_master_bus_add_device(bus, &cfg, &dev) != ESP_OK) continue;
        devHandle_ = dev;

        uint8_t who = 0;
        if (readRegs(kRegWhoAmI, &who, 1) && who == kExpectedWhoAmI) {
            status_.present = true;
            status_.address = addr;
            status_.whoAmI = who;
            // BDU=1, IF_INC=1; Accel 104 Hz ±2g; Gyro 104 Hz ±250 dps.
            const bool cfgOk = writeReg(kRegCtrl3C, 0x44) &&
                               writeReg(kRegCtrl1Xl, 0x40) &&
                               writeReg(kRegCtrl2G, 0x40);
            if (!cfgOk) {
                status_.failed = true;
                status_.reason = "config_error";
                return false;
            }
            return true;
        }
        status_.whoAmI = who;
        i2c_master_bus_rm_device(dev);
        devHandle_ = nullptr;
    }

    status_.failed = true;
    status_.reason = "not_found";
    return false;
}

void ImuSensorTest::reset() {
    status_.passed = false;
    status_.gravityOk = false;
    status_.motionOk = false;
    status_.peakGyroDps = 0.0f;
    status_.validSamples = 0;
    readErrors_ = 0;
    if (!status_.present) {
        status_.failed = true;
        status_.reason = "not_found";
    } else {
        status_.failed = false;
        status_.reason = "move_device";
    }
}

void ImuSensorTest::poll(int64_t nowMs) {
    if (!status_.present || !devHandle_) return;
    if (nowMs - lastSampleMs_ < 80) return;
    lastSampleMs_ = nowMs;

    uint8_t raw[12] = {};
    if (!readRegs(kRegOutXLG, raw, sizeof(raw))) {
        if (++readErrors_ >= 5 && !status_.passed) {
            status_.failed = true;
            status_.reason = "read_error";
        }
        return;
    }
    readErrors_ = 0;

    auto i16 = [&](int idx) -> int16_t {
        return static_cast<int16_t>(static_cast<uint16_t>(raw[idx]) |
                                    (static_cast<uint16_t>(raw[idx + 1]) << 8));
    };

    const int16_t gx = i16(0), gy = i16(2), gz = i16(4);
    const int16_t ax = i16(6), ay = i16(8), az = i16(10);

    // Reject all-zero or all-0xFFFF stuck I2C frames.
    const bool allZero = (gx == 0 && gy == 0 && gz == 0 && ax == 0 && ay == 0 && az == 0);
    const bool allOnes = (gx == -1 && gy == -1 && gz == -1 && ax == -1 && ay == -1 && az == -1);
    if (allZero || allOnes) return;

    status_.gxDps = gx * kGyroLsbToDps;
    status_.gyDps = gy * kGyroLsbToDps;
    status_.gzDps = gz * kGyroLsbToDps;
    status_.axG = ax * kAccelLsbToG;
    status_.ayG = ay * kAccelLsbToG;
    status_.azG = az * kAccelLsbToG;

    status_.accelNormG = std::sqrt(status_.axG * status_.axG +
                                   status_.ayG * status_.ayG +
                                   status_.azG * status_.azG);
    status_.gyroNormDps = std::sqrt(status_.gxDps * status_.gxDps +
                                    status_.gyDps * status_.gyDps +
                                    status_.gzDps * status_.gzDps);

    const bool gravitySane =
        status_.accelNormG >= kImuMinGravityG && status_.accelNormG <= kImuMaxGravityG;
    const bool gyroSane = status_.gyroNormDps < 500.0f;

    if (gyroSane && status_.gyroNormDps > status_.peakGyroDps) {
        status_.peakGyroDps = status_.gyroNormDps;
    }
    if (gyroSane && status_.peakGyroDps >= kImuMinMotionDps) {
        status_.motionOk = true;
    }

    if (gravitySane && gyroSane) {
        ++status_.validSamples;
        if (status_.validSamples >= 3) {
            status_.gravityOk = true;
        }
    }

    if (status_.gravityOk && status_.motionOk && !status_.passed) {
        status_.passed = true;
        status_.failed = false;
        status_.reason = "verified";
    } else if (!status_.passed && !status_.failed && status_.gravityOk && !status_.motionOk) {
        status_.reason = "move_device";
    }
}

} // namespace npfactory
