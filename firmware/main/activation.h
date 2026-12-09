#pragma once

#include <cstdint>

namespace npfactory {

enum class InstallStage : uint8_t {
    Idle = 0,
    VerifyLauncher,
    SelectProduct,
    SaveBoot,
    Ready,
    Failed,
};

struct FlashInfo {
    uint32_t configuredBytes = 0;
    uint32_t physicalBytes = 0;
    bool matchesRequired() const;
};

FlashInfo queryFlashInfo();

// Verifies Launcher app0, 16 MiB Flash, and NVS state WITHOUT clearing sys_update.state,
// so any accidental replug/reboot before START 1s completion stays locked in factory_test.
bool verifyLauncherHandoff(const char* deviceMac, const FlashInfo& flash, bool nvsOk);

// Clears sys_update.state = 0 so future boots enter Launcher (used only on explicit finish).
bool clearFactoryBootLock(const FlashInfo& flash, bool nvsOk);

using StageCallback = void (*)(InstallStage stage, void* ctx);

// Verifies Launcher & preloaded NullPerator (ota_0), selects ota_0 as next boot partition,
// commits Launcher auto-boot (bootToApp=1, bootTimer=0), and finally clears sys_update.state=0.
bool activateProductApp(const char* deviceMac, const FlashInfo& flash, bool nvsOk,
                        StageCallback onStage, void* ctx);

} // namespace npfactory
