#pragma once

#include <cstddef>
#include <cstdint>

namespace npfactory {

struct ImuStatus {
    bool present = false;
    uint8_t address = 0;
    uint8_t whoAmI = 0;
    bool passed = false;
    bool failed = false;
    const char* reason = "";
    float axG = 0.0f;
    float ayG = 0.0f;
    float azG = 0.0f;
    float accelNormG = 0.0f;
    float gxDps = 0.0f;
    float gyDps = 0.0f;
    float gzDps = 0.0f;
    float gyroNormDps = 0.0f;
    float peakGyroDps = 0.0f;
    bool gravityOk = false;
    bool motionOk = false;
    uint32_t validSamples = 0;
};

class ImuSensorTest {
public:
    bool init();
    void reset();
    void poll(int64_t nowMs);
    ImuStatus status() const { return status_; }

private:
    bool writeReg(uint8_t reg, uint8_t val);
    bool readRegs(uint8_t startReg, uint8_t* buf, size_t len);

    void* devHandle_ = nullptr;
    ImuStatus status_{};
    int64_t lastSampleMs_ = 0;
    uint32_t readErrors_ = 0;
};

} // namespace npfactory
