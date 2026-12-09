#include "wifi_test.h"
#include "factory_config.h"

#include <atomic>
#include <cstdio>
#include <cstring>
#include <esp_event.h>
#include <esp_netif.h>
#include <esp_wifi.h>
#include <freertos/FreeRTOS.h>
#include <freertos/semphr.h>
#include <freertos/task.h>

namespace npfactory {

namespace {
SemaphoreHandle_t gMutex = nullptr;
WifiStatus gStatus{};
std::atomic<bool> gStopRequested{false};
std::atomic<bool> gRescanRequested{false};
bool gWifiStarted = false;
} // namespace

bool WifiScanTest::start() {
    if (!gMutex) gMutex = xSemaphoreCreateMutex();
    if (!gMutex) return false;
    gStopRequested.store(false, std::memory_order_release);
    gRescanRequested.store(false, std::memory_order_release);
    return xTaskCreatePinnedToCore(taskEntry, "np_wifi_scan", 5120, this, 3, nullptr, 0) == pdPASS;
}

void WifiScanTest::stop() {
    gStopRequested.store(true, std::memory_order_release);
    if (gWifiStarted) {
        (void)esp_wifi_scan_stop();
        (void)esp_wifi_stop();
        gWifiStarted = false;
    }
}

void WifiScanTest::requestRescan() {
    if (gMutex && xSemaphoreTake(gMutex, pdMS_TO_TICKS(50)) == pdTRUE) {
        gStatus.passed = false;
        gStatus.failed = false;
        gStatus.apCount = 0;
        gStatus.bestRssi = -127;
        gStatus.bestSsid[0] = '\0';
        gStatus.reason = "";
        xSemaphoreGive(gMutex);
    }
    gRescanRequested.store(true, std::memory_order_release);
}

WifiStatus WifiScanTest::status() const {
    WifiStatus copy{};
    if (gMutex && xSemaphoreTake(gMutex, pdMS_TO_TICKS(20)) == pdTRUE) {
        copy = gStatus;
        xSemaphoreGive(gMutex);
    }
    return copy;
}

void WifiScanTest::taskEntry(void* arg) {
    static_cast<WifiScanTest*>(arg)->taskLoop();
    vTaskDelete(nullptr);
}

void WifiScanTest::taskLoop() {
    auto update = [](auto fn) {
        if (gMutex && xSemaphoreTake(gMutex, pdMS_TO_TICKS(50)) == pdTRUE) {
            fn(gStatus);
            xSemaphoreGive(gMutex);
        }
    };

    esp_err_t ret = esp_netif_init();
    if (ret != ESP_OK && ret != ESP_ERR_INVALID_STATE) {
        update([](WifiStatus& s) { s.failed = true; s.reason = "netif_init_failed"; });
        return;
    }
    ret = esp_event_loop_create_default();
    if (ret != ESP_OK && ret != ESP_ERR_INVALID_STATE) {
        update([](WifiStatus& s) { s.failed = true; s.reason = "event_loop_failed"; });
        return;
    }
    (void)esp_netif_create_default_wifi_sta();

    wifi_init_config_t cfg = WIFI_INIT_CONFIG_DEFAULT();
    ret = esp_wifi_init(&cfg);
    if (ret != ESP_OK) {
        update([](WifiStatus& s) { s.failed = true; s.reason = "wifi_init_failed"; });
        return;
    }
    if (esp_wifi_set_storage(WIFI_STORAGE_RAM) != ESP_OK ||
        esp_wifi_set_mode(WIFI_MODE_STA) != ESP_OK ||
        esp_wifi_start() != ESP_OK) {
        update([](WifiStatus& s) { s.failed = true; s.reason = "wifi_start_failed"; });
        return;
    }
    gWifiStarted = true;
    update([](WifiStatus& s) { s.initialized = true; });

    wifi_ap_record_t records[16];
    while (!gStopRequested.load(std::memory_order_acquire)) {
        const WifiStatus cur = status();
        const bool rescan = gRescanRequested.exchange(false, std::memory_order_acq_rel);
        const bool needScan = !cur.passed || rescan;
        if (!needScan) {
            vTaskDelay(pdMS_TO_TICKS(250));
            continue;
        }

        if (!gWifiStarted) {
            if (esp_wifi_start() != ESP_OK) {
                update([](WifiStatus& s) {
                    s.failed = true;
                    s.reason = "wifi_restart_failed";
                });
                vTaskDelay(pdMS_TO_TICKS(1000));
                continue;
            }
            gWifiStarted = true;
        }

        update([](WifiStatus& s) { s.scanning = true; });
        wifi_scan_config_t scanCfg = {};
        scanCfg.show_hidden = true;
        scanCfg.scan_type = WIFI_SCAN_TYPE_ACTIVE;
        scanCfg.scan_time.active.min = 60;
        scanCfg.scan_time.active.max = 120;

        ret = esp_wifi_scan_start(&scanCfg, true);
        if (gStopRequested.load(std::memory_order_acquire)) break;

        if (ret != ESP_OK) {
            update([](WifiStatus& s) {
                s.scanning = false;
                ++s.scansCompleted;
                s.reason = "scan_error";
            });
            vTaskDelay(pdMS_TO_TICKS(1500));
            continue;
        }

        uint16_t apTotal = 0;
        (void)esp_wifi_scan_get_ap_num(&apTotal);
        uint16_t count = static_cast<uint16_t>(sizeof(records) / sizeof(records[0]));
        if (esp_wifi_scan_get_ap_records(&count, records) != ESP_OK) {
            count = 0;
        }

        int bestRssi = -127;
        char bestSsid[33] = {};
        for (uint16_t i = 0; i < count; ++i) {
            if (records[i].rssi > bestRssi) {
                bestRssi = records[i].rssi;
                std::snprintf(bestSsid, sizeof(bestSsid), "%.*s", 32,
                              reinterpret_cast<const char*>(records[i].ssid));
            }
        }

        update([&](WifiStatus& s) {
            s.scanning = false;
            ++s.scansCompleted;
            s.apCount = static_cast<int>(apTotal);
            s.bestRssi = bestRssi;
            std::snprintf(s.bestSsid, sizeof(s.bestSsid), "%s", bestSsid);
            if (apTotal >= 1 && bestRssi >= kWifiMinRssiDbm) {
                s.passed = true;
                s.failed = false;
                s.reason = "ap_detected";
            } else {
                s.reason = apTotal == 0 ? "no_ap" : "weak_signal";
            }
        });

        if (status().passed) {
            // Stop radio once RF scan passed to save power and reduce audio/EMI noise,
            // while keeping the task alive in case host requests a rescan.
            (void)esp_wifi_stop();
            gWifiStarted = false;
            vTaskDelay(pdMS_TO_TICKS(250));
            continue;
        }
        vTaskDelay(pdMS_TO_TICKS(1800));
    }
}

} // namespace npfactory
