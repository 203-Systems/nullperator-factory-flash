#include "sd_test.h"
#include "storage/storage.h"

#include <atomic>
#include <cstdio>
#include <cstring>
#include <esp_timer.h>
#include <freertos/FreeRTOS.h>
#include <freertos/semphr.h>
#include <freertos/task.h>
#include <unistd.h>

namespace npfactory {

namespace {
// Strict 8.3 uppercase FAT filename so it works even with CONFIG_FATFS_LFN_NONE=y.
constexpr const char* kProbePath = "/sdcard/NPFT_RW.TMP";
constexpr size_t kProbeBytes = 4096;

uint8_t gSdWriteBuf[kProbeBytes];
uint8_t gSdReadBuf[kProbeBytes];

SemaphoreHandle_t gSdMutex = nullptr;
SdCardStatus gSdStatus{};
std::atomic<bool> gSdStop{false};
std::atomic<bool> gSdRetest{false};
} // namespace

bool SdCardTest::start() {
    if (!gSdMutex) gSdMutex = xSemaphoreCreateMutex();
    if (!gSdMutex) return false;
    gSdStop.store(false, std::memory_order_release);
    gSdRetest.store(false, std::memory_order_release);
    return xTaskCreatePinnedToCore(taskEntry, "np_sd_test", 6144, this, 3, nullptr, 0) == pdPASS;
}

void SdCardTest::stop() {
    gSdStop.store(true, std::memory_order_release);
}

void SdCardTest::requestRetest() {
    if (gSdMutex && xSemaphoreTake(gSdMutex, pdMS_TO_TICKS(50)) == pdTRUE) {
        gSdStatus.passed = false;
        gSdStatus.failed = false;
        gSdStatus.writeOk = false;
        gSdStatus.readOk = false;
        gSdStatus.reason = "waiting";
        xSemaphoreGive(gSdMutex);
    }
    gSdRetest.store(true, std::memory_order_release);
}

SdCardStatus SdCardTest::status() const {
    SdCardStatus copy{};
    if (gSdMutex && xSemaphoreTake(gSdMutex, pdMS_TO_TICKS(20)) == pdTRUE) {
        copy = gSdStatus;
        xSemaphoreGive(gSdMutex);
    }
    return copy;
}

void SdCardTest::taskEntry(void* arg) {
    static_cast<SdCardTest*>(arg)->taskLoop();
    vTaskDelete(nullptr);
}

bool SdCardTest::runReadWriteVerify(uint32_t& outCapMb, const char*& outReason) {
    if (!NullperatorHAL::Storage::IsMounted()) {
        if (NullperatorHAL::Storage::Init() != ESP_OK || !NullperatorHAL::Storage::IsMounted()) {
            outReason = "no_card";
            return false;
        }
    }

    const uint64_t capBytes = NullperatorHAL::Storage::GetCapacity();
    outCapMb = static_cast<uint32_t>(capBytes / (1024ULL * 1024ULL));

    const uint32_t seed = static_cast<uint32_t>(esp_timer_get_time() ^ 0xA55A1234U);
    for (size_t i = 0; i < kProbeBytes; ++i) {
        gSdWriteBuf[i] = static_cast<uint8_t>(((i * 73U) ^ (seed >> ((i & 3U) * 8U))) & 0xFFU);
    }

    FILE* wf = std::fopen(kProbePath, "wb");
    if (!wf) {
        outReason = "open_write_err";
        return false;
    }
    const size_t written = std::fwrite(gSdWriteBuf, 1, kProbeBytes, wf);
    const int flushed = std::fflush(wf);
    const int synced = fsync(fileno(wf));
    std::fclose(wf);
    if (written != kProbeBytes || flushed != 0 || synced != 0) {
        std::remove(kProbePath);
        outReason = "write_err";
        return false;
    }

    if (gSdMutex && xSemaphoreTake(gSdMutex, pdMS_TO_TICKS(50)) == pdTRUE) {
        gSdStatus.mounted = true;
        gSdStatus.writeOk = true;
        gSdStatus.capacityMb = outCapMb;
        xSemaphoreGive(gSdMutex);
    }

    FILE* rf = std::fopen(kProbePath, "rb");
    if (!rf) {
        std::remove(kProbePath);
        outReason = "open_read_err";
        return false;
    }
    const size_t got = std::fread(gSdReadBuf, 1, kProbeBytes, rf);
    std::fclose(rf);
    std::remove(kProbePath);

    if (got != kProbeBytes || std::memcmp(gSdWriteBuf, gSdReadBuf, kProbeBytes) != 0) {
        outReason = "verify_mismatch";
        return false;
    }

    outReason = "rw_verified";
    return true;
}

void SdCardTest::taskLoop() {
    while (!gSdStop.load(std::memory_order_acquire)) {
        const SdCardStatus cur = status();
        const bool retest = gSdRetest.exchange(false, std::memory_order_acq_rel);
        if (cur.passed && !retest) {
            vTaskDelay(pdMS_TO_TICKS(300));
            continue;
        }

        uint32_t capMb = 0;
        const char* reason = "no_card";
        const bool ok = runReadWriteVerify(capMb, reason);
        const bool mounted = NullperatorHAL::Storage::IsMounted();

        if (gSdMutex && xSemaphoreTake(gSdMutex, pdMS_TO_TICKS(50)) == pdTRUE) {
            gSdStatus.mounted = mounted;
            gSdStatus.capacityMb = capMb;
            gSdStatus.reason = reason;
            if (ok) {
                gSdStatus.writeOk = true;
                gSdStatus.readOk = true;
                gSdStatus.passed = true;
                gSdStatus.failed = false;
            } else if (mounted) {
                // Card mounted on SDIO bus but file write/readback failed -> genuine fault.
                gSdStatus.failed = true;
            } else {
                gSdStatus.failed = false;
            }
            xSemaphoreGive(gSdMutex);
        }

        vTaskDelay(pdMS_TO_TICKS(ok ? 400 : 1200));
    }
}

} // namespace npfactory
