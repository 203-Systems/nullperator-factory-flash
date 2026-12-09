# NullPerator HAL

[English](README.md) | [简体中文](README.zh-CN.md)

NullPeratorHAL 是 NullPerator ESP32-S3 硬件的 ESP-IDF 驱动组件，提供按键和耳机检测、电池采样、ES8389 音频、240 × 240 ST7789 屏幕、SD 卡、UART MIDI 及共享 I2C 总线。应用负责绘图、音频处理、MIDI 解析、USB 和任务调度。

公共命名空间沿用 `NullperatorHAL`，入口头文件沿用 `nullperatorHAL.h`。

## 环境要求

- 引脚符合 [board/pins.h](board/pins.h) 的 NullPerator 硬件。
- ESP-IDF **5.3.x**、ESP32-S3 工具链，并启用 Component Manager。清单限定 `>=5.3.0,<5.4.0`，更高版本尚未验证。
- C++17 或更新版本，使用 `.cpp` 文件包含 HAL 头文件。
- Component Manager 自动获取 `espressif/esp_codec_dev` **1.5.4**。IO 扩展器驱动已内置，无需额外的扩展器组件。

## 快速接入

在固件工程根目录执行：

```sh
mkdir -p components
git submodule add https://github.com/203-Systems/NullPeratorHAL.git components/NullPeratorHAL
```

克隆已包含此子模块的工程后，执行 `git submodule update --init --recursive`。如果父工程没有 Git 仓库，可改用 `git clone`。

工程根目录 `CMakeLists.txt`：

```cmake
cmake_minimum_required(VERSION 3.16)
include($ENV{IDF_PATH}/tools/cmake/project.cmake)
project(my_nullperator_firmware)
```

`main/CMakeLists.txt`：

```cmake
idf_component_register(SRCS "main.cpp" INCLUDE_DIRS "." REQUIRES NullPeratorHAL)
```

`REQUIRES` 必须与组件目录名一致。头文件路径相对于 HAL 根目录，无需 NullPerator 主应用源码。

仓库内提供了完整的 [examples/basic](examples/basic)。激活 ESP-IDF 环境后，从本仓库执行：

```sh
cd examples/basic
idf.py set-target esp32s3
idf.py build
idf.py -p <PORT> flash monitor
```

将 `<PORT>` 替换为设备串口。示例初始化 HAL，在电池采样成功时每秒输出电压、电量、A/Func 按键、耳机状态和 SD 挂载状态。屏幕背光保持关闭，音频输出保持关闭。这是独立固件示例，不包含 Launcher 分区和应用元数据。

## 初始化与错误

```cpp
#include "nullperatorHAL.h"

extern "C" void app_main() {
    const esp_err_t result = NullperatorHAL::Init();
    if (result != ESP_OK) return;
    // 在此启动应用任务。
}
```

`Init()` 按 System → Power → Input → Audio → Display → IMU → Storage → MIDI 顺序初始化。System 失败会立即退出；其余错误记录日志并返回第一个错误，但 SD 挂载失败不影响整体返回值。需要各模块的结果时，请单独初始化并检查。单独使用 Power、Input、Audio 或 IMU 前，应先调用 `System::Init()`。

本次保留原固件兼容行为：IO 扩展器或 IMU 缺失时，可能只记录日志，整体初始化仍返回成功；扩展器缺失时部分写入接口也会返回成功。因此 `Init() == ESP_OK` 无法证明所有外设均已存在。重复整体初始化不是重置接口，应用需要自行协调资源访问。

## 模块接口

| 模块 | 头文件 | 功能与限制 |
| --- | --- | --- |
| System | [system/system.h](system/system.h) | 共享 I2C、PCA9555 兼容扩展器、深睡眠；`GetI2CBus()` 返回原生句柄。 |
| Power | [power/power.h](power/power.h) | 滤波电压、估算电量、带成功状态的电池及充电读取。 |
| Input | [input/input.h](input/input.h) | 十个扩展器按键、Func 按键及耳机检测。 |
| Audio | [audio/audio.h](audio/audio.h) | ES8389 路由、音量、原生 I2S TX/RX 句柄。 |
| Display | [display/display.h](display/display.h) | LCD panel/IO 句柄、亮度和 gamma。 |
| Storage | [storage/storage.h](storage/storage.h) | 4 位 SDMMC，FAT 挂载点 `/sdcard`，失败不格式化。 |
| MIDI | [midi/midi.h](midi/midi.h) | UART2、31,250 波特率、原始字节收发。 |
| IMU | [imu/imu.h](imu/imu.h) | 仅探测 LSM6DS3TR-C 身份；`GetData()` 始终返回零值。 |

### 按键与电池

`Input::GetButtonState(&headphones)` 返回按下为 true 的状态。耳机变化需要稳定 500 ms，并依赖持续调用此函数才能更新。HAL 不负责按键连发或自动切换音频输出。

需要区分读取失败时，使用 `Power::ReadBatteryState(voltage, percentage)` 和 `ReadChargingState(charging)`；失败返回 false，输出参数保持不变。电池采样共享缓存，最多每秒更新一次。兼容电池 getter 在读取不可用时返回零；`IsCharging()` 在不可用时返回 false。电量按电压估算，并非电量计测量。

### 音频

输出为 I2S0 上 **44,100 Hz、16 位有符号、左右交错立体声 PCM**。`Audio::Init()` 会启用 TX，但输入和输出模式均保持 OFF。选择 `OUTPUT_HEADPHONE` 或 `OUTPUT_SPEAKER` 并检查结果后，通过 `i2s_channel_write(GetTxChannel(), ...)` 持续写入。应用负责处理部分写入和音频任务调度。音量限制在 0–100；即使 codec 写入失败，`GetVolume()` 仍返回请求值。

输入可选 `INPUT_OFF`、`INPUT_ONBOARD_MIC`、`INPUT_EARPHONE_MIC` 和 `INPUT_LINE_IN`。HAL 配置 RX 但不启用；调用 `SetInputMode()` 前先停止并禁用 RX，成功后由应用启用 RX 并从 `GetRxChannel()` 读取。麦克风模式为左声道单声道，线路输入为立体声。耳机输出与线路输入共用插孔，选择其中之一会关闭冲突模式。所有路由和流切换由应用协调。USB 音频/MIDI 不属于本组件。

### 显示

屏幕为 SPI2 上 **240 × 240、RGB565**。初始化后背光为零，应用通过 `esp_lcd_panel_draw_bitmap(Display::GetPanel(), ...)` 绘图，再调用 `SetBrightness(0..255)`。原生传输可能异步完成，DMA 像素缓冲区必须保持有效直至完成，并通过 `GetPanelIO()` 协调回调。

`SetGammaCurve()` 接受 ST7789 GAMSET 值 `0x01`、`0x02`、`0x04`、`0x08`，初始化选择 `0x04`（gamma 2.5）。HAL 不包含 framebuffer 绘图器或 Present 包装。

### 存储、MIDI 与睡眠

先检查 `Storage::IsMounted()`，再通过标准文件 API 访问 `/sdcard`。`GetCapacity()` 返回总容量，单位为字节。挂载状态是缓存值，当前没有热插拔管理或卸载接口。

`MIDI::Send(data, length)` 发送 UART 原始字节；`Receive(buffer, size, timeoutMs)` 返回底层 UART 字节数或错误，超时单位为毫秒。MIDI 消息拼装与解析由应用负责。

`System::EnterDeepSleep()` 关闭背光，进入 ESP32 深睡眠，并配置 GPIO8 Func 低电平唤醒。内部使用致命错误检查，调用前应停止应用流和任务。

## 硬件资源

引脚以 [board/pins.h](board/pins.h) 为准。

| 资源 | 所属模块及引脚 |
| --- | --- |
| I2C0 | System，SDA47 / SCL48，扩展器与 codec 共用 |
| I2S0 | Audio，MCLK45 / DOUT40 / DIN38 / BCLK41 / LRCK39 |
| SPI2 | Display，DC17 / SCK18 / MOSI21 / reset0 |
| LEDC timer0/channel0 | 背光 GPIO10 |
| ADC1 channel0 | 电池 GPIO1，二分之一分压 |
| SDMMC | CLK16 / CMD12 / D0=11 / D1=13 / D2=15 / D3=14 |
| UART2 | MIDI TX46 / RX42 |
| GPIO8 / GPIO9 | Func 按键 / 耳机检测 |

复用共享 I2C 句柄，勿在相同引脚上创建第二条总线。应用应按需要串行化模块控制和总线访问；HAL 不提供通用线程安全保证。

## 来源与许可

提取自 [203-Systems/NullPerator](https://github.com/203-Systems/NullPerator) 的 `codex/vocal-sample-performance` 分支，提交 [`152d05814`](https://github.com/203-Systems/NullPerator/commit/152d05814)，目录 `sources/Adapters/node/hal/nullperator`。

此次保留驱动逻辑及 API，仅修改独立组件所需的 include 路径、注册内置扩展器、声明依赖，并添加示例与 CI。[LICENSE](LICENSE) 保留原工程 BSD 3-Clause 条款和声明；ESP-IDF 与托管 codec 依赖使用各自的许可证。
