#include "activation.h"
#include "audio_capture.h"
#include "display_ui.h"
#include "factory_config.h"
#include "imu_test.h"
#include "input/input.h"
#include "mic_click.h"
#include "midi_test.h"
#include "power_test.h"
#include "protocol.h"
#include "psram_test.h"
#include "sd_test.h"
#include "system/system.h"
#include "test_core.h"
#include "wifi_test.h"

#include <atomic>
#include <cstdio>
#include <cstring>
#include <esp_app_desc.h>
#include <esp_mac.h>
#include <esp_system.h>
#include <esp_timer.h>
#include <freertos/FreeRTOS.h>
#include <freertos/task.h>
#include <nvs_flash.h>

namespace {

using namespace npfactory;

int64_t nowMs() { return esp_timer_get_time() / 1000; }

uint64_t readButtonsMask(bool& headphoneInserted) {
    const auto b = NullperatorHAL::Input::GetButtonState(&headphoneInserted);
    uint64_t mask = 0;
    if (b.up) mask |= (1ULL << BtnUp);
    if (b.down) mask |= (1ULL << BtnDown);
    if (b.left) mask |= (1ULL << BtnLeft);
    if (b.right) mask |= (1ULL << BtnRight);
    if (b.b) mask |= (1ULL << BtnB);
    if (b.a) mask |= (1ULL << BtnA);
    if (b.select) mask |= (1ULL << BtnSelect);
    if (b.start) mask |= (1ULL << BtnStart);
    if (b.lb) mask |= (1ULL << BtnLb);
    if (b.rb) mask |= (1ULL << BtnRb);
    if (b.func) mask |= (1ULL << BtnFunc);
    return mask;
}

class FactoryApp {
public:
    void runMain() {
        uint8_t mac[6] = {};
        if (esp_efuse_mac_get_default(mac) == ESP_OK) {
            std::snprintf(deviceMac_, sizeof(deviceMac_),
                          "%02x%02x%02x%02x%02x%02x",
                          mac[0], mac[1], mac[2], mac[3], mac[4], mac[5]);
        }
        firmwareVersion_ = esp_app_get_description()->version;

        (void)protocol_.init();
        nvsOk_ = (nvs_flash_init() == ESP_OK);
        flash_ = queryFlashInfo();

        // Verify Launcher & product handoff readiness WITHOUT clearing sys_update.state:
        // replugging or rebooting before START 1s completion stays locked in factory_test.
        launcherBootReady_ = verifyLauncherHandoff(deviceMac_, flash_, nvsOk_);

        const bool systemOk = (NullperatorHAL::System::Init() == ESP_OK);
        if (systemOk) {
            (void)NullperatorHAL::Input::Init();
            (void)power_.init();
            (void)imu_.init();
            (void)audio_.start();
        }
        (void)midi_.init();
        (void)psram_.run();
        (void)ui_.init();
        (void)sd_.start();
        (void)wifi_.start();

        run_.start(kAllTestsMask);
        if (psram_.status().passed) (void)run_.judgeAutomatic(TestPsram, true);
        else if (psram_.status().failed) (void)run_.judgeAutomatic(TestPsram, false);
        syncAudioState(true);
        sendHello();
        sendState();
        renderUi(nowMs());

        ProtocolCallbacks cbs{};
        cbs.ctx = this;
        cbs.onHello = [](void* ctx) { static_cast<FactoryApp*>(ctx)->sendHello(); };
        cbs.onStart = [](const char* sess, uint16_t mask, void* ctx) {
            static_cast<FactoryApp*>(ctx)->onStart(sess, mask);
        };
        cbs.onStatus = [](void* ctx) { static_cast<FactoryApp*>(ctx)->sendState(); };
        cbs.onSelect = [](int test, void* ctx) { static_cast<FactoryApp*>(ctx)->onSelect(test); };
        cbs.onNext = [](void* ctx) { static_cast<FactoryApp*>(ctx)->onNext(); };
        cbs.onRetry = [](int test, void* ctx) { static_cast<FactoryApp*>(ctx)->onRetry(test); };
        cbs.onVolume = [](uint8_t v, void* ctx) {
            auto* self = static_cast<FactoryApp*>(ctx);
            self->audio_.setVolume(v);
            self->sendState();
        };
        cbs.onResult = [](int test, bool pass, void* ctx) {
            static_cast<FactoryApp*>(ctx)->onResult(test, pass);
        };
        cbs.onFinish = [](void* ctx) { static_cast<FactoryApp*>(ctx)->onFinish(); };

        for (;;) {
            const int64_t now = nowMs();
            pollInputs(now);

            const auto stage = installStage_.load(std::memory_order_acquire);
            const bool busy = (stage != InstallStage::Idle && stage != InstallStage::Failed);
            if (!busy) {
                pollSensorsAndAuto(now);
            }
            protocol_.poll(session_, busy, cbs);
            pollActivation(now);

            if (now - lastStateMs_ >= 200) {
                sendState();
            }
            if (now - lastFrameMs_ >= 50) {
                renderUi(now);
                lastFrameMs_ = now;
            }
            vTaskDelay(pdMS_TO_TICKS(5));
        }
    }

private:
    void syncAudioState(bool forceResetMic = false) {
        const bool wantListen = run_.pending(TestMicrophone);
        if (wantListen && forceResetMic) {
            micProgress_ = {};
            micOutcome_ = "";
            lastMicPressMs_ = 0;
        }
        audio_.setListening(wantListen, forceResetMic);

        // Smart zero-page-switch audio routing:
        // - Headphones plugged in: immediately play L/R alternating stereo chime!
        // - Headphones unplugged & mic finished: automatically play speaker chime!
        // - Headphones unplugged & mic still listening: keep speaker off to avoid bleed.
        AudioOutputRoute route = AudioOutputRoute::Off;
        if (headphoneInserted_) {
            route = AudioOutputRoute::Headphone;
        } else if (!wantListen) {
            route = AudioOutputRoute::Speaker;
        }
        audio_.setOutputRoute(route, headphoneInserted_);
    }

    void sendHello() {
        protocol_.sendHello(deviceMac_, firmwareVersion_, flash_, launcherBootReady_);
    }

    void sendState() {
        StateSnapshot snap{};
        snap.session = session_;
        snap.run = &run_;
        snap.buttonsDown = buttonsDown_;
        snap.buttonsDone = coverage_.completed;
        snap.buttonCount = coverage_.count();
        snap.mic = micProgress_;
        snap.micListening = audio_.isListening();
        snap.micOutcome = micOutcome_;
        snap.audio = audio_.outputStatus();
        snap.midi = midi_.status();
        snap.sd = sd_.status();
        snap.power = power_.status();
        snap.imu = imu_.status();
        snap.wifi = wifi_.status();
        snap.psram = psram_.status();
        snap.hold = holdSnap_;
        snap.launcherBootReady = launcherBootReady_;
        protocol_.sendState(snap);
        lastStateMs_ = nowMs();
    }

    void renderUi(int64_t now) {
        UiState st{};
        st.deviceMac = deviceMac_;
        st.firmwareVersion = firmwareVersion_;
        st.run = &run_;
        st.buttonsDown = buttonsDown_;
        st.buttonsDone = coverage_.completed;
        st.buttonCount = coverage_.count();
        st.mic = micProgress_;
        st.micListening = audio_.isListening();
        st.micReason = micOutcome_;
        st.audio = audio_.outputStatus();
        st.midi = midi_.status();
        st.sd = sd_.status();
        st.power = power_.status();
        st.imu = imu_.status();
        st.wifi = wifi_.status();
        st.psram = psram_.status();
        st.installStage = installStage_.load(std::memory_order_acquire);
        st.hold = holdSnap_;
        st.activatedBy = activatedBy_;
        st.nowMs = now;
        (void)ui_.render(st);
    }

    void onStart(const char* token, uint16_t mask) {
        if (std::strcmp(token, session_) == 0) {
            protocol_.sendStarted(session_);
            sendState();
            return;
        }
        if (!run_.start(mask)) return;
        std::snprintf(session_, sizeof(session_), "%s", token);
        // Preserve already-completed passive hardware passes (Wi-Fi/IMU/Battery/MIDI)
        // when host connects mid-run so operator never waits twice!
        if (midi_.status().passed) (void)run_.judgeAutomatic(TestMidi, true);
        if (sd_.status().passed) (void)run_.judgeAutomatic(TestSdCard, true);
        else if (sd_.status().failed) (void)run_.judgeAutomatic(TestSdCard, false);
        if (power_.status().passed) (void)run_.judgeAutomatic(TestBattery, true);
        else if (power_.status().failed) (void)run_.judgeAutomatic(TestBattery, false);
        if (imu_.status().passed) (void)run_.judgeAutomatic(TestImu, true);
        else if (imu_.status().failed) (void)run_.judgeAutomatic(TestImu, false);
        if (wifi_.status().passed) (void)run_.judgeAutomatic(TestWifi, true);
        else if (wifi_.status().failed) (void)run_.judgeAutomatic(TestWifi, false);
        if (psram_.status().passed) (void)run_.judgeAutomatic(TestPsram, true);
        else if (psram_.status().failed) (void)run_.judgeAutomatic(TestPsram, false);
        if (coverage_.complete()) (void)run_.judgeAutomatic(TestButtons, true);
        if (micProgress_.clicks >= kMicClicksNeeded && !micProgress_.error) {
            micOutcome_ = "clicks_detected";
            (void)run_.judgeAutomatic(TestMicrophone, true);
        }
        syncAudioState(false);
        protocol_.sendStarted(session_);
        sendState();
    }

    void onSelect(int test) {
        if (run_.select(test)) {
            syncAudioState(false);
            sendState();
        }
    }

    void onNext() {
        if (!run_.complete()) {
            run_.next(true);
            syncAudioState(false);
            sendState();
        }
    }

    void onRetry(int test) {
        if (run_.complete() || test != run_.current || run_.results[test] >= 0) return;
        if (test == TestButtons) coverage_.reset();
        if (test == TestMicrophone) syncAudioState(true);
        if (test == TestMidi) midi_.reset();
        if (test == TestSdCard) sd_.requestRetest();
        if (test == TestBattery) power_.reset();
        if (test == TestImu) imu_.reset();
        if (test == TestWifi) wifi_.requestRescan();
        if (test == TestPsram) (void)psram_.run();
        sendState();
    }

    void onResult(int test, bool pass) {
        const bool duplicate = (test >= 0 && test < TestCount && run_.results[test] >= 0);
        if (!run_.judgeManual(test, pass, false)) return;
        protocol_.sendResultAck(session_, test, pass);
        if (!duplicate) syncAudioState(false);
        sendState();
    }

    void onFinish() {
        const bool ok = run_.passed() &&
                        verifyLauncherHandoff(deviceMac_, flash_, nvsOk_) &&
                        clearFactoryBootLock(flash_, nvsOk_);
        protocol_.sendFinished(
            session_, false, false, TriggerKey::None, !run_.passed(), ok,
            ok ? "Launcher 已就绪，请重启进入" : "工测未全部通过或 Launcher 校验失败");
    }

    static void onActivationStage(InstallStage stage, void* ctx) {
        static_cast<FactoryApp*>(ctx)->installStage_.store(stage, std::memory_order_release);
    }

    static void activationTaskEntry(void* arg) {
        auto* self = static_cast<FactoryApp*>(arg);
        self->sd_.stop();
        self->wifi_.stop();
        self->audio_.stopAll();
        const bool ok = activateProductApp(
            self->deviceMac_, self->flash_, self->nvsOk_,
            &FactoryApp::onActivationStage, self);
        self->installStage_.store(
            ok ? InstallStage::Ready : InstallStage::Failed,
            std::memory_order_release);
        vTaskDelete(nullptr);
    }

    void startPhysicalActivation(TriggerKey key, int64_t holdMs) {
        activatedBy_ = key;
        installReported_ = false;
        installStage_.store(InstallStage::VerifyLauncher, std::memory_order_release);
        protocol_.sendInstalling(session_, key, holdMs);
        renderUi(nowMs());
        if (xTaskCreate(activationTaskEntry, "np_activate", 12288, this, 4, nullptr) != pdPASS) {
            installStage_.store(InstallStage::Failed, std::memory_order_release);
        }
    }

    void pollInputs(int64_t now) {
        bool hp = false;
        buttonsDown_ = readButtonsMask(hp);
        if (hp != headphoneInserted_) {
            headphoneInserted_ = hp;
            syncAudioState(false);
        }

        const bool funcDown = (buttonsDown_ & (1ULL << BtnFunc)) != 0;
        const bool startDown = (buttonsDown_ & (1ULL << BtnStart)) != 0;
        holdSnap_ = holdTrigger_.sample(
            kFinishUseFuncKey && funcDown,
            kFinishUseStartKey && startDown,
            now);

        const auto stage = installStage_.load(std::memory_order_acquire);
        if (stage != InstallStage::Idle && stage != InstallStage::Failed) {
            return;
        }
        if (holdSnap_.action == HoldAction::Activate) {
            startPhysicalActivation(holdSnap_.activeKey, holdSnap_.holdMs);
            return;
        }

        const uint64_t rising = coverage_.sample(buttonsDown_);
        if (rising != 0) {
            lastMicPressMs_ = now;
            audio_.notifyButtonPress(now);
        }
    }

    void pollSensorsAndAuto(int64_t now) {
        bool changed = false;

        // 1. MIDI 3.5mm loopback (non-blocking poll until 2 consecutive matches)
        midi_.poll(now);
        if (run_.pending(TestMidi) && midi_.status().passed) {
            changed = run_.judgeAutomatic(TestMidi, true) || changed;
        }

        // 1b. microSD card 4-bit SDIO mount + 4 KiB write/readback verify (background task)
        if (run_.pending(TestSdCard)) {
            const auto ss = sd_.status();
            if (ss.passed) changed = run_.judgeAutomatic(TestSdCard, true) || changed;
            else if (ss.failed) changed = run_.judgeAutomatic(TestSdCard, false) || changed;
        }

        // 2. Battery voltage & charging IC (auto-polls every 250 ms)
        power_.poll(now);
        if (run_.pending(TestBattery)) {
            const auto ps = power_.status();
            if (ps.passed) changed = run_.judgeAutomatic(TestBattery, true) || changed;
            else if (ps.failed) changed = run_.judgeAutomatic(TestBattery, false) || changed;
        }

        // 3. 6-axis IMU LSM6DS3TR-C (auto-polls every 80 ms: gravity + dynamic gyro motion)
        imu_.poll(now);
        if (run_.pending(TestImu)) {
            const auto is = imu_.status();
            if (is.passed) changed = run_.judgeAutomatic(TestImu, true) || changed;
            else if (is.failed) changed = run_.judgeAutomatic(TestImu, false) || changed;
        }

        // 4. Wi-Fi RF scan (background task)
        if (run_.pending(TestWifi)) {
            const auto ws = wifi_.status();
            if (ws.passed) changed = run_.judgeAutomatic(TestWifi, true) || changed;
            else if (ws.failed) changed = run_.judgeAutomatic(TestWifi, false) || changed;
        }

        // 4b. Octal PSRAM 8 MiB capacity + pattern R/W verify
        if (run_.pending(TestPsram)) {
            const auto ms = psram_.status();
            if (ms.passed) changed = run_.judgeAutomatic(TestPsram, true) || changed;
            else if (ms.failed) changed = run_.judgeAutomatic(TestPsram, false) || changed;
        }

        // 5. Onboard ES8389 Microphone click detection
        if (run_.pending(TestMicrophone)) {
            MicProgress latest{};
            if (audio_.pollProgress(latest)) {
                micProgress_ = latest;
            }
            if (!audio_.isAvailable() || micProgress_.error) {
                micOutcome_ = "capture_error";
                changed = run_.judgeAutomatic(TestMicrophone, false) || changed;
            } else if (micProgress_.clicks >= kMicClicksNeeded) {
                micOutcome_ = "clicks_detected";
                changed = run_.judgeAutomatic(TestMicrophone, true) || changed;
            } else {
                const bool enoughAttempts =
                    (coverage_.complete() && micProgress_.attempts >= kMicMinAttemptsAfterButtons &&
                     now - lastMicPressMs_ >= kMicAfterMs + 60) ||
                    (micProgress_.attempts >= kMicStandaloneAttempts &&
                     now - lastMicPressMs_ >= kMicAfterMs + 60);
                if (enoughAttempts) {
                    if (micProgress_.strongestSpan < 24) micOutcome_ = "flat";
                    else if (!micProgress_.strong) micOutcome_ = "weak";
                    else micOutcome_ = "no_clicks";
                    changed = run_.judgeAutomatic(TestMicrophone, false) || changed;
                }
            }
        }

        // 6. 9 Physical Buttons coverage
        if (run_.pending(TestButtons) && coverage_.complete()) {
            changed = run_.judgeAutomatic(TestButtons, true) || changed;
        }

        if (changed) {
            syncAudioState(false);
            sendState();
        }
    }

    void pollActivation(int64_t now) {
        const auto stage = installStage_.load(std::memory_order_acquire);
        if (stage != InstallStage::Ready && stage != InstallStage::Failed) return;

        if (!installReported_) {
            const bool ok = (stage == InstallStage::Ready);
            protocol_.sendFinished(
                session_, true, true, activatedBy_, !run_.passed(), ok,
                ok ? "零序主固件已激活" : "激活失败，请长按 START 1 秒重试");
            installReported_ = true;
            restartAfterMs_ = now + 600;
        }

        if (stage == InstallStage::Ready &&
            now >= restartAfterMs_ &&
            holdTrigger_.allReleased(now)) {
            esp_restart();
        }
    }

    char deviceMac_[13] = {};
    char session_[33] = "standalone";
    const char* firmwareVersion_ = "1.2.1";
    bool nvsOk_ = false;
    bool launcherBootReady_ = false;
    bool headphoneInserted_ = false;
    FlashInfo flash_{};

    FactoryProtocol protocol_{};
    AudioCapture audio_{};
    MidiLoopbackTest midi_{};
    SdCardTest sd_{};
    PowerBatteryTest power_{};
    ImuSensorTest imu_{};
    WifiScanTest wifi_{};
    PsramMemoryTest psram_{};
    DisplayUi ui_{};

    TestRun run_{};
    NullPeratorCoverage coverage_{};
    DualHoldTrigger holdTrigger_{};
    HoldSnapshot holdSnap_{};
    uint64_t buttonsDown_ = 0;

    MicProgress micProgress_{};
    const char* micOutcome_ = "";
    int64_t lastMicPressMs_ = 0;

    std::atomic<InstallStage> installStage_{InstallStage::Idle};
    TriggerKey activatedBy_ = TriggerKey::None;
    bool installReported_ = false;
    int64_t restartAfterMs_ = 0;

    int64_t lastStateMs_ = 0;
    int64_t lastFrameMs_ = 0;
};

FactoryApp gApp;

} // namespace

extern "C" void app_main() {
    gApp.runMain();
}
