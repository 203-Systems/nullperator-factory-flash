# nullperator-factory-flash

NullPerator（零序）产线自动接入 USB 烧录与单屏免切页全功能工厂测试项目，提供 **macOS 通用独立版（`.app`）** 与 **Windows 64 位单文件免安装版（`.exe`）**，均内置官方独立版 `esptool v5.4.0` 与校验过的 7 镜像出厂包，**零 Python / 零依赖双击即用**。

基于 `NullPeratorHAL`（V4 量产板引脚：`DISPLAY_RESET_PIN=0`、`PHONE_DET_PIN=9`、`ES8389`）构建，**全程单屏同显、无需切页、无需看电脑屏幕即可独立完成全部 10 大硬件测试（8 项自动硬件校验 + 音频听音 + 显示目测），长按正面右下角 `START` 满 1 秒即激活出厂零序主固件**。

## 同屏 10 大测试项（v1.2.1）

| 类别 | 项目 | 判定与体验 |
| --- | --- | --- |
| 自动 | **11 颗按键** | 同屏绘出正面 8 键（`UP/DN/LT/RT/B/A/SEL/START`）+ **背面 2 键（`LB/RB`）** + 底边电源键（`FUNC`），按下变青、松开变绿，11/11 自动 PASS |
| 自动 | **板载麦克风** | ES8389 ADC2（+30.5 dB PGA2）在按键时自动识别 3 次按键声（亦支持直接轻敲/说话触发），静默/断线严格拒通，附实时 RMS 电平条 |
| 自动 | **MIDI 输入输出** | 3.5mm 音频线直连 MIDI IN 与 OUT，UART2 (31250 bps) 非阻塞滚动帧连续 2 帧回环一致即自动 PASS |
| 自动 | **SD 卡读写** | 后台 4-bit SDIO 自动挂载 `/sdcard`，写入 4 KiB 随机特征块并回读逐字节校验后自动清理临时文件，支持中途热插卡 |
| 自动 | **电池电压与充电** | 自动核验 ADC 电压（2.80–4.45 V）及 LGS4084H 充/满状态（`CHG`/`FUL`），充电 IC 故障（双脚同低）或过压直接报红 NG |
| 自动 | **6 轴陀螺仪 (IMU)** | 直连共享 I2C 探测 LSM6DS3TR-C（`WHO_AM_I=0x6A`），校验 ~1g 重力矢量 **+ 拿起/轻晃机身动态角速度响应（≥ 25 dps）** |
| 自动 | **Wi-Fi 射频** | 后台 STA 主动扫描 2.4 GHz 热点，检测到有效热点（RSSI ≥ -90 dBm）自动 PASS 并停射频省电 |
| 自动 | **8 MB Octal PSRAM** | 开机自动校验 8 MiB Octal PSRAM 容量并对 512 KiB 外部 RAM 执行三轮字模式写入/回读逐字校验（缺失或虚焊安全启动并报红 NG） |
| 听音自测 | **音频输出** | 启动时校验 `PCA_AUDIO_MUX_SEL` 通道切换；测麦完成后自动开启外放扬声器测试音；任意时刻插 3.5mm 耳机即自动切换耳机 **左/右声道交替双音**，屏幕同步亮 `HP:L`/`HP:R` |
| 目测 | **240×240 显示屏** | 开机 3 阶 PWM 背光渐亮自检，同屏顶部内置红/绿/蓝/黄/青/紫/白/黑 8 色检色条与四角 1px 边界标线，常亮不熄屏 |

## 桌面产线工具（macOS + Windows 独立交付件）

执行 `python3 tools/build-desktop.py` 即可在本机交叉构建并自检全部交付件：

- **macOS 通用版（Apple Silicon + Intel 原生 Universal）**：
  - `release/macos/NullPeratorFactoryTool.app`
  - `release/NullPeratorFactoryTool-v1.2.1-macos-universal.zip`
- **Windows 64 位单文件免安装版（内置 `esptool.exe` 与 7 镜像包，无黑框弹窗）**：
  - `release/windows/NullPeratorFactoryTool-v1.2.1-win-x64.exe`
  - `release/NullPeratorFactoryTool-v1.2.1-windows-x64.zip`

桌面工具内置：
- **零复位原子串口**（macOS 单次 `TIOCMBIC(DTR|RTS)` + 清 `HUPCL`；Windows `DTR_CONTROL_DISABLE` + `RTS_CONTROL_DISABLE` + 拔出即时释放 `usbser.sys` 句柄）；
- **跨平台多口 USB Hub 发现与防串台**（macOS `ioreg` 顶层 `IOUSBHostDevice` 分块；Windows 原生 `SetupAPI + CfgMgr32` 复合父节点 MAC 解析 + `FriendlyName` 回退；严格 1-to-1 MAC/端口映射，重复冲突即时拦截告警）；
- **多台并行烧录与 Hub 自动恢复**（可调并发槽位 `1/2/4/8`、每口独立锁、`921600 → 460800 → 230400` 渐进降速重试、拔线 2.5 秒自动止损并清杀整个 `esptool` 进程树、失败/未烧板重插任意 Hub 口自动续刷）；
- **全状态看板与单台整机重刷**（6 项可点击状态筛选卡片：全部 / 未烧录与已停止 / 排队与烧录中 / 烧录成功 / 烧录失败 / 整机 PASS 与已激活零序；任意设备随时可点「整机重新烧录」强制重写全部 7 镜像与全新工测首启锁）；
- **持久化操作与硬件事件日志**（按天写入 `Logs/station-YYYYMMDD.log` + `Logs/station-events.jsonl`，记录每次 USB 插拔、烧录步骤、每一颗按键按/松、传感器结果及串口原始诊断，重启可回看历史）与 **整机 JSON + `summary.csv` 报告**。

## 一次烧录 7 镜像布局（16 MiB Flash）

| 偏移 | 文件 | 用途 |
| --- | --- | --- |
| `0x0` | `bootloader.bin` | 官方 `203 Launcher 0.3.3` bootloader（16 MiB，`sys_update.state` 首启路由） |
| `0x8000` | `partitions.bin` | 合并分区表（固定 4 分区 + `nullperator` `ota_0` + `factory_test` `ota_1`） |
| `0x9000` | `factory-nvs.bin` | 首启路由 `sys_update.state=(1<<32)\|0x700000` + `l_apps_v2` 预置 NullPerator 注册 |
| `0xe000` | `otadata.bin` | 初始 OTA 数据 |
| `0x10000` | `launcher.bin` | 官方 `203 Launcher 0.3.3` (`app0`, `0x180000`) |
| `0x1a0000` | `nullperator.bin` | 预置 NullPerator 主固件（适配 V4 引脚，`ota_0`） |
| `0x700000` | `factory.bin` | 零序全功能工测固件 v1.2.1（`ota_1`, `0x180000`） |

## 完整构建与验证

```sh
python3 tools/make-font.py
python3 tools/build-firmware.py
python3 tools/build-nullperator-app.py
python3 tools/build-package.py
python3 tools/build-desktop.py
clang++ -std=c++17 -Wall -Wextra -Werror -Ifirmware/main tools/test-firmware-core.cpp -o /tmp/np_test_core && /tmp/np_test_core
python3 -W error -m unittest discover -s tests -v
```
