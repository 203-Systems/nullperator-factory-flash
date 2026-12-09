#include "display_ui.h"
#include "display/display.h"
#include "factory_config.h"
#include "font5x7.h"
#include "font_cn.h"

#include <algorithm>
#include <cmath>
#include <cstdio>
#include <cstring>
#include <esp_heap_caps.h>
#include <esp_lcd_panel_io.h>
#include <esp_lcd_panel_ops.h>
#include <freertos/FreeRTOS.h>
#include <freertos/semphr.h>

namespace npfactory {

namespace {

constexpr int kW = kDisplayWidth;
constexpr int kH = kDisplayHeight;
constexpr int kStripeRows = 24;

// ST7789 SPI transmits RGB565 MSB first.
constexpr uint16_t rgb565(uint8_t r, uint8_t g, uint8_t b) {
    const uint16_t raw = static_cast<uint16_t>(
        ((r & 0xF8U) << 8) | ((g & 0xFCU) << 3) | (b >> 3));
    return static_cast<uint16_t>((raw >> 8) | (raw << 8));
}

constexpr uint16_t kBg = rgb565(10, 13, 18);
constexpr uint16_t kHeaderBg = rgb565(20, 25, 34);
constexpr uint16_t kPanelBg = rgb565(18, 22, 30);
constexpr uint16_t kBorder = rgb565(56, 68, 86);
constexpr uint16_t kWhite = rgb565(255, 255, 255);
constexpr uint16_t kBlack = rgb565(0, 0, 0);
constexpr uint16_t kDim = rgb565(148, 163, 184);
constexpr uint16_t kTileIdle = rgb565(30, 38, 52);
constexpr uint16_t kKeyIdle = rgb565(42, 50, 66);
constexpr uint16_t kPureRed = rgb565(255, 0, 0);
constexpr uint16_t kPureGreen = rgb565(0, 255, 0);
constexpr uint16_t kPureBlue = rgb565(0, 0, 255);
constexpr uint16_t kMagenta = rgb565(255, 0, 255);
constexpr uint16_t kCyan = rgb565(34, 211, 238);
constexpr uint16_t kGreen = rgb565(20, 150, 68);
constexpr uint16_t kBrightGreen = rgb565(74, 222, 128);
constexpr uint16_t kYellow = rgb565(250, 204, 21);
constexpr uint16_t kAmber = rgb565(245, 158, 11);
constexpr uint16_t kRed = rgb565(212, 36, 36);

bool IRAM_ATTR onColorTransDone(esp_lcd_panel_io_handle_t,
                                esp_lcd_panel_io_event_data_t*, void* ctx) {
    BaseType_t woke = pdFALSE;
    xSemaphoreGiveFromISR(static_cast<SemaphoreHandle_t>(ctx), &woke);
    return woke == pdTRUE;
}

} // namespace

bool DisplayUi::init() {
    if (NullperatorHAL::Display::Init() != ESP_OK) {
        ok_ = false;
        return false;
    }
    auto io = NullperatorHAL::Display::GetPanelIO();
    if (!io || esp_lcd_panel_io_tx_param(io, 0x00, nullptr, 0) != ESP_OK) {
        ok_ = false;
        return false;
    }

    SemaphoreHandle_t sem = xSemaphoreCreateBinary();
    if (!sem) {
        ok_ = false;
        return false;
    }
    frameDoneSem_ = sem;

    canvas_ = static_cast<uint16_t*>(
        heap_caps_malloc(kW * kH * sizeof(uint16_t), MALLOC_CAP_INTERNAL | MALLOC_CAP_8BIT));
    stripe_ = static_cast<uint16_t*>(
        heap_caps_malloc(kW * kStripeRows * sizeof(uint16_t), MALLOC_CAP_DMA | MALLOC_CAP_INTERNAL));
    if (!canvas_ || !stripe_) {
        ok_ = false;
        return false;
    }

    esp_lcd_panel_io_callbacks_t cbs = {};
    cbs.on_color_trans_done = onColorTransDone;
    if (esp_lcd_panel_io_register_event_callbacks(io, &cbs, sem) != ESP_OK) {
        ok_ = false;
        return false;
    }

    fill(kBg);
    ok_ = present();
    if (ok_) {
        // Quick 3-step PWM ramp exercises DISPLAY_BL_PIN dimming smoothly before staying bright.
        (void)NullperatorHAL::Display::SetBrightness(80);
        vTaskDelay(pdMS_TO_TICKS(35));
        (void)NullperatorHAL::Display::SetBrightness(155);
        vTaskDelay(pdMS_TO_TICKS(35));
        (void)NullperatorHAL::Display::SetBrightness(230);
    }
    return ok_;
}

bool DisplayUi::present() {
    auto panel = NullperatorHAL::Display::GetPanel();
    auto sem = static_cast<SemaphoreHandle_t>(frameDoneSem_);
    if (!panel || !sem || !canvas_ || !stripe_) return false;

    for (int y = 0; y < kH; y += kStripeRows) {
        const int rows = std::min(kStripeRows, kH - y);
        std::memcpy(stripe_, canvas_ + y * kW, static_cast<size_t>(kW * rows) * sizeof(uint16_t));
        while (xSemaphoreTake(sem, 0) == pdTRUE) {}
        if (esp_lcd_panel_draw_bitmap(panel, 0, y, kW, y + rows, stripe_) != ESP_OK) {
            return false;
        }
        if (xSemaphoreTake(sem, pdMS_TO_TICKS(300)) != pdTRUE) {
            return false;
        }
    }
    return true;
}

void DisplayUi::fill(uint16_t color) {
    if (!canvas_) return;
    std::fill(canvas_, canvas_ + (kW * kH), color);
}

void DisplayUi::rect(int x, int y, int w, int h, uint16_t color) {
    if (!canvas_ || w <= 0 || h <= 0) return;
    const int x0 = std::max(0, x);
    const int y0 = std::max(0, y);
    const int x1 = std::min(kW, x + w);
    const int y1 = std::min(kH, y + h);
    for (int row = y0; row < y1; ++row) {
        uint16_t* line = canvas_ + row * kW;
        for (int col = x0; col < x1; ++col) {
            line[col] = color;
        }
    }
}

void DisplayUi::frameRect(int x, int y, int w, int h, uint16_t color) {
    rect(x, y, w, 1, color);
    rect(x, y + h - 1, w, 1, color);
    rect(x, y, 1, h, color);
    rect(x + w - 1, y, 1, h, color);
}

void DisplayUi::ascii(int x, int y, const char* text, uint16_t color, int scale) {
    if (!text) return;
    for (; *text && x + 5 * scale <= kW; ++text, x += 6 * scale) {
        const uint8_t* glyph = factory_glyph(*text);
        for (int col = 0; col < 5; ++col) {
            for (int row = 0; row < 7; ++row) {
                if (glyph[col] & (1U << row)) {
                    rect(x + col * scale, y + row * scale, scale, scale, color);
                }
            }
        }
    }
}

void DisplayUi::cnText(int x, int y, const char* utf8, uint16_t color, int scale) {
    if (!utf8) return;
    const auto* p = reinterpret_cast<const uint8_t*>(utf8);
    while (*p) {
        uint32_t cp = *p++;
        if (cp >= 0xE0 && cp < 0xF0) {
            cp = ((cp & 0x0F) << 12) | ((p[0] & 0x3F) << 6) | (p[1] & 0x3F);
            p += 2;
        } else if (cp >= 0xC0 && cp < 0xE0) {
            cp = ((cp & 0x1F) << 6) | (p[0] & 0x3F);
            ++p;
        }
        const auto& g = cnGlyph(cp);
        if (x + g.width * scale > kW) break;
        for (int row = 0; row < 16; ++row) {
            for (int col = 0; col < g.width; ++col) {
                if (g.rows[row] & (1U << col)) {
                    rect(x + col * scale, y + row * scale, scale, scale, color);
                }
            }
        }
        x += (g.width + 1) * scale;
    }
}

void DisplayUi::drawMiniCard(int x, int y, int w, int h, int8_t verdict,
                             const char* titleCn, const char* valueText, bool valueIsCn) {
    const uint16_t bg = verdict == 1 ? kGreen : verdict == 0 ? kRed : kTileIdle;
    const uint16_t bd = verdict == 1 ? kBrightGreen : verdict == 0 ? kRed : kBorder;
    rect(x, y, w, h, bg);
    frameRect(x, y, w, h, bd);

    // Top row: concise title + pass/fail dot
    cnText(x + 4, y + 1, titleCn, kWhite);
    if (verdict == 1) {
        ascii(x + w - 15, y + 4, "OK", kBrightGreen);
    } else if (verdict == 0) {
        ascii(x + w - 15, y + 4, "NG", kYellow);
    } else {
        rect(x + w - 10, y + 5, 5, 5, kAmber);
    }

    // Bottom row: live numeric / status reading
    const uint16_t valColor = verdict == 1 ? kWhite : verdict == 0 ? kYellow : kCyan;
    if (valueIsCn) {
        cnText(x + 4, y + 11, valueText, valColor);
    } else {
        ascii(x + 4, y + 17, valueText, valColor);
    }
}

void DisplayUi::drawButtonBox(int x, int y, int w, int h, const char* label,
                              bool down, bool done, bool finishKey) {
    const uint16_t bg = down ? kCyan : done ? kGreen : kKeyIdle;
    const uint16_t fg = down ? kBlack : kWhite;
    rect(x, y, w, h, bg);
    frameRect(x, y, w, h, down ? kWhite : finishKey ? kYellow : done ? kBrightGreen : kBorder);
    const int tw = static_cast<int>(std::strlen(label)) * 6 - 1;
    const int tx = x + std::max(2, (w - tw) / 2);
    const int ty = y + std::max(2, (h - 7) / 2);
    ascii(tx, ty, label, fg);
}

void DisplayUi::renderOverlay(const UiState& state) {
    fill(kBg);
    rect(0, 0, kW, 28, kHeaderBg);
    cnText(10, 6, "零序出厂激活", kWhite);

    const TriggerKey key = state.activatedBy != TriggerKey::None
                               ? state.activatedBy
                               : state.hold.activeKey;
    const char* keyTag = key == TriggerKey::Func    ? "FUNC"
                         : key == TriggerKey::Start ? "START"
                                                    : "KEY";
    rect(176, 5, 54, 18, kYellow);
    ascii(176 + (54 - static_cast<int>(std::strlen(keyTag)) * 6) / 2, 10, keyTag, kBlack);

    const bool charging = state.hold.showOverlay &&
                          (state.installStage == InstallStage::Idle ||
                           state.installStage == InstallStage::Failed) &&
                          state.hold.action != HoldAction::Activate;

    const char* title = "正在校验 Launcher";
    const char* sub = "请保持供电 勿拔USB";
    uint16_t barColor = kYellow;

    if (charging) {
        title = "长按 START 进入零序";
        sub = "按住右下 START 满 1 秒激活";
    } else if (state.installStage == InstallStage::SelectProduct) {
        title = "正在校验零序主固件";
    } else if (state.installStage == InstallStage::SaveBoot) {
        title = "正在保存开机设置";
    } else if (state.installStage == InstallStage::Ready) {
        title = state.hold.anyDown ? "已激活 请松开 START" : "正在重启进入零序";
        sub = state.hold.anyDown ? "松开 START 后自动重启" : "即将进入 NullPerator";
        barColor = kBrightGreen;
    } else if (state.installStage == InstallStage::Failed) {
        title = "激活失败 长按重试";
        sub = "请检查 Launcher 与主固件";
        barColor = kRed;
    }

    cnText(18, 72, title, kWhite);
    cnText(18, 162, sub, kDim);

    rect(18, 114, 204, 16, kKeyIdle);
    frameRect(18, 114, 204, 16, kBorder);
    if (charging) {
        const int fillW = std::clamp(200 * state.hold.holdPercent / 100, 0, 200);
        rect(20, 116, fillW, 12, barColor);
        char pct[16];
        std::snprintf(pct, sizeof(pct), "%d%%", state.hold.holdPercent);
        ascii(108, 138, pct, kYellow);
    } else if (state.installStage == InstallStage::Ready) {
        rect(20, 116, 200, 12, kBrightGreen);
        ascii(96, 138, "100% OK", kBrightGreen);
    } else if (state.installStage != InstallStage::Failed) {
        const int span = 160;
        const int pos = static_cast<int>((state.nowMs / 6) % (span * 2));
        const int x = pos <= span ? pos : (span * 2 - pos);
        rect(20 + x, 116, 40, 12, kYellow);
    } else {
        rect(20, 116, 200, 12, kRed);
    }
}

bool DisplayUi::render(const UiState& state) {
    if (!ok_) return false;

    const bool showOverlay =
        (state.installStage != InstallStage::Idle) || state.hold.showOverlay;
    if (showOverlay) {
        renderOverlay(state);
        ok_ = present();
        return ok_;
    }

    fill(kBg);

    // 1. Header bar (y=0..18): Title + MAC tail + Live Audio Route badge
    rect(0, 0, kW, 19, kHeaderBg);
    cnText(4, 1, "零序工测", kWhite);
    const size_t macLen = state.deviceMac ? std::strlen(state.deviceMac) : 0;
    const char* macTail = macLen >= 6 ? (state.deviceMac + macLen - 6) : "";
    char macStr[16];
    std::snprintf(macStr, sizeof(macStr), "#%.8s", macTail);
    ascii(74, 6, macStr, kDim);

    // Audio route badge in top-right (HP L / HP R / SPK ON / WAIT)
    const bool isHp = state.audio.route == AudioOutputRoute::Headphone;
    const bool isSpk = state.audio.route == AudioOutputRoute::Speaker;
    const uint16_t audBg = isHp ? kCyan : isSpk ? kGreen : kTileIdle;
    const uint16_t audFg = isHp ? kBlack : kWhite;
    rect(166, 2, 70, 15, audBg);
    const char* audTxt = isHp ? (state.audio.activeChannel == 'R' ? "HP:R" : "HP:L")
                              : isSpk ? "SPK ON"
                                      : "AUD..";
    ascii(176, 6, audTxt, audFg);

    // 2. Screen Visual Inspection Color Strip (y=19..24, 8x30px RGB/CMY/W/K)
    constexpr uint16_t kColorBars[8] = {
        kPureRed, kPureGreen, kPureBlue, kYellow, kCyan, kMagenta, kWhite, kBlack
    };
    for (int i = 0; i < 8; ++i) {
        rect(i * 30, 19, 30, 6, kColorBars[i]);
    }

    // 3. 8-Card Symmetric Auto-Test Dashboard (Row 1: 4 cards y=26..51, Row 2: 4 cards y=54..79)
    const int8_t btnV = state.run ? state.run->results[TestButtons] : -1;
    const int8_t micV = state.run ? state.run->results[TestMicrophone] : -1;
    const int8_t midiV = state.run ? state.run->results[TestMidi] : -1;
    const int8_t sdV = state.run ? state.run->results[TestSdCard] : -1;
    const int8_t batV = state.run ? state.run->results[TestBattery] : -1;
    const int8_t imuV = state.run ? state.run->results[TestImu] : -1;
    const int8_t wifiV = state.run ? state.run->results[TestWifi] : -1;
    const int8_t psramV = state.run ? state.run->results[TestPsram] : -1;

    char btnVal[24], micVal[24], midiVal[24], sdVal[24], batVal[32], imuVal[32], wifiVal[32], psramVal[24];
    std::snprintf(btnVal, sizeof(btnVal), "%d/%d", state.buttonCount, BtnCount);
    std::snprintf(micVal, sizeof(micVal), "%d/%d", state.mic.clicks, kMicClicksNeeded);
    if (state.midi.passed) {
        std::snprintf(midiVal, sizeof(midiVal), "LOOP");
    } else {
        std::snprintf(midiVal, sizeof(midiVal), "T%u", static_cast<unsigned>(state.midi.sentFrames % 1000));
    }

    if (state.sd.passed) {
        if (state.sd.capacityMb >= 1024) {
            const unsigned gb = static_cast<unsigned>((state.sd.capacityMb + 512U) / 1024U);
            std::snprintf(sdVal, sizeof(sdVal), "%uG RW", std::min(gb, 999U));
        } else {
            std::snprintf(sdVal, sizeof(sdVal), "%uM RW", std::min(static_cast<unsigned>(state.sd.capacityMb), 999U));
        }
    } else if (state.sd.failed) {
        std::snprintf(sdVal, sizeof(sdVal), "RW ERR");
    } else {
        std::snprintf(sdVal, sizeof(sdVal), "NO SD");
    }

    const char* chgTag = state.power.charge == ChargeStatus::Charging ? "CHG"
                         : state.power.charge == ChargeStatus::Full   ? "FUL"
                         : state.power.charge == ChargeStatus::Idle   ? "OFF"
                                                                      : "ERR";
    if (state.power.voltageValid) {
        const int cV = std::clamp(static_cast<int>(state.power.voltageV * 100.0f + 0.5f), 0, 999);
        std::snprintf(batVal, sizeof(batVal), "%d.%02d %s", cV / 100, cV % 100, chgTag);
    } else {
        std::snprintf(batVal, sizeof(batVal), "-- %s", chgTag);
    }

    if (state.imu.present) {
        const int g10 = std::clamp(static_cast<int>(state.imu.accelNormG * 10.0f + 0.5f), 0, 99);
        const int peakDps = std::clamp(static_cast<int>(state.imu.peakGyroDps + 0.5f), 0, 999);
        if (state.imu.passed) {
            std::snprintf(imuVal, sizeof(imuVal), "%d.%dg %d", g10 / 10, g10 % 10, peakDps);
        } else {
            std::snprintf(imuVal, sizeof(imuVal), "%d.%dg MOV", g10 / 10, g10 % 10);
        }
    } else {
        std::snprintf(imuVal, sizeof(imuVal), "NO CHIP");
    }

    if (state.wifi.passed) {
        const int rssi = std::clamp(state.wifi.bestRssi, -120, 0);
        const int aps = std::clamp(state.wifi.apCount, 0, 99);
        std::snprintf(wifiVal, sizeof(wifiVal), "%dd %d", rssi, aps);
    } else if (state.wifi.failed) {
        std::snprintf(wifiVal, sizeof(wifiVal), "ERR");
    } else {
        std::snprintf(wifiVal, sizeof(wifiVal), "SCAN..");
    }

    if (state.psram.passed) {
        std::snprintf(psramVal, sizeof(psramVal), "%uM RW", static_cast<unsigned>(std::min<uint32_t>(state.psram.sizeMb, 99U)));
    } else if (state.psram.failed) {
        std::snprintf(psramVal, sizeof(psramVal), "%uM NG", static_cast<unsigned>(std::min<uint32_t>(state.psram.sizeMb, 99U)));
    } else {
        std::snprintf(psramVal, sizeof(psramVal), "TEST..");
    }

    // Row 1: 4 compact cards (57px wide x 26px tall)
    drawMiniCard(3, 26, 57, 26, btnV, "按键", btnVal);
    drawMiniCard(62, 26, 57, 26, micV, "麦克", micVal);
    drawMiniCard(121, 26, 57, 26, midiV, "MIDI", midiVal);
    drawMiniCard(180, 26, 57, 26, sdV, "SD卡", sdVal);

    // Row 2: 4 compact cards (57px wide x 26px tall)
    drawMiniCard(3, 54, 57, 26, batV, "电池", batVal);
    drawMiniCard(62, 54, 57, 26, imuV, "陀螺", imuVal);
    drawMiniCard(121, 54, 57, 26, wifiV, "WiFi", wifiVal);
    drawMiniCard(180, 54, 57, 26, psramV, "内存", psramVal);

    // 4. Physical 11-Button Silhouette Map (y=82..185): Back LB/RB + Front 8 + Bottom FUNC
    rect(3, 82, 234, 103, kPanelBg);
    frameRect(3, 82, 234, 103, kBorder);

    auto drawBtn = [&](int x, int y, int w, int h, ButtonId id, const char* customLabel = nullptr, bool finishKey = false) {
        const uint64_t bit = 1ULL << static_cast<int>(id);
        drawButtonBox(x, y, w, h, customLabel ? customLabel : kButtonLabels[id],
                      (state.buttonsDown & bit) != 0,
                      (state.buttonsDone & bit) != 0,
                      finishKey);
    };

    // Top row inside key map: Back shoulder/rear buttons LB & RB
    drawBtn(10, 86, 86, 15, BtnLb, "BACK LB");
    drawBtn(144, 86, 86, 15, BtnRb, "BACK RB");

    // Left: D-Pad
    drawBtn(42, 105, 28, 22, BtnUp);
    drawBtn(11, 130, 28, 22, BtnLeft);
    drawBtn(73, 130, 28, 22, BtnRight);
    drawBtn(42, 155, 28, 22, BtnDown);

    // Right upper diagonal: B (Option) / A (Enter)
    drawBtn(122, 118, 38, 22, BtnB);
    drawBtn(176, 105, 38, 22, BtnA);

    // Right lower pair: SELECT / START* (hold 1s to finish & enter NullPerator!)
    drawBtn(116, 146, 44, 19, BtnSelect);
    drawBtn(166, 146, 62, 19, BtnStart, "START*", true);

    // Bottom edge: FUNC (power button next to USB-C)
    drawBtn(116, 168, 112, 14, BtnFunc, "FUNC(PWR)");

    // 5. Live Mic VU + Audio L/R Output Strip (y=188..211)
    rect(3, 188, 234, 23, kPanelBg);
    frameRect(3, 188, 234, 23, kBorder);

    // Mic live bar & 3 click squares (left side)
    ascii(7, 192, "MIC", kDim);
    for (int i = 0; i < kMicClicksNeeded; ++i) {
        const bool hit = i < state.mic.clicks;
        rect(28 + i * 11, 191, 8, 8, hit ? kBrightGreen : kKeyIdle);
        frameRect(28 + i * 11, 191, 8, 8, hit ? kWhite : kBorder);
    }
    const int liveRms = static_cast<int>(std::sqrt(static_cast<double>(state.mic.livePower)));
    char rmsBuf[16];
    std::snprintf(rmsBuf, sizeof(rmsBuf), "R:%d", std::min(liveRms, 9999));
    ascii(64, 192, rmsBuf, state.mic.error ? kRed : kCyan);

    rect(7, 202, 134, 6, kKeyIdle);
    const int micBarPx = std::clamp(liveRms / 8, 0, 134);
    if (micBarPx > 0) {
        rect(7, 202, micBarPx, 6, micV == 1 ? kBrightGreen : kCyan);
    }

    // Audio Output L/R indicator (right side, x=148..233)
    const bool lOn = isSpk || (isHp && state.audio.activeChannel == 'L');
    const bool rOn = isSpk || (isHp && state.audio.activeChannel == 'R');
    rect(148, 191, 40, 17, lOn ? (isHp ? kCyan : kGreen) : kKeyIdle);
    frameRect(148, 191, 40, 17, lOn ? kWhite : kBorder);
    ascii(157, 196, isHp ? "HP L" : "SPK", lOn && isHp ? kBlack : kWhite);

    rect(192, 191, 41, 17, rOn ? (isHp ? kCyan : kGreen) : kKeyIdle);
    frameRect(192, 191, 41, 17, rOn ? kWhite : kBorder);
    ascii(201, 196, isHp ? "HP R" : "OUT", rOn && isHp ? kBlack : kWhite);

    // 6. Bottom Single-Glance Guidance Banner (y=214..237)
    const bool allPassed = state.run && state.run->passed();
    const bool anyFailed = (btnV == 0) || (micV == 0) || (midiV == 0) || (sdV == 0) ||
                           (batV == 0) || (imuV == 0) || (wifiV == 0) || (psramV == 0);
    if (allPassed) {
        rect(3, 214, 234, 24, kYellow);
        cnText(6, 218, "全通 听音看屏 长按START", kBlack);
    } else if (anyFailed) {
        rect(3, 214, 234, 24, kRed);
        cnText(8, 218, "有异常项 检查或长按START", kWhite);
    } else if (btnV == 1 && micV == 1 && sdV < 0) {
        rect(3, 214, 234, 24, kCyan);
        cnText(14, 218, "请插 microSD 卡测读写", kBlack);
    } else if (btnV == 1 && micV == 1 && midiV < 0) {
        rect(3, 214, 234, 24, kCyan);
        cnText(14, 218, "请插 3.5mm MIDI 回环线", kBlack);
    } else if (btnV == 1 && micV == 1 && imuV < 0) {
        rect(3, 214, 234, 24, kAmber);
        cnText(14, 218, "请轻晃机身测陀螺仪", kBlack);
    } else if (btnV == 1 && micV < 0) {
        rect(3, 214, 234, 24, kAmber);
        cnText(14, 218, "轻敲麦克风或说话测麦", kBlack);
    } else {
        rect(3, 214, 234, 24, kTileIdle);
        frameRect(3, 214, 234, 24, kBorder);
        cnText(6, 218, "按11键 晃机 插SD/MIDI", kWhite);
    }

    // Screen perimeter corner markers (1px white) for instant LCD alignment inspection.
    rect(0, 0, 4, 1, kWhite);
    rect(0, 0, 1, 4, kWhite);
    rect(kW - 4, 0, 4, 1, kWhite);
    rect(kW - 1, 0, 1, 4, kWhite);
    rect(0, kH - 1, 4, 1, kWhite);
    rect(0, kH - 4, 1, 4, kWhite);
    rect(kW - 4, kH - 1, 4, 1, kWhite);
    rect(kW - 1, kH - 4, 1, 4, kWhite);

    ok_ = present();
    return ok_;
}

} // namespace npfactory
