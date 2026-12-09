#pragma once

#include "audio/audio.h"
#include "display/display.h"
#include "imu/imu.h"
#include "input/input.h"
#include "midi/midi.h"
#include "power/power.h"
#include "storage/storage.h"
#include "system/system.h"
#include "esp_err.h"

namespace NullperatorHAL {
esp_err_t Init();
}
