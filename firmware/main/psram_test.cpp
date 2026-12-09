#include "psram_test.h"
#include "factory_config.h"

#include <cstddef>
#include <cstdint>
#include <esp_heap_caps.h>
#include <esp_psram.h>

namespace npfactory {

namespace {
constexpr size_t kPsramTestBytes = 512U * 1024U; // 512 KiB pattern sweep across Octal PSRAM

bool verifyWordPattern(uint32_t* words, size_t count, uint32_t seed, bool addressMixed) {
    for (size_t i = 0; i < count; ++i) {
        const uint32_t v = addressMixed
                               ? (seed ^ static_cast<uint32_t>(i * 2654435761U))
                               : seed;
        words[i] = v;
    }
    for (size_t i = 0; i < count; ++i) {
        const uint32_t expected = addressMixed
                                      ? (seed ^ static_cast<uint32_t>(i * 2654435761U))
                                      : seed;
        if (words[i] != expected) {
            return false;
        }
    }
    return true;
}
} // namespace

bool PsramMemoryTest::run() {
    status_ = {};
    if (!esp_psram_is_initialized()) {
        status_.failed = true;
        status_.reason = "not_found";
        return false;
    }

    const size_t sz = esp_psram_get_size();
    status_.initialized = true;
    status_.sizeBytes = static_cast<uint32_t>(sz);
    status_.sizeMb = static_cast<uint32_t>(sz / (1024U * 1024U));

    if (sz < kRequiredPsramBytes) {
        status_.failed = true;
        status_.reason = "size_mismatch";
        return false;
    }

    auto* buf = static_cast<uint32_t*>(
        heap_caps_malloc(kPsramTestBytes, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT));
    if (!buf) {
        status_.failed = true;
        status_.reason = "alloc_failed";
        return false;
    }

    const size_t wordCount = kPsramTestBytes / sizeof(uint32_t);
    const bool ok = verifyWordPattern(buf, wordCount, 0x55AA55AAU, false) &&
                    verifyWordPattern(buf, wordCount, 0xAA55AA55U, false) &&
                    verifyWordPattern(buf, wordCount, 0xA5A55A5AU, true);
    heap_caps_free(buf);

    status_.testedKb = static_cast<uint32_t>(kPsramTestBytes / 1024U);
    if (!ok) {
        status_.failed = true;
        status_.reason = "verify_err";
        return false;
    }

    status_.passed = true;
    status_.failed = false;
    status_.reason = "rw_verified";
    return true;
}

} // namespace npfactory
