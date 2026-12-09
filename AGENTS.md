# 零序产线烧录与工测

若本仓位于 203 工作区，先读取上级目录的 `../AGENTS.md`，再按本文件和 [README.md](README.md) 处理项目细节。

本仓负责 NullPerator（零序）产线自动接入 USB 烧录、工厂测试固件与跨平台工位工具：

- `firmware/main/`：低耦合模块化 ESP-IDF 5.3.x 工测固件（`test_core.h`、`mic_click.h`、`activation.*`、`audio_capture.*`、`display_ui.*`、`protocol.*`、`factory_main.cpp`）。修改界面中文文本后运行 `python3 tools/make-font.py` 重生成 `font_cn.h`。
- `hal/NullPeratorHAL/`：随仓固定的 V4 量产板 HAL（`DISPLAY_RESET_PIN=0`、`PHONE_DET_PIN=9`），配合 `hal/espressif__esp_codec_dev/` 离线构建。
- `patches/nullperator-v4-pins.patch`：为 `NullPerator` 主固件适配 V4 量产板引脚；通过 `tools/build-nullperator-app.py` 在 `out/nullperator-stage/` 隔离编译，不污染上游 `../NullPerator`。
- `station/`：跨平台自动接入 USB 批量工位核心、安全烧录器、CLI 与 Tkinter GUI。[串口协议](docs/PROTOCOL.md)
- 验证入口：
  - C++ 核心单测：`clang++ -std=c++17 -Wall -Wextra -Werror -Ifirmware/main tools/test-firmware-core.cpp -o /tmp/np_test_core && /tmp/np_test_core`
  - Python 工位单测：`python3 -m unittest discover -s tests -v`
  - 7 镜像布局与 NVS 校验：`python3 tools/build-package.py`
