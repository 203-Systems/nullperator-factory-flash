"""Threaded per-device auto-flash & live test worker plus batch controller."""
from dataclasses import dataclass, field
import json
import threading
import time
from typing import Callable

from .core import BatchRoster, BatchSlot, DeviceRun, ReportWriter, parse_serial_packet
from .event_log import DeviceTimelineTracker, StationEventLog
from .flasher import FlashIdentityError, GuardedFlasher, UsbTransportError
from .package import FactoryPackage
from .serial_port import FactorySerialPort
from .usb_discovery import UsbSnapshot, scan_usb


@dataclass
class SlotView:
    number: int
    mac: str
    port: str
    phase: str
    message: str
    progress_pct: int = -1
    install_action: str = ""
    button_count: int = 0
    buttons_down_mask: int = 0
    buttons_done_mask: int = 0
    buttons_result: str = ""
    mic_result: str = ""
    mic_clicks: int = 0
    mic_attempts: int = 0
    mic_live_rms: int = 0
    mic_peak_rms: int = 0
    mic_detail: str = ""
    midi_result: str = ""
    battery_result: str = ""
    battery_voltage: float = 0.0
    battery_charge: str = ""
    imu_result: str = ""
    imu_accel_g: float = 0.0
    imu_gyro_dps: float = 0.0
    wifi_result: str = ""
    wifi_rssi: int = -127
    wifi_ap_count: int = 0
    audio_route: str = "off"
    audio_channel: str = ""
    hold_key: str = ""
    hold_percent: int = 0
    trigger_key: str = ""
    overall: str = ""
    report_path: str = ""


class DeviceWorker:
    """Owns one physical NullPerator MAC from USB attach through final product confirmation."""

    def __init__(
        self,
        slot: BatchSlot,
        package: FactoryPackage,
        flasher: GuardedFlasher,
        reports: ReportWriter,
        mode: str,
        snapshot_provider: Callable[[], UsbSnapshot],
        on_update: Callable[[SlotView], None],
        event_log: StationEventLog | None = None,
    ):
        self.slot = slot
        self.package = package
        self.flasher = flasher
        self.reports = reports
        self.mode = mode  # "auto" | "reflash" | "connect"
        self.snapshot_provider = snapshot_provider
        self.on_update = on_update
        self.event_log = event_log
        self.timeline = DeviceTimelineTracker(slot.mac, event_log) if event_log else None

        self.run = DeviceRun(mac=slot.mac, package=package)
        self.flash_logs: list[str] = []
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._lock = threading.Lock()
        self._view = SlotView(
            number=slot.number,
            mac=slot.mac,
            port=slot.port,
            phase="queued",
            message="已接入设备，准备开始…",
        )
        self._report_saved = False

    def view(self) -> SlotView:
        with self._lock:
            return SlotView(**self._view.__dict__)

    def start(self) -> None:
        self._thread = threading.Thread(
            target=self._run, name=f"np-slot-{self.slot.number}-{self.slot.mac[-4:]}", daemon=True
        )
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()

    def is_alive(self) -> bool:
        return self._thread is not None and self._thread.is_alive()

    def _emit(self, **changes) -> None:
        with self._lock:
            for k, v in changes.items():
                setattr(self._view, k, v)
            snap = SlotView(**self._view.__dict__)
        self.on_update(snap)

    def _sync_run_to_view(self, phase: str, message: str) -> None:
        mic = self.run.telemetry.get("microphone", {})
        bat = self.run.telemetry.get("battery", {})
        imu = self.run.telemetry.get("imu", {})
        wifi = self.run.telemetry.get("wifi", {})
        aud = self.run.telemetry.get("audio_output", {})
        self._emit(
            phase=phase,
            message=message,
            install_action=self.run.install_action,
            button_count=self.run.button_count,
            buttons_down_mask=self.run.buttons_down_mask,
            buttons_done_mask=self.run.buttons_done_mask,
            buttons_result=self.run.results.get("buttons", ""),
            mic_result=self.run.results.get("microphone", ""),
            mic_clicks=int(mic.get("clicks", 0)),
            mic_attempts=int(mic.get("attempts", 0)),
            mic_live_rms=int(mic.get("live_rms", 0)),
            mic_peak_rms=int(mic.get("peak_rms", 0)),
            mic_detail=str(mic.get("detail", "")),
            midi_result=self.run.results.get("midi", ""),
            battery_result=self.run.results.get("battery", ""),
            battery_voltage=float(bat.get("voltage_v", 0.0)),
            battery_charge=str(bat.get("charge", "")),
            imu_result=self.run.results.get("imu", ""),
            imu_accel_g=float(imu.get("accel_g", 0.0)),
            imu_gyro_dps=float(imu.get("gyro_dps", 0.0)),
            wifi_result=self.run.results.get("wifi", ""),
            wifi_rssi=int(wifi.get("best_rssi", -127)),
            wifi_ap_count=int(wifi.get("ap_count", 0)),
            audio_route=str(aud.get("route", "off")),
            audio_channel=str(aud.get("channel", "")),
            hold_key=self.run.hold_key,
            hold_percent=self.run.hold_percent,
            trigger_key=self.run.trigger_key,
            overall=self.run.overall,
        )

    def _find_my_port(self) -> str | None:
        snap = self.snapshot_provider()
        return snap.port_for(self.slot.mac)

    def _is_product_enumerated(self) -> bool:
        snap = self.snapshot_provider()
        return self.slot.mac in snap.product_macs

    def _log(self, category: str, message: str, data: dict | None = None) -> None:
        if self.event_log:
            self.event_log.record(category, message, mac=self.slot.mac, data=data)

    def _save_report_once(self) -> str:
        if self._report_saved:
            return self.view().report_path
        self._report_saved = True
        path = self.reports.save_run(self.run, self.flash_logs)
        self._emit(report_path=str(path))
        self._log("REPORT", f"已保存整机报告 ({self.run.overall}): {path}")
        return str(path)

    def _run(self) -> None:
        try:
            self._log("SESSION", f"工位 #{self.slot.number:02d} 开始处理（模式={self.mode}，端口={self.slot.port}）")
            if self.mode != "connect":
                # Phase 1: Guarded flash / verify + watchdog reset
                self._emit(phase="flashing", message="正在识别设备并校验 16 MiB Flash…", progress_pct=0)
                self._log("FLASH", f"开始识别芯片与烧录校验 (inspect_existing={self.mode == 'auto'})")

                def on_prog(msg: str, pct: int) -> None:
                    self._emit(phase="flashing", message=msg, progress_pct=pct)

                action, last_port = self.flasher.provision(
                    expected_mac=self.slot.mac,
                    package=self.package,
                    inspect_existing=(self.mode == "auto"),
                    find_port=self._find_my_port,
                    log_sink=self.flash_logs,
                    progress=on_prog,
                )
                self.run.install_action = action
                self._log("FLASH", f"烧录阶段完成 (action={action}, port={last_port})，已触发看门狗重启进工测")
                self._emit(
                    port=last_port,
                    phase="booting",
                    progress_pct=100,
                    install_action=action,
                    message=(
                        "已校验匹配，等待工测启动…"
                        if action == "verified"
                        else "烧录完成，等待工测固件启动…"
                    ),
                )

                # Give watchdog reset a short window to drop old USB enumeration before opening serial.
                time.sleep(0.8)
            else:
                self.run.install_action = "connected"
                self._emit(phase="booting", message="正在直连运行中的工测固件…")

            # Phase 2: Handshake & live factory test over USB-Serial/JTAG
            self._run_factory_session()

            # Phase 3: Wait for preloaded NullPerator product USB (0203:2040) enumeration
            if self.run.physical_activation or self.run.on_device_install:
                self._wait_for_product_boot()

        except FlashIdentityError as exc:
            self._log("ERROR", f"芯片校验失败: {exc}")
            self._emit(phase="error", message=str(exc), overall="error")
            self._save_report_once()
        except UsbTransportError as exc:
            self._log("ERROR", f"USB 传输异常: {exc}")
            self._emit(phase="error", message=str(exc), overall="error")
            self._save_report_once()
        except Exception as exc:
            self._log("ERROR", f"未预期异常: {exc}")
            self._emit(phase="error", message=f"异常：{exc}", overall="error")
            self._save_report_once()

    def _run_factory_session(self) -> None:
        hello_deadline = time.monotonic() + 25.0
        ser: FactorySerialPort | None = None
        last_hello_query = 0.0
        buf = bytearray()

        try:
            while not self._stop.is_set():
                # Check if product USB already came up (e.g. finished ACK lost during reboot)
                if self.run.started and self._is_product_enumerated():
                    if self.run.confirm_product_usb(self.slot.mac):
                        self._save_report_once()
                        self._sync_run_to_view("done", self._final_message())
                        return

                if ser is None:
                    if not self.run.started and time.monotonic() > hello_deadline:
                        raise UsbTransportError("等待工测固件开机握手超时（25 秒）")
                    port = self._find_my_port()
                    if not port:
                        time.sleep(0.15)
                        continue
                    try:
                        ser = FactorySerialPort(port, baudrate=115200)
                        self._emit(port=port)
                        buf.clear()
                        last_hello_query = 0.0
                    except Exception:
                        time.sleep(0.2)
                        continue

                now = time.monotonic()
                if not self.run.started and now - last_hello_query >= 0.7:
                    try:
                        ser.write((json.dumps({"cmd": "hello"}) + "\n").encode("utf-8"))
                        last_hello_query = now
                    except Exception:
                        ser.close()
                        ser = None
                        continue

                try:
                    chunk = ser.read(4096)
                except Exception:
                    ser.close()
                    ser = None
                    if self.run.physical_activation:
                        return
                    time.sleep(0.2)
                    continue

                if not chunk:
                    continue

                buf.extend(chunk)
                while b"\n" in buf:
                    nl = buf.index(b"\n")
                    raw_line = bytes(buf[:nl]).decode("utf-8", errors="replace").strip()
                    del buf[: nl + 1]
                    pkt = parse_serial_packet(raw_line, self.package.serial_prefix)
                    if pkt is None:
                        if raw_line and any(
                            tag in raw_line
                            for tag in ("rst:", "Launcher", "Power:", "ESP_RST", "Guru", "ERROR", "assert")
                        ):
                            self._log("DEVICE", f"串口原文: {raw_line[:220]}")
                        continue

                    if not self.run.started and pkt.get("type") == "hello":
                        self.run.validate_hello(pkt)
                        self._log(
                            "HANDSHAKE",
                            f"工测固件已上线 v{pkt.get('firmware', '')} (next_boot={pkt.get('next_boot', '')})",
                        )
                        start_cmd = {
                            "cmd": "start",
                            "session": self.run.session,
                            "tests": self.run.selected,
                        }
                        ser.write((json.dumps(start_cmd) + "\n").encode("utf-8"))
                        self._sync_run_to_view("testing", "工测已连接：请逐按 9 颗按键")
                        continue

                    event = self.run.apply_packet(pkt)
                    if event == "started":
                        self._log("SESSION", f"工测会话已开始 (session={self.run.session})")
                        self._sync_run_to_view("testing", "工测进行中：请逐按 9 颗按键并自动测麦")
                    elif event == "state":
                        if self.timeline:
                            self.timeline.observe_state(self.run)
                        if self.run.passed:
                            msg = "6 项自动测试全通！听音看屏后长按 FUNC 或 START 满 1 秒完成"
                        elif "fail" in self.run.results.values():
                            msg = "检测到异常！请检查硬件或长按 FUNC/START 结束"
                        else:
                            done_n = sum(1 for v in self.run.results.values() if v == "pass")
                            msg = f"工测进行中 ({done_n}/{len(self.run.selected)})：按键 {self.run.button_count}/9 · 麦 {self.run.telemetry.get('microphone', {}).get('clicks', 0)}/3"
                        if self.run.hold_percent > 0:
                            msg = f"长按 {self.run.hold_key.upper()} 激活中 {self.run.hold_percent}%…"
                        self._sync_run_to_view("testing", msg)
                    elif event == "installing":
                        self._log("ACTIVATE", f"长按 {self.run.trigger_key.upper()} 触发激活零序主固件")
                        self._sync_run_to_view(
                            "activating",
                            f"已触发 {self.run.trigger_key.upper()} 长按，正在校验并激活零序主固件…",
                        )
                    elif event == "activated":
                        self._log("ACTIVATE", "零序主固件激活写入完成，等待松开按键自动重启")
                        self._sync_run_to_view(
                            "confirming_product",
                            "零序主固件已激活，请松开按键等待自动重启…",
                        )
                        return
                    elif event == "activation_failed":
                        self._log("ERROR", "主固件激活失败，需重新长按 FUNC 或 START 重试")
                        self._sync_run_to_view(
                            "testing",
                            "激活失败，请重新长按 FUNC 或 START 1 秒重试",
                        )
        finally:
            if ser is not None:
                try:
                    ser.close()
                except Exception:
                    pass

    def _wait_for_product_boot(self) -> None:
        deadline = time.monotonic() + 30.0
        while not self._stop.is_set() and time.monotonic() < deadline:
            if self._is_product_enumerated():
                self.run.confirm_product_usb(self.slot.mac)
                self._log("PRODUCT", f"已确认零序主固件 USB (0203:2040 NullTracker) 正常上线，整机结论={self.run.overall}")
                self._save_report_once()
                self._sync_run_to_view("done", self._final_message())
                return
            time.sleep(0.25)
        self._log("WARN", "已激活但等待零序主固件 USB 枚举超时（30s）")
        self._save_report_once()
        self._sync_run_to_view(
            "done",
            "已激活但等待零序主固件 USB 枚举超时，请核对设备屏幕",
        )

    def _final_message(self) -> str:
        if self.run.overall == "pass":
            return f"整机 PASS · 零序已启动（触发键: {self.run.trigger_key.upper() or 'KEY'}）"
        if self.run.overall == "fail":
            return "工测 FAIL · 零序已启动（请送返修）"
        return "零序已启动 · 工测未全部通过（installed_without_test）"


class BatchController:
    """Polls USB continuously and spawns a DeviceWorker for each newly plugged NullPerator."""

    def __init__(
        self,
        package: FactoryPackage,
        flasher: GuardedFlasher | None = None,
        reports: ReportWriter | None = None,
        on_update: Callable[[list[SlotView]], None] | None = None,
        event_log: StationEventLog | None = None,
    ):
        self.package = package
        self.flasher = flasher or GuardedFlasher()
        self.reports = reports or ReportWriter()
        self.event_log = event_log or StationEventLog()
        self.roster = BatchRoster()
        self.on_update = on_update

        self._lock = threading.Lock()
        self._workers: dict[str, DeviceWorker] = {}
        self._mode: str = "auto"
        self._last_snapshot = UsbSnapshot(esp_serial=[], product_macs=set())
        self._seen_serial: dict[str, str] = {}
        self._seen_products: set[str] = set()
        self._stop = threading.Event()
        self._poll_thread: threading.Thread | None = None

    def start_batch(self, force_reflash: bool = False, mode: str | None = None) -> None:
        self._mode = mode if mode in ("auto", "reflash", "connect") else ("reflash" if force_reflash else "auto")
        self.roster.start(force_reflash=(self._mode == "reflash"))
        self.event_log.record("STATION", f"开启自动 USB 接入监听（模式={self._mode}，工测 v{self.package.firmware_version}）")
        if self._poll_thread is None or not self._poll_thread.is_alive():
            self._stop.clear()
            self._poll_thread = threading.Thread(
                target=self._poll_loop, name="np-usb-scanner", daemon=True
            )
            self._poll_thread.start()

    def stop_accepting(self) -> None:
        self.roster.stop()
        self.event_log.record("STATION", "已暂停接收新设备接入")

    def shutdown(self) -> None:
        self.roster.stop()
        self._stop.set()
        with self._lock:
            workers = list(self._workers.values())
        for w in workers:
            w.stop()

    def retry_device(self, mac: str) -> None:
        with self._lock:
            old = self._workers.pop(mac, None)
        if old:
            old.stop()
        self.roster.allow_retry(mac)

    def views(self) -> list[SlotView]:
        with self._lock:
            return sorted((w.view() for w in self._workers.values()), key=lambda v: v.number)

    def _current_snapshot(self) -> UsbSnapshot:
        with self._lock:
            return self._last_snapshot

    def _handle_worker_update(self, _: SlotView) -> None:
        if self.on_update:
            self.on_update(self.views())

    def _poll_loop(self) -> None:
        while not self._stop.is_set():
            snap = scan_usb(
                product_vid=self.package.product_usb_vid,
                product_pid=self.package.product_usb_pid,
            )
            with self._lock:
                self._last_snapshot = snap

            cur_serial = {d.mac: d.port for d in snap.esp_serial}
            for mac, port in cur_serial.items():
                if mac not in self._seen_serial:
                    self.event_log.record("USB", f"检测到 ESP32-S3 USB 串口接入: {port}", mac=mac)
            for mac, port in list(self._seen_serial.items()):
                if mac not in cur_serial:
                    self.event_log.record("USB", f"ESP32-S3 USB 串口断开: {port}", mac=mac)
            self._seen_serial = cur_serial

            for mac in snap.product_macs - self._seen_products:
                self.event_log.record("USB", "检测到零序主固件 USB (NullTracker 0203:2040) 接入", mac=mac)
            for mac in self._seen_products - snap.product_macs:
                self.event_log.record("USB", "零序主固件 USB (NullTracker) 断开", mac=mac)
            self._seen_products = set(snap.product_macs)

            new_slots = self.roster.observe([(d.mac, d.port) for d in snap.esp_serial])
            for slot in new_slots:
                worker = DeviceWorker(
                    slot=slot,
                    package=self.package,
                    flasher=self.flasher,
                    reports=self.reports,
                    mode=self._mode,
                    snapshot_provider=self._current_snapshot,
                    on_update=self._handle_worker_update,
                    event_log=self.event_log,
                )
                with self._lock:
                    self._workers[slot.mac] = worker
                worker.start()
                self._handle_worker_update(worker.view())

            time.sleep(0.15)
