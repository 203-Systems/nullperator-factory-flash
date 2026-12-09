# NullPerator HAL

[English](README.md) | [简体中文](README.zh-CN.md)

NullPeratorHAL is the ESP-IDF hardware layer for the NullPerator ESP32-S3 board. It provides buttons and headphone detection, battery readings, ES8389 audio, a 240 × 240 ST7789 display, SD storage, UART MIDI, and shared I2C access. Your application owns rendering, audio processing, MIDI parsing, USB, and scheduling.

The public namespace and header remain `NullperatorHAL` and `nullperatorHAL.h`, matching the existing NullPerator firmware.

## Requirements

- NullPerator hardware matching [board/pins.h](board/pins.h).
- ESP-IDF **5.3.x**, ESP32-S3 tools, and Component Manager enabled. The manifest deliberately limits IDF to `>=5.3.0,<5.4.0`; later versions have not been verified.
- C++17 or later; include HAL headers from `.cpp` files.
- `espressif/esp_codec_dev` **1.5.4**, fetched by Component Manager. The IO expander driver is included here and needs no external expander component.

## Quick start

Add the component to your firmware:

```sh
mkdir -p components
git submodule add https://github.com/203-Systems/NullPeratorHAL.git components/NullPeratorHAL
```

For a firmware that already has this submodule, run `git submodule update --init --recursive`. Without a parent Git repository, use `git clone` instead of `git submodule add`.

Root `CMakeLists.txt`:

```cmake
cmake_minimum_required(VERSION 3.16)
include($ENV{IDF_PATH}/tools/cmake/project.cmake)
project(my_nullperator_firmware)
```

`main/CMakeLists.txt`:

```cmake
idf_component_register(SRCS "main.cpp" INCLUDE_DIRS "." REQUIRES NullPeratorHAL)
```

The `REQUIRES` name must match the component directory name. Headers are relative to the HAL root; no NullPerator application source tree is required.

For a complete application, build [examples/basic](examples/basic). From this repository in an activated ESP-IDF shell:

```sh
cd examples/basic
idf.py set-target esp32s3
idf.py build
idf.py -p <PORT> flash monitor
```

Replace `<PORT>` with the board's serial port. The example initializes the HAL, then logs battery voltage, charge percentage, A/Func buttons, headphone state, and SD mount state once per second when a battery sample is available. The display stays dark and audio output stays off. This is a standalone firmware example; it does not include Launcher partitioning or app metadata.

## Initialization and errors

```cpp
#include "nullperatorHAL.h"

extern "C" void app_main() {
    const esp_err_t result = NullperatorHAL::Init();
    if (result != ESP_OK) return;
    // Start application tasks here.
}
```

`Init()` initializes System → Power → Input → Audio → Display → IMU → Storage → MIDI. System failure stops initialization. Other errors are logged and the first error is returned, except that an SD mount failure is nonfatal. Check each module separately if you need its result. Call `System::Init()` before Power, Input, Audio, or IMU when initializing modules individually.

Current compatibility behavior is intentionally preserved: a missing IO expander or IMU can be logged without failing aggregate initialization. Expander writes can report success while the expander is absent. `Init() == ESP_OK` alone does not prove all peripherals are present. Repeated aggregate initialization is not a reset API; coordinate all access in your application.

## Module reference

| Module | Public header | Behavior |
| --- | --- | --- |
| System | [system/system.h](system/system.h) | Shared I2C master and PCA9555-compatible expander; `GetI2CBus()` exposes the native handle. |
| Power | [power/power.h](power/power.h) | Filtered battery voltage and percentage; checked battery/charging reads. |
| Input | [input/input.h](input/input.h) | Ten expander buttons, Func GPIO, and debounced headphone detection. |
| Audio | [audio/audio.h](audio/audio.h) | ES8389 routing, volume, native I2S TX/RX handles. |
| Display | [display/display.h](display/display.h) | Native LCD panel/IO handles, brightness, gamma. |
| Storage | [storage/storage.h](storage/storage.h) | FAT mount at `/sdcard` on 4-bit SDMMC; no formatting on mount failure. |
| MIDI | [midi/midi.h](midi/midi.h) | UART2 at 31,250 baud, raw byte send/receive. |
| IMU | [imu/imu.h](imu/imu.h) | LSM6DS3TR-C identification only; `GetData()` returns zeroed data. |

### Buttons and battery

`Input::GetButtonState(&headphones)` returns booleans that are true while buttons are held. Poll continuously: headphone insertion/removal requires a stable level for 500 ms and advances only when this function is called. The HAL does not implement application key repeats or automatic audio routing.

Use `Power::ReadBatteryState(voltage, percentage)` and `ReadChargingState(charging)` when failure matters: they return false and leave output arguments unchanged if unavailable. Battery samples are shared and refreshed at most once per second. Compatibility getters return zero on unavailable battery readings, and `IsCharging()` returns false on unavailable charging reads. Percentage is an estimate from voltage, not a fuel-gauge measurement.

### Audio

Output uses signed 16-bit, interleaved stereo PCM at **44,100 Hz** on I2S0. `Audio::Init()` enables TX and leaves input/output modes off. Select `OUTPUT_HEADPHONE` or `OUTPUT_SPEAKER`, check the return value, and feed `GetTxChannel()` using `i2s_channel_write()`. The application must keep audio flowing and handle partial transfers. Volume is clamped to 0–100; `GetVolume()` reports the requested value even when the codec write failed.

Input modes are `INPUT_OFF`, `INPUT_ONBOARD_MIC`, `INPUT_EARPHONE_MIC`, and `INPUT_LINE_IN`. RX is configured but not enabled by the HAL. Stop and disable RX before `SetInputMode()`, then enable RX and read `GetRxChannel()` yourself. Microphone modes use mono left-slot data; line input uses stereo. Headphone output and line input share the jack: selecting either disables the conflicting mode. The application coordinates all routing and stream changes. USB audio/MIDI is outside this component.

### Display

The panel is **240 × 240**, 16-bit RGB565 over SPI2. `Display::Init()` leaves brightness at zero. Draw using `esp_lcd_panel_draw_bitmap(Display::GetPanel(), ...)`, then call `SetBrightness(0..255)`. Native panel transfers can be asynchronous; keep DMA-capable pixel buffers valid until the transfer completes and coordinate callbacks through `GetPanelIO()`.

`SetGammaCurve()` accepts ST7789 GAMSET values `0x01`, `0x02`, `0x04`, or `0x08`; initialization selects `0x04` (gamma 2.5). The HAL provides no framebuffer renderer or presentation wrapper.

### Storage, MIDI, and sleep

Check `Storage::IsMounted()` before using standard file I/O at `/sdcard`. `GetCapacity()` returns total capacity in bytes. Mount state is cached; there is no hot-plug manager or unmount API.

`MIDI::Send(data, length)` sends raw UART bytes; `Receive(buffer, size, timeoutMs)` returns the native UART byte count/error and takes milliseconds. MIDI message framing and parsing belong to the application.

`System::EnterDeepSleep()` blanks the display and enters ESP32 deep sleep with active-low Func wake on GPIO8. It uses fatal error checks internally. Stop application streams and tasks before calling it.

## Hardware resources

[board/pins.h](board/pins.h) is the source of pin assignments.

| Resource | Owner / pins |
| --- | --- |
| I2C0 | System, SDA47 / SCL48; expander and codec share this bus |
| I2S0 | Audio, MCLK45 / DOUT40 / DIN38 / BCLK41 / LRCK39 |
| SPI2 | Display, DC17 / SCK18 / MOSI21 / reset0 |
| LEDC timer0/channel0 | Display backlight GPIO10 |
| ADC1 channel0 | Battery GPIO1, divide-by-two input |
| SDMMC | CLK16 / CMD12 / D0=11 / D1=13 / D2=15 / D3=14 |
| UART2 | MIDI TX46 / RX42 |
| GPIO8 / GPIO9 | Func button / headphone detection |

Use the shared I2C handle instead of creating another bus on the same pins. Serialize module control and bus access as needed; the HAL does not provide general thread-safety guarantees.

## Source and license

Extracted from [203-Systems/NullPerator](https://github.com/203-Systems/NullPerator), branch `codex/vocal-sample-performance`, commit [`152d05814`](https://github.com/203-Systems/NullPerator/commit/152d05814), directory `sources/Adapters/node/hal/nullperator`.

The extraction preserves driver logic and API. Packaging changes remove application-relative includes, register the local expander implementation, declare component dependencies, and add this example and CI build. [LICENSE](LICENSE) retains the source project's BSD 3-Clause terms and notices. ESP-IDF and managed codec dependencies retain their own licenses.
