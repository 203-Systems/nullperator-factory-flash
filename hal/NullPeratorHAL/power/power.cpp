#include "power/power.h"
#include "system/system.h"
#include "board/pins.h"
#include "esp_adc/adc_cali.h"
#include "esp_adc/adc_cali_scheme.h"
#include "esp_adc/adc_oneshot.h"
#include "esp_log.h"
#include "esp_timer.h"
#include <algorithm>
#include <array>
#include <cmath>

static const char *TAG = "NP_POWER";

namespace NullperatorHAL::Power {
static adc_oneshot_unit_handle_t adcHandle = nullptr;
static adc_cali_handle_t adcCaliHandle = nullptr;
constexpr int64_t kSampleIntervalUs = 1'000'000;
static int64_t lastSampleUs = -kSampleIntervalUs;
static bool lastSampleValid = false;
static float filteredVoltage = 0.0F;
static uint8_t filteredPercentage = 0;
static_assert(BATT_VOLTAGE_FULL > BATT_VOLTAGE_CUTOFF && BATT_VOLTAGE_DIV > 0);

esp_err_t Init() {
  if (adcHandle) {
    return ESP_OK;
  }

  adc_oneshot_unit_init_cfg_t init_config = {
      .unit_id = ADC_UNIT_1,
      .ulp_mode = ADC_ULP_MODE_DISABLE,
  };

  esp_err_t ret = adc_oneshot_new_unit(&init_config, &adcHandle);
  if (ret != ESP_OK) {
    ESP_LOGE(TAG, "Failed to initialize ADC unit: %s", esp_err_to_name(ret));
    return ret;
  }

  adc_oneshot_chan_cfg_t chan_config = {
      .atten = ADC_ATTEN_DB_12,
      .bitwidth = ADC_BITWIDTH_12,
  };

  ret = adc_oneshot_config_channel(adcHandle, BATT_VOLTAGE_ADC_CHANNEL,
                                   &chan_config);
  if (ret != ESP_OK) {
    ESP_LOGE(TAG, "Failed to configure ADC channel: %s", esp_err_to_name(ret));
    return ret;
  }

  adc_cali_curve_fitting_config_t cali_config = {
      .unit_id = ADC_UNIT_1,
      .atten = ADC_ATTEN_DB_12,
      .bitwidth = ADC_BITWIDTH_12,
  };

  ret = adc_cali_create_scheme_curve_fitting(&cali_config, &adcCaliHandle);
  if (ret != ESP_OK) {
    ESP_LOGW(TAG, "ADC calibration not available, using raw values");
    adcCaliHandle = nullptr;
  }

  ESP_LOGI(TAG, "Power management initialized");
  return ESP_OK;
}

float GetBatteryVoltage() {
  if (!adcHandle) {
    return 0.0f;
  }

  // Voltage and percentage getters share one sample, even when the first UI
  // frame and lifecycle service read back-to-back. Failures are cached too.
  const int64_t nowUs = esp_timer_get_time();
  if (nowUs - lastSampleUs < kSampleIntervalUs)
    return lastSampleValid ? filteredVoltage : 0.0F;
  lastSampleUs = nowUs;
  lastSampleValid = false;

  // A short median burst rejects isolated ADC spikes without a sampling delay.
  std::array<int, 9> samples{};
  for (int &raw : samples) {
    const esp_err_t ret =
        adc_oneshot_read(adcHandle, BATT_VOLTAGE_ADC_CHANNEL, &raw);
    if (ret != ESP_OK) {
      ESP_LOGE(TAG, "Failed to read ADC: %s", esp_err_to_name(ret));
      return 0.0F;
    }
  }
  std::sort(samples.begin(), samples.end());
  const int raw = samples[samples.size() / 2];

  int voltage_mv = 0;
  if (adcCaliHandle) {
    const esp_err_t ret =
        adc_cali_raw_to_voltage(adcCaliHandle, raw, &voltage_mv);
    if (ret != ESP_OK) {
      ESP_LOGE(TAG, "Failed to calibrate ADC: %s", esp_err_to_name(ret));
      return 0.0F;
    }
  } else {
    voltage_mv = (raw * 3300) / 4095;
  }
  if (voltage_mv <= 0)
    return 0.0F;

  const float voltage = (voltage_mv / 1000.0F) / BATT_VOLTAGE_DIV;
  const bool firstSample = filteredVoltage <= 0.0F;
  // Seed immediately at boot; subsequent 1 Hz samples follow with an ~8 s
  // time constant so audio/display load changes do not jerk the battery meter.
  filteredVoltage = firstSample
                        ? voltage
                        : filteredVoltage + (voltage - filteredVoltage) / 8.0F;
  const float percentage = std::clamp(
      100.0F * (filteredVoltage - BATT_VOLTAGE_CUTOFF) /
          (BATT_VOLTAGE_FULL - BATT_VOLTAGE_CUTOFF),
      0.0F, 100.0F);
  // One percentage point of hysteresis prevents rounding-boundary chatter.
  // Near empty, round directly: hysteresis must not hold a critical 1% at 2%.
  if (firstSample || percentage < 3.0F ||
      std::fabs(percentage - filteredPercentage) >= 1.0F)
    filteredPercentage = static_cast<uint8_t>(std::lround(percentage));
  lastSampleValid = true;
  return filteredVoltage;
}

uint8_t GetBatteryPercentage() {
  return GetBatteryVoltage() > 0.0F ? filteredPercentage : 0;
}

bool ReadBatteryState(float &voltage, uint8_t &percentage) {
  const float sample = GetBatteryVoltage();
  if (sample <= 0.0F)
    return false;
  voltage = sample;
  percentage = filteredPercentage;
  return true;
}

bool ReadChargingState(bool &charging) {
  uint16_t level = 0;
  if (!NullperatorHAL::System::ReadIOExpanderChecked(level))
    return false;

  // LGS4084H CHRG is active-low. Input::Init only inverts button pins, not
  // CHRG/FULL, so this bit still represents the physical charging signal.
  charging = (level & (1U << PCA_BTN_CHRG)) == 0;
  return true;
}

bool IsCharging() {
  bool charging = false;
  return ReadChargingState(charging) && charging;
}
} // namespace NullperatorHAL::Power
