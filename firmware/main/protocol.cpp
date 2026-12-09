#include "protocol.h"
#include "factory_config.h"

#include <cmath>
#include <cstdio>
#include <cstring>
#include <driver/usb_serial_jtag.h>
#include <freertos/FreeRTOS.h>

namespace npfactory {

namespace {

const char* jsonStr(cJSON* obj, const char* key) {
    auto* v = cJSON_GetObjectItemCaseSensitive(obj, key);
    return cJSON_IsString(v) ? v->valuestring : "";
}

int parseTestId(const char* name) {
    for (int i = 0; i < TestCount; ++i) {
        if (std::strcmp(kTestIds[i], name) == 0) return i;
    }
    return -1;
}

cJSON* makePacket(const char* type, const char* session) {
    cJSON* m = cJSON_CreateObject();
    cJSON_AddStringToObject(m, "type", type);
    cJSON_AddStringToObject(m, "session", session ? session : "");
    return m;
}

const char* verdictStatus(bool selected, int8_t verdict, const char* activeLabel) {
    if (!selected) return "unselected";
    if (verdict == 1) return "passed";
    if (verdict == 0) return "failed";
    return activeLabel;
}

} // namespace

bool FactoryProtocol::init() {
    usb_serial_jtag_driver_config_t cfg = {};
    cfg.tx_buffer_size = 8192;
    cfg.rx_buffer_size = 2048;
    usbOk_ = usb_serial_jtag_driver_install(&cfg) == ESP_OK;
    return usbOk_;
}

void FactoryProtocol::sendJson(cJSON* msg) {
    if (!msg) return;
    char* json = cJSON_PrintUnformatted(msg);
    if (json && usbOk_) {
        char line[3072];
        const int n = std::snprintf(line, sizeof(line), "%s%s\n", kSerialPrefix, json);
        if (n > 0 && n < static_cast<int>(sizeof(line))) {
            (void)usb_serial_jtag_write_bytes(line, static_cast<size_t>(n), pdMS_TO_TICKS(25));
        }
    }
    cJSON_free(json);
    cJSON_Delete(msg);
}

void FactoryProtocol::sendHello(const char* deviceMac, const char* firmwareVersion,
                                const FlashInfo& flash, bool launcherBootReady) {
    cJSON* m = cJSON_CreateObject();
    cJSON_AddStringToObject(m, "type", "hello");
    cJSON_AddStringToObject(m, "product", kProductName);
    cJSON_AddStringToObject(m, "protocol", kProtocolVersion);
    cJSON_AddStringToObject(m, "board", kBoardId);
    cJSON_AddStringToObject(m, "hardware", kHardwareRevision);
    cJSON_AddStringToObject(m, "firmware", firmwareVersion ? firmwareVersion : "");
    cJSON_AddStringToObject(m, "device", deviceMac ? deviceMac : "");
    cJSON_AddNumberToObject(m, "flash_configured_bytes", flash.configuredBytes);
    cJSON_AddNumberToObject(m, "flash_physical_bytes", flash.physicalBytes);
    cJSON_AddStringToObject(m, "next_boot", launcherBootReady ? "factory_locked" : "factory_retry");
    cJSON_AddBoolToObject(m, "on_device_install", true);

    cJSON* finishKeys = cJSON_AddArrayToObject(m, "finish_keys");
    if (kFinishUseStartKey) cJSON_AddItemToArray(finishKeys, cJSON_CreateString("start"));
    if (kFinishUseFuncKey) cJSON_AddItemToArray(finishKeys, cJSON_CreateString("func"));

    cJSON* buttons = cJSON_AddArrayToObject(m, "buttons");
    for (const char* name : kButtonNames) {
        cJSON_AddItemToArray(buttons, cJSON_CreateString(name));
    }

    cJSON* tests = cJSON_AddArrayToObject(m, "tests");
    for (const char* id : kTestIds) {
        cJSON_AddItemToArray(tests, cJSON_CreateString(id));
    }
    sendJson(m);
}

void FactoryProtocol::sendStarted(const char* session) {
    sendJson(makePacket("started", session));
}

const char* FactoryProtocol::micDetailText(int8_t verdict, const char* outcome,
                                           bool listening, bool buttonsComplete) {
    if (verdict == 1) return "麦克风自动通过";
    if (verdict == 0) {
        if (std::strcmp(outcome, "capture_error") == 0) return "麦克风采样失败";
        if (std::strcmp(outcome, "flat") == 0) return "麦克风无有效信号";
        if (std::strcmp(outcome, "weak") == 0) return "麦克风信号过弱";
        return "未识别稳定按键声";
    }
    if (!listening) return "等待按键测试";
    return buttonsComplete ? "请再慢按按键补充采样" : "按键时自动检测麦克风";
}

void FactoryProtocol::sendState(const StateSnapshot& snap) {
    if (!snap.run) return;
    cJSON* m = makePacket("state", snap.session);
    const TestRun& run = *snap.run;

    cJSON_AddStringToObject(m, "test", kTestIds[run.current]);
    cJSON_AddBoolToObject(m, "ready", false);
    cJSON_AddNumberToObject(m, "passed_count", run.passedCount());
    cJSON_AddNumberToObject(m, "total_count", run.selectedCount());

    // Buttons
    char downHex[16], doneHex[16];
    std::snprintf(downHex, sizeof(downHex), "%03llx",
                  static_cast<unsigned long long>(snap.buttonsDown & NullPeratorCoverage::kMask));
    std::snprintf(doneHex, sizeof(doneHex), "%03llx",
                  static_cast<unsigned long long>(snap.buttonsDone & NullPeratorCoverage::kMask));
    cJSON_AddStringToObject(m, "buttons_down", downHex);
    cJSON_AddStringToObject(m, "buttons_done", doneHex);
    cJSON_AddNumberToObject(m, "button_count", snap.buttonCount);
    cJSON_AddNumberToObject(m, "button_total", BtnCount);
    cJSON_AddBoolToObject(m, "buttons_passed", run.results[TestButtons] == 1);

    // Microphone
    const char* micMsg = micDetailText(run.results[TestMicrophone], snap.micOutcome,
                                       snap.micListening, snap.buttonCount == BtnCount);
    cJSON* mic = cJSON_AddObjectToObject(m, "microphone_auto");
    cJSON_AddStringToObject(mic, "status",
                            verdictStatus(run.isSelected(TestMicrophone),
                                          run.results[TestMicrophone],
                                          snap.micListening ? "listening" : "waiting"));
    cJSON_AddStringToObject(mic, "reason", snap.micOutcome ? snap.micOutcome : "");
    cJSON_AddNumberToObject(mic, "attempts", snap.mic.attempts);
    cJSON_AddNumberToObject(mic, "clicks", snap.mic.clicks);
    cJSON_AddNumberToObject(mic, "required", kMicClicksNeeded);
    cJSON_AddNumberToObject(mic, "peak_span", snap.mic.strongestSpan);
    cJSON_AddNumberToObject(mic, "peak_rms", static_cast<int>(std::sqrt(static_cast<double>(snap.mic.peakPower))));
    cJSON_AddNumberToObject(mic, "noise_rms", static_cast<int>(std::sqrt(static_cast<double>(snap.mic.noisePower))));
    cJSON_AddNumberToObject(mic, "live_rms", static_cast<int>(std::sqrt(static_cast<double>(snap.mic.livePower))));
    cJSON_AddNumberToObject(mic, "live_span", snap.mic.liveSpan);
    cJSON_AddStringToObject(mic, "detail", micMsg);

    // Audio Output (live speaker / headphone status)
    cJSON* aud = cJSON_AddObjectToObject(m, "audio_output");
    const char* routeName = snap.audio.route == AudioOutputRoute::Headphone ? "headphone"
                            : snap.audio.route == AudioOutputRoute::Speaker ? "speaker"
                                                                            : "off";
    char chStr[2] = {snap.audio.activeChannel, '\0'};
    cJSON_AddStringToObject(aud, "route", routeName);
    cJSON_AddBoolToObject(aud, "playing", snap.audio.playing);
    cJSON_AddBoolToObject(aud, "headphone_inserted", snap.audio.headphoneInserted);
    cJSON_AddStringToObject(aud, "channel", chStr);
    cJSON_AddNumberToObject(aud, "volume", snap.audio.volume);

    // MIDI Loopback
    cJSON* midi = cJSON_AddObjectToObject(m, "midi_auto");
    cJSON_AddStringToObject(midi, "status",
                            verdictStatus(run.isSelected(TestMidi), run.results[TestMidi], "waiting"));
    cJSON_AddNumberToObject(midi, "sent", snap.midi.sentFrames);
    cJSON_AddNumberToObject(midi, "matched", snap.midi.matchedFrames);
    cJSON_AddNumberToObject(midi, "rx_bytes", snap.midi.rxBytesTotal);

    // microSD Card Read/Write
    cJSON* sd = cJSON_AddObjectToObject(m, "sd_auto");
    cJSON_AddStringToObject(sd, "status",
                            verdictStatus(run.isSelected(TestSdCard), run.results[TestSdCard], "waiting"));
    cJSON_AddBoolToObject(sd, "mounted", snap.sd.mounted);
    cJSON_AddBoolToObject(sd, "write_ok", snap.sd.writeOk);
    cJSON_AddBoolToObject(sd, "read_ok", snap.sd.readOk);
    cJSON_AddNumberToObject(sd, "capacity_mb", snap.sd.capacityMb);
    cJSON_AddStringToObject(sd, "reason", snap.sd.reason ? snap.sd.reason : "");

    // Battery & Charging
    cJSON* bat = cJSON_AddObjectToObject(m, "battery_auto");
    cJSON_AddStringToObject(bat, "status",
                            verdictStatus(run.isSelected(TestBattery), run.results[TestBattery], "checking"));
    cJSON_AddBoolToObject(bat, "voltage_valid", snap.power.voltageValid);
    cJSON_AddNumberToObject(bat, "voltage_v", std::round(snap.power.voltageV * 100.0) / 100.0);
    cJSON_AddNumberToObject(bat, "percent", snap.power.percent);
    cJSON_AddStringToObject(bat, "charge", chargeStatusName(snap.power.charge));
    cJSON_AddStringToObject(bat, "reason", snap.power.reason ? snap.power.reason : "");

    // IMU (LSM6DS3TR-C)
    cJSON* imu = cJSON_AddObjectToObject(m, "imu_auto");
    cJSON_AddStringToObject(imu, "status",
                            verdictStatus(run.isSelected(TestImu), run.results[TestImu], "checking"));
    cJSON_AddBoolToObject(imu, "present", snap.imu.present);
    cJSON_AddNumberToObject(imu, "who_am_i", snap.imu.whoAmI);
    cJSON_AddNumberToObject(imu, "accel_g", std::round(snap.imu.accelNormG * 100.0) / 100.0);
    cJSON_AddNumberToObject(imu, "gyro_dps", std::round(snap.imu.gyroNormDps * 10.0) / 10.0);
    cJSON_AddNumberToObject(imu, "peak_gyro_dps", std::round(snap.imu.peakGyroDps * 10.0) / 10.0);
    cJSON_AddBoolToObject(imu, "motion_ok", snap.imu.motionOk);
    cJSON_AddStringToObject(imu, "reason", snap.imu.reason ? snap.imu.reason : "");

    // Wi-Fi RF Scan
    cJSON* wifi = cJSON_AddObjectToObject(m, "wifi_auto");
    cJSON_AddStringToObject(wifi, "status",
                            verdictStatus(run.isSelected(TestWifi), run.results[TestWifi],
                                          snap.wifi.scanning ? "scanning" : "waiting"));
    cJSON_AddNumberToObject(wifi, "ap_count", snap.wifi.apCount);
    cJSON_AddNumberToObject(wifi, "best_rssi", snap.wifi.bestRssi);
    cJSON_AddStringToObject(wifi, "best_ssid", snap.wifi.bestSsid);
    cJSON_AddStringToObject(wifi, "reason", snap.wifi.reason ? snap.wifi.reason : "");

    // Octal PSRAM (8 MiB capacity + 512 KiB pattern read/write verify)
    cJSON* psram = cJSON_AddObjectToObject(m, "psram_auto");
    cJSON_AddStringToObject(psram, "status",
                            verdictStatus(run.isSelected(TestPsram), run.results[TestPsram], "checking"));
    cJSON_AddBoolToObject(psram, "initialized", snap.psram.initialized);
    cJSON_AddNumberToObject(psram, "size_mb", snap.psram.sizeMb);
    cJSON_AddNumberToObject(psram, "tested_kb", snap.psram.testedKb);
    cJSON_AddStringToObject(psram, "reason", snap.psram.reason ? snap.psram.reason : "");

    if (snap.hold.activeKey != TriggerKey::None && snap.hold.holdPercent > 0) {
        cJSON_AddStringToObject(m, "hold_key", triggerKeyName(snap.hold.activeKey));
        cJSON_AddNumberToObject(m, "hold_percent", snap.hold.holdPercent);
    }
    cJSON_AddBoolToObject(m, "handoff_available", snap.launcherBootReady);

    sendJson(m);
}

void FactoryProtocol::sendResultAck(const char* session, int test, bool pass) {
    if (test < 0 || test >= TestCount) return;
    cJSON* ack = makePacket("result", session);
    cJSON_AddStringToObject(ack, "test", kTestIds[test]);
    cJSON_AddStringToObject(ack, "verdict", pass ? "pass" : "fail");
    sendJson(ack);
}

void FactoryProtocol::sendInstalling(const char* session, TriggerKey key, int64_t holdMs) {
    cJSON* ev = makePacket("installing", session);
    cJSON_AddBoolToObject(ev, "physical", true);
    cJSON_AddStringToObject(ev, "trigger_key", triggerKeyName(key));
    cJSON_AddNumberToObject(ev, "hold_ms", static_cast<double>(holdMs));
    sendJson(ev);
}

void FactoryProtocol::sendFinished(const char* session, bool onDeviceInstall, bool physical,
                                   TriggerKey key, bool installationOnly, bool launcherReady,
                                   const char* detail) {
    cJSON* ack = makePacket("finished", session);
    cJSON_AddBoolToObject(ack, "on_device_install", onDeviceInstall);
    cJSON_AddBoolToObject(ack, "physical", physical);
    if (key != TriggerKey::None) {
        cJSON_AddStringToObject(ack, "trigger_key", triggerKeyName(key));
    }
    cJSON_AddBoolToObject(ack, "installation_only", installationOnly);
    cJSON_AddBoolToObject(ack, "launcher_ready", launcherReady);
    cJSON_AddStringToObject(ack, "detail", detail ? detail : "");
    sendJson(ack);
}

void FactoryProtocol::handleCommand(cJSON* msg, const char* currentSession,
                                    bool busyActivating, const ProtocolCallbacks& cbs) {
    const char* cmd = jsonStr(msg, "cmd");
    if (std::strcmp(cmd, "hello") == 0) {
        if (cbs.onHello) cbs.onHello(cbs.ctx);
        return;
    }
    if (busyActivating) return;

    if (std::strcmp(cmd, "start") == 0) {
        const char* token = jsonStr(msg, "session");
        if (std::strlen(token) != 32 ||
            std::strspn(token, "0123456789abcdefABCDEF") != 32) {
            return;
        }
        cJSON* tests = cJSON_GetObjectItemCaseSensitive(msg, "tests");
        if (!cJSON_IsArray(tests)) return;
        uint16_t mask = 0;
        cJSON* item = nullptr;
        cJSON_ArrayForEach(item, tests) {
            if (!cJSON_IsString(item)) return;
            const int idx = parseTestId(item->valuestring);
            if (idx < 0 || (mask & (1U << idx))) return;
            mask |= static_cast<uint16_t>(1U << idx);
        }
        if (mask != 0 && cbs.onStart) cbs.onStart(token, mask, cbs.ctx);
        return;
    }

    if (std::strcmp(jsonStr(msg, "session"), currentSession) != 0) return;

    if (std::strcmp(cmd, "status") == 0) {
        if (cbs.onStatus) cbs.onStatus(cbs.ctx);
    } else if (std::strcmp(cmd, "volume") == 0) {
        auto* val = cJSON_GetObjectItemCaseSensitive(msg, "value");
        if (cJSON_IsNumber(val) && val->valueint >= 0 && val->valueint <= 100 && cbs.onVolume) {
            cbs.onVolume(static_cast<uint8_t>(val->valueint), cbs.ctx);
        }
    } else if (std::strcmp(cmd, "select") == 0) {
        const int idx = parseTestId(jsonStr(msg, "test"));
        if (idx >= 0 && cbs.onSelect) cbs.onSelect(idx, cbs.ctx);
    } else if (std::strcmp(cmd, "next") == 0) {
        if (cbs.onNext) cbs.onNext(cbs.ctx);
    } else if (std::strcmp(cmd, "retry") == 0) {
        const int idx = parseTestId(jsonStr(msg, "test"));
        if (idx >= 0 && cbs.onRetry) cbs.onRetry(idx, cbs.ctx);
    } else if (std::strcmp(cmd, "result") == 0) {
        const int idx = parseTestId(jsonStr(msg, "test"));
        const char* verdict = jsonStr(msg, "verdict");
        if (idx >= 0 && (std::strcmp(verdict, "pass") == 0 || std::strcmp(verdict, "fail") == 0)) {
            if (cbs.onResult) cbs.onResult(idx, std::strcmp(verdict, "pass") == 0, cbs.ctx);
        }
    } else if (std::strcmp(cmd, "finish") == 0) {
        if (cbs.onFinish) cbs.onFinish(cbs.ctx);
    }
}

void FactoryProtocol::poll(const char* currentSession, bool busyActivating,
                           const ProtocolCallbacks& cbs) {
    if (!usbOk_) return;
    char incoming[256];
    const int count = usb_serial_jtag_read_bytes(incoming, sizeof(incoming), 0);
    for (int i = 0; i < count; ++i) {
        const char c = incoming[i];
        if (c == '\n') {
            if (!dropping_ && lineUsed_ > 0) {
                lineBuf_[lineUsed_] = '\0';
                cJSON* m = cJSON_Parse(lineBuf_);
                if (cJSON_IsObject(m)) {
                    handleCommand(m, currentSession, busyActivating, cbs);
                }
                cJSON_Delete(m);
            }
            lineUsed_ = 0;
            dropping_ = false;
        } else if (c != '\r') {
            if (lineUsed_ + 1 < sizeof(lineBuf_) && !dropping_) {
                lineBuf_[lineUsed_++] = c;
            } else {
                dropping_ = true;
            }
        }
    }
}

} // namespace npfactory
