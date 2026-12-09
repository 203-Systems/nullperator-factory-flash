#include "activation.h"
#include "factory_config.h"

#include <cJSON.h>
#include <cstdio>
#include <cstring>
#include <esp_app_desc.h>
#include <esp_flash.h>
#include <esp_image_format.h>
#include <esp_ota_ops.h>
#include <esp_partition.h>
#include <nvs.h>

namespace npfactory {

bool FlashInfo::matchesRequired() const {
    return configuredBytes == kRequiredFlashBytes &&
           physicalBytes == kRequiredFlashBytes;
}

FlashInfo queryFlashInfo() {
    FlashInfo info{};
    if (esp_flash_get_size(nullptr, &info.configuredBytes) != ESP_OK) {
        info.configuredBytes = 0;
    }
    if (esp_flash_get_physical_size(nullptr, &info.physicalBytes) != ESP_OK) {
        info.physicalBytes = 0;
    }
    return info;
}

namespace {

esp_err_t ensureProductBackupKey(const char* deviceMac) {
    const auto* product = esp_partition_find_first(
        ESP_PARTITION_TYPE_APP, ESP_PARTITION_SUBTYPE_APP_OTA_0, nullptr);
    if (!product || std::strcmp(product->label, kFactoryPartitionLabel) == 0) {
        return ESP_OK;
    }
    if (!deviceMac || std::strlen(deviceMac) != 12) {
        return ESP_ERR_INVALID_STATE;
    }

    nvs_handle_t registry = 0;
    esp_err_t status = nvs_open("l_apps_v2", NVS_READWRITE, &registry);
    if (status != ESP_OK) return status;

    char record[1024] = {};
    size_t size = sizeof(record);
    status = nvs_get_str(registry, product->label, record, &size);
    if (status == ESP_OK) {
        cJSON* json = cJSON_Parse(record);
        cJSON* key = cJSON_GetObjectItemCaseSensitive(json, "backup_key");
        if (!cJSON_IsString(key) || std::strlen(key->valuestring) != 36) {
            status = ESP_ERR_INVALID_STATE;
        } else if (std::strcmp(key->valuestring + 24, deviceMac) != 0) {
            char unique[37] = {};
            std::snprintf(unique, sizeof(unique), "%.24s%s", key->valuestring, deviceMac);
            char* updated = cJSON_SetValuestring(key, unique)
                                ? cJSON_PrintUnformatted(json)
                                : nullptr;
            status = updated ? nvs_set_str(registry, product->label, updated)
                             : ESP_ERR_NO_MEM;
            cJSON_free(updated);
            if (status == ESP_OK) {
                status = nvs_commit(registry);
            }
        }
        cJSON_Delete(json);
    }

    nvs_close(registry);
    return status;
}

bool verifyLauncherPartition() {
    const auto* running = esp_ota_get_running_partition();
    const auto* launcher = esp_partition_find_first(
        ESP_PARTITION_TYPE_APP, ESP_PARTITION_SUBTYPE_APP_TEST, "app0");
    if (!running || std::strcmp(running->label, kFactoryPartitionLabel) != 0) {
        return false;
    }
    if (!launcher || launcher->address != kLauncherOffset || launcher->size != kLauncherSize) {
        return false;
    }
    esp_app_desc_t desc = {};
    esp_image_metadata_t image = {};
    esp_partition_pos_t pos = {launcher->address, launcher->size};
    if (esp_ota_get_partition_description(launcher, &desc) != ESP_OK) {
        return false;
    }
    if (std::strcmp(desc.project_name, kLauncherProjectName) != 0) {
        return false;
    }
    return esp_image_verify(ESP_IMAGE_VERIFY, &pos, &image) == ESP_OK;
}

} // namespace

bool verifyLauncherHandoff(const char* deviceMac, const FlashInfo& flash, bool nvsOk) {
    if (!nvsOk || !flash.matchesRequired()) return false;
    if (!verifyLauncherPartition()) return false;

    const auto* running = esp_ota_get_running_partition();
    if (!running) return false;

    nvs_handle_t handle = 0;
    if (nvs_open("sys_update", NVS_READONLY, &handle) != ESP_OK) {
        return false;
    }
    uint64_t value = 0;
    esp_err_t status = nvs_get_u64(handle, "state", &value);
    nvs_close(handle);

    const uint64_t expectedRoute = (1ULL << 32) | static_cast<uint64_t>(running->address);
    if (status == ESP_ERR_NVS_NOT_FOUND) {
        status = ESP_OK;
    } else if (status == ESP_OK && value != 0 && value != expectedRoute) {
        return false;
    }
    if (status != ESP_OK) return false;

    // Stamp unique per-unit backup_key early, while KEEPING sys_update.state locked to
    // factory_test so unplugging/power-cycling before START 1s always returns to factory_test.
    return ensureProductBackupKey(deviceMac) == ESP_OK;
}

bool clearFactoryBootLock(const FlashInfo& flash, bool nvsOk) {
    if (!nvsOk || !flash.matchesRequired()) return false;
    nvs_handle_t handle = 0;
    if (nvs_open("sys_update", NVS_READWRITE, &handle) != ESP_OK) {
        return false;
    }
    esp_err_t status = nvs_set_u64(handle, "state", 0);
    if (status == ESP_OK) {
        status = nvs_commit(handle);
    }
    uint64_t verify = 1;
    if (status == ESP_OK) {
        status = nvs_get_u64(handle, "state", &verify);
    }
    nvs_close(handle);
    return status == ESP_OK && verify == 0;
}

bool activateProductApp(const char* deviceMac, const FlashInfo& flash, bool nvsOk,
                        StageCallback onStage, void* ctx) {
    auto report = [&](InstallStage stage) {
        if (onStage) onStage(stage, ctx);
    };

    report(InstallStage::VerifyLauncher);
    if (!verifyLauncherHandoff(deviceMac, flash, nvsOk)) {
        return false;
    }

    report(InstallStage::SelectProduct);
    const auto* product = esp_partition_find_first(
        ESP_PARTITION_TYPE_APP, ESP_PARTITION_SUBTYPE_APP_OTA_0, nullptr);
    if (!product || product->address != kProductAppOffset) {
        return false;
    }
    esp_image_metadata_t image = {};
    esp_partition_pos_t pos = {product->address, product->size};
    if (esp_image_verify(ESP_IMAGE_VERIFY, &pos, &image) != ESP_OK) {
        return false;
    }
    if (ensureProductBackupKey(deviceMac) != ESP_OK) {
        return false;
    }
    if (esp_ota_set_boot_partition(product) != ESP_OK) {
        return false;
    }

    report(InstallStage::SaveBoot);
    nvs_handle_t settings = 0;
    if (nvs_open("launcher", NVS_READWRITE, &settings) != ESP_OK) {
        return false;
    }
    esp_err_t result = nvs_set_u8(settings, "bootTimer", 0);
    if (result == ESP_OK) result = nvs_set_u8(settings, "bootToApp", 1);
    if (result == ESP_OK) result = nvs_commit(settings);
    uint8_t enabled = 0;
    if (result == ESP_OK) result = nvs_get_u8(settings, "bootToApp", &enabled);
    nvs_close(settings);
    if (result != ESP_OK || enabled != 1) {
        return false;
    }

    // Final atomic step: release the factory_test boot lock ONLY after Launcher & NullPerator
    // are verified and bootToApp=1 is safely committed.
    return clearFactoryBootLock(flash, nvsOk);
}

} // namespace npfactory
