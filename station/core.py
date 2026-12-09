"""Pure, UI-independent station core: protocol, batch roster, test run state, reports."""
import csv
from dataclasses import dataclass, field
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import platform
import re
import uuid

from .package import FactoryPackage

BUTTON_NAMES = ("up", "down", "left", "right", "b", "a", "select", "start", "lb", "rb", "func")
TEST_META = {
    "buttons": ("11 颗按键", "逐个按下并松开方向键、B、A、SELECT、START、背面LB/RB、FUNC"),
    "microphone": ("板载麦克风", "按键时自动采集并识别 3 次独立按键声或敲击声"),
    "midi": ("MIDI 回环", "用 3.5mm 音频线直连 MIDI IN 与 OUT，自动回环校验"),
    "sdcard": ("SD 卡读写", "自动挂载 microSD 并完成 4 KiB 写入/回读校验"),
    "battery": ("电池与充电", "自动核验电池电压（2.80–4.45V）及充电状态（CHG/FULL）"),
    "imu": ("6轴陀螺仪", "自动探测 LSM6DS3TR-C 并校验重力加速度与动态角速度"),
    "wifi": ("Wi-Fi 射频", "自动扫描 2.4GHz 热点并校验 RSSI 信号强度"),
    "psram": ("8MB PSRAM", "自动核验 8 MiB Octal PSRAM 容量与 512 KiB 读写校验"),
}


def parse_serial_packet(line: str, prefix: str = "NPFT ") -> dict | None:
    if not line or len(line) > 16384 or not line.startswith(prefix):
        return None
    try:
        obj = json.loads(line[len(prefix) :])
        return obj if isinstance(obj, dict) else None
    except json.JSONDecodeError:
        return None


def default_report_dir() -> Path:
    if platform.system() == "Darwin":
        return Path.home() / "Library/Application Support/NullPeratorFactoryTest/Reports"
    return Path.home() / "Documents/NullPeratorFactoryTest/reports"


@dataclass
class BatchSlot:
    number: int
    mac: str
    port: str
    ticket: str
    active: bool = True


class BatchRoster:
    """Admits up to 20 concurrent devices and deduplicates by chip MAC per batch."""

    CAPACITY = 20

    def __init__(self) -> None:
        self.accepting: bool = False
        self.force_reflash: bool = False
        self.admitted_macs: set[str] = set()
        self.slots: dict[str, BatchSlot] = {}
        self._next_number = 1

    def start(self, force_reflash: bool = False) -> None:
        self.accepting = True
        self.force_reflash = force_reflash

    def stop(self) -> None:
        self.accepting = False

    def reset_batch(self) -> None:
        self.admitted_macs.clear()
        self.slots.clear()
        self._next_number = 1

    def allow_retry(self, mac: str) -> None:
        self.admitted_macs.discard(mac)
        self.slots.pop(mac, None)

    def release(self, mac: str) -> None:
        self.slots.pop(mac, None)

    def observe(self, connected_devices: list[tuple[str, str]]) -> list[BatchSlot]:
        """Admit newly seen MACs while accepting; returns newly created slots."""
        if not self.accepting:
            return []
        created: list[BatchSlot] = []
        for mac, port in connected_devices:
            if mac in self.slots:
                self.slots[mac].port = port
                continue
            if mac in self.admitted_macs:
                continue
            if len(self.slots) >= self.CAPACITY:
                continue
            slot = BatchSlot(
                number=self._next_number,
                mac=mac,
                port=port,
                ticket=uuid.uuid4().hex[:12],
            )
            self._next_number += 1
            self.admitted_macs.add(mac)
            self.slots[mac] = slot
            created.append(slot)
        return created


@dataclass
class DeviceRun:
    mac: str
    package: FactoryPackage
    session: str = field(default_factory=lambda: uuid.uuid4().hex)
    started_utc: str = field(default_factory=lambda: datetime.now(timezone.utc).isoformat())
    install_action: str = ""
    firmware_version: str = ""
    hardware: str = ""
    flash_configured_bytes: int = 0
    flash_physical_bytes: int = 0
    on_device_install: bool = False
    started: bool = False
    selected: list[str] = field(default_factory=list)
    current_test: str = ""
    results: dict[str, str] = field(default_factory=dict)
    evidence: dict[str, str] = field(default_factory=dict)
    telemetry: dict[str, dict] = field(default_factory=dict)
    last_state: dict = field(default_factory=dict)
    physical_activation: bool = False
    trigger_key: str = ""
    installation_only: bool = False
    product_usb_confirmed: bool = False
    buttons_down_mask: int = 0
    buttons_done_mask: int = 0
    button_count: int = 0
    hold_key: str = ""
    hold_percent: int = 0

    def validate_hello(self, pkt: dict) -> None:
        if (
            pkt.get("type") != "hello"
            or pkt.get("product") != self.package.product
            or str(pkt.get("protocol")) != self.package.protocol
            or pkt.get("board") != self.package.board
        ):
            raise ValueError("设备协议或产品标识不匹配")
        dev = str(pkt.get("device", "")).lower()
        if not re.fullmatch(r"[0-9a-f]{12}", dev) or dev != self.mac:
            raise ValueError(f"握手 MAC ({dev}) 与目标设备 ({self.mac}) 不一致")
        fw = str(pkt.get("firmware", ""))
        if fw != self.package.firmware_version:
            raise ValueError(f"设备工测版本 {fw} 与当前工程包 {self.package.firmware_version} 不匹配")
        cfg = int(pkt.get("flash_configured_bytes", 0))
        phys = int(pkt.get("flash_physical_bytes", 0))
        if cfg != self.package.flash_size or phys != self.package.flash_size:
            raise ValueError(
                f"Flash 容量不符：配置 {cfg // (1024*1024)} MiB / 芯片 {phys // (1024*1024)} MiB，要求 16 MiB"
            )
        self.firmware_version = fw
        self.hardware = str(pkt.get("hardware", ""))
        self.flash_configured_bytes = cfg
        self.flash_physical_bytes = phys
        self.on_device_install = bool(pkt.get("on_device_install", False))
        self.selected = list(self.package.tests)

    @property
    def complete(self) -> bool:
        return self.started and bool(self.selected) and all(t in self.results for t in self.selected)

    @property
    def passed(self) -> bool:
        return self.complete and all(self.results[t] == "pass" for t in self.selected)

    @property
    def overall(self) -> str:
        if self.product_usb_confirmed:
            if "fail" in self.results.values():
                return "fail"
            return "pass" if (self.passed and not self.installation_only) else "installed_without_test"
        if self.physical_activation:
            return "product_pending"
        if "fail" in self.results.values():
            return "fail"
        return "in_progress"

    def apply_packet(self, pkt: dict) -> str | None:
        """Apply an incoming NPFT packet. Returns event name if a milestone occurred."""
        if pkt.get("session") != self.session:
            return None
        kind = pkt.get("type")
        if kind == "started":
            self.started = True
            return "started"

        if kind == "installing" and pkt.get("physical"):
            self.trigger_key = str(pkt.get("trigger_key", ""))
            return "installing"

        if kind == "finished" and pkt.get("physical") and pkt.get("on_device_install"):
            if pkt.get("launcher_ready"):
                self.physical_activation = True
                self.trigger_key = str(pkt.get("trigger_key", self.trigger_key))
                self.installation_only = bool(pkt.get("installation_only")) or (not self.passed)
                return "activated"
            return "activation_failed"

        if kind == "state" and self.started:
            self.last_state = pkt
            self.current_test = str(pkt.get("test", ""))
            try:
                self.buttons_down_mask = int(str(pkt.get("buttons_down", "0")), 16)
                self.buttons_done_mask = int(str(pkt.get("buttons_done", "0")), 16)
            except ValueError:
                pass
            self.button_count = int(pkt.get("button_count", 0))
            self.hold_key = str(pkt.get("hold_key", ""))
            self.hold_percent = int(pkt.get("hold_percent", 0))

            if pkt.get("buttons_passed") and "buttons" in self.selected and "buttons" not in self.results:
                self.results["buttons"] = "pass"
                self.evidence["buttons"] = f"已按下并松开 {self.button_count} / {len(BUTTON_NAMES)} 键。"
                self.telemetry["buttons"] = {
                    "button_count": self.button_count,
                    "buttons_done": pkt.get("buttons_done", ""),
                }

            mic = pkt.get("microphone_auto")
            if isinstance(mic, dict) and "microphone" in self.selected:
                status = str(mic.get("status", ""))
                self.evidence["microphone"] = str(mic.get("detail", ""))
                self.telemetry["microphone"] = dict(mic)
                if status == "passed" and "microphone" not in self.results:
                    self.results["microphone"] = "pass"
                elif status == "failed" and "microphone" not in self.results:
                    self.results["microphone"] = "fail"

            for key, test_id in (
                ("midi_auto", "midi"),
                ("sd_auto", "sdcard"),
                ("battery_auto", "battery"),
                ("imu_auto", "imu"),
                ("wifi_auto", "wifi"),
                ("psram_auto", "psram"),
            ):
                blk = pkt.get(key)
                if isinstance(blk, dict) and test_id in self.selected:
                    st = str(blk.get("status", ""))
                    self.telemetry[test_id] = dict(blk)
                    if st == "passed" and test_id not in self.results:
                        self.results[test_id] = "pass"
                    elif st == "failed" and test_id not in self.results:
                        self.results[test_id] = "fail"

            aud = pkt.get("audio_output")
            if isinstance(aud, dict):
                self.telemetry["audio_output"] = dict(aud)
            return "state"

        if kind == "result" and self.started:
            test = str(pkt.get("test", ""))
            verdict = str(pkt.get("verdict", ""))
            if test in self.selected and verdict in ("pass", "fail"):
                self.results[test] = verdict
                return "result"
        return None

    def confirm_product_usb(self, observed_mac: str) -> bool:
        if not self.on_device_install or not self.started or observed_mac != self.mac:
            return False
        if self.product_usb_confirmed:
            return False
        if not self.physical_activation:
            self.installation_only = True
        self.product_usb_confirmed = True
        return True

    def to_report_dict(self) -> dict:
        return {
            "schema": 1,
            "product": self.package.product,
            "board": self.package.board,
            "hardware": self.hardware,
            "device_mac": self.mac,
            "session": self.session,
            "started_utc": self.started_utc,
            "finished_utc": datetime.now(timezone.utc).isoformat(),
            "overall": self.overall,
            "install_action": self.install_action,
            "factory_firmware": self.firmware_version,
            "flash_configured_bytes": self.flash_configured_bytes,
            "flash_physical_bytes": self.flash_physical_bytes,
            "launcher_release": self.package.launcher_release,
            "product_release": self.package.product_release,
            "selected": self.selected,
            "results": self.results,
            "evidence": self.evidence,
            "telemetry": self.telemetry,
            "physical_activation": self.physical_activation,
            "trigger_key": self.trigger_key,
            "installation_only": self.installation_only,
            "product_usb_confirmed": self.product_usb_confirmed,
        }


class ReportWriter:
    def __init__(self, directory: Path | None = None):
        self.directory = Path(directory) if directory else default_report_dir()
        self.directory.mkdir(parents=True, exist_ok=True)

    def save_run(self, run: DeviceRun, flash_logs: list[str] | None = None) -> Path:
        stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
        json_path = self.directory / f"report-{run.mac}-{stamp}.json"
        payload = run.to_report_dict()
        json_path.write_text(json.dumps(payload, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

        if flash_logs:
            log_path = self.directory / f"flash-{run.mac}-{stamp}.log"
            log_path.write_text("".join(flash_logs), encoding="utf-8")

        csv_path = self.directory / "summary.csv"
        write_header = not csv_path.exists()
        with csv_path.open("a", newline="", encoding="utf-8") as handle:
            writer = csv.writer(handle)
            if write_header:
                writer.writerow([
                    "finished_utc", "device_mac", "overall", "install_action",
                    "buttons", "microphone", "midi", "sdcard", "battery", "imu", "wifi", "psram",
                    "trigger_key", "product_usb_confirmed",
                    "factory_firmware", "product_version",
                ])
            writer.writerow([
                payload["finished_utc"],
                run.mac,
                run.overall,
                run.install_action,
                run.results.get("buttons", ""),
                run.results.get("microphone", ""),
                run.results.get("midi", ""),
                run.results.get("sdcard", ""),
                run.results.get("battery", ""),
                run.results.get("imu", ""),
                run.results.get("wifi", ""),
                run.results.get("psram", ""),
                run.trigger_key,
                run.product_usb_confirmed,
                run.firmware_version,
                run.package.product_release.get("version", ""),
            ])
        return json_path
