# NullPerator 工厂测试串口协议 v1（固件 1.2.0）

USB Serial/JTAG 使用 115200 波特率、UTF-8 单行 JSON。设备发出的协议行均以 `NPFT ` 前缀开头。打开串口时须避免脉冲 `DTR=0, RTS=1`（macOS 单次 `TIOCMBIC(DTR|RTS)` + 清 `HUPCL`，Windows 禁用 DTR/RTS 流控），防止触发 ESP32-S3 的 `USB_UART_CHIP_RESET`。

## 握手与身份校验

- 主机发送 `{"cmd":"hello"}`，设备返回：
  - `type`: `"hello"`, `product`: `"NullPeratorFactoryTest"`, `protocol`: `"1"`, `board`: `"nullperator"`
  - `hardware`: `"v4-es8389-lcdrst0-phonedet9"`, `firmware`: `"1.2.0"`, `device`: 12 位小写十六进制基础 MAC
  - `flash_configured_bytes` / `flash_physical_bytes`: 必须均为 `16777216`（16 MiB）
  - `next_boot`: `"factory_locked"`（工测未完成前锁定始终重启进工测，直到长按 `START` 1 秒激活时才原子解锁并切到 Launcher → NullPerator）或 `"factory_retry"`
  - `on_device_install`: `true`
  - `finish_keys`: `["start"]`
  - `buttons`: `["up","down","left","right","b","a","select","start","lb","rb","func"]`
  - `tests`: `["buttons","microphone","midi","sdcard","battery","imu","wifi"]`

## 主机命令

- `hello` / `start` / `status` / `select` / `next` / `retry` / `volume`（0–100）/ `result` / `finish`

## 状态包（每 200 ms 及状态变更时主动上报）

| 字段 | 说明 |
| --- | --- |
| `buttons_down` / `buttons_done` / `button_count` / `buttons_passed` | 11 颗物理按键实时按下与完成状态（bit 0..10 依次为 `UP/DOWN/LEFT/RIGHT/B/A/SELECT/START/LB/RB/FUNC`，其中 `LB`/`RB` 为背面两键，`FUNC` 为底边电源键） |
| `microphone_auto` | ES8389 板载麦（+30.5 dB PGA2）自动按键声 / 敲击声检测：`status`, `reason`, `attempts`, `clicks`, `required`, `peak_span`, `peak_rms`, `noise_rms`, `live_rms`, `live_span`, `detail` |
| `audio_output` | 音频输出实时状态：`route`（`"off"`/`"speaker"`/`"headphone"`）、`playing`、`headphone_inserted`、`channel`（`"L"`/`"R"`/`"B"`）、`volume` |
| `midi_auto` | 3.5mm TRS MIDI 回环：`status`, `sent`, `matched`, `rx_bytes` |
| `sd_auto` | microSD 4-bit SDIO 挂载与 4 KiB 写/读/校/删验证：`status`, `mounted`, `write_ok`, `read_ok`, `capacity_mb`, `reason` |
| `battery_auto` | 电池电压与充电：`status`, `voltage_valid`, `voltage_v`, `percent`, `charge`（`"charging"`/`"full"`/`"idle"`/`"unknown"`） |
| `imu_auto` | LSM6DS3TR-C 6 轴陀螺仪：`status`, `present`, `who_am_i`, `accel_g`, `gyro_dps`, `reason` |
| `wifi_auto` | Wi-Fi 2.4 GHz 射频扫描：`status`, `ap_count`, `best_rssi`, `best_ssid`, `reason` |
| `hold_key` / `hold_percent` | 当前长按的完成键（`"start"`）及 0–100 进度 |
| `handoff_available` | Launcher 镜像与首启交接校验状态 |

## 物理长按 `START` 1 秒完成测试与出厂激活（完全离线可用）

长按正面右下角 **`START`（PCA9555 P01）** 满 1000 ms：
1. 停止 SD、Wi-Fi 与音频输出，上报 `installing` 事件。
2. 校验 `app0`（203 Launcher）、校验 `ota_0`（NullPerator 主固件）、写入本台唯一 `backup_key`、设置 `ota_0` 为下次启动分区并写入 `launcher/bootTimer=0`、`launcher/bootToApp=1`。
3. 上报 `finished` ACK，等待 `START` 稳定松开后执行 `esp_restart()` 自动进入 NullPerator（USB 枚举 `0203:2040 NullTracker`）。
