"""Unit tests for NullPerator factory station core, USB parsing, flasher parsing, and reports."""
import csv
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from zipfile import ZipFile

from station.core import BatchRoster, DeviceRun, ReportWriter, parse_serial_packet
from station.flasher import detects_16mb_flash, is_transport_failure, parse_mac_from_log
from station.package import FactoryPackage
from station.usb_discovery import normalize_mac, parse_macos_ioreg


def make_dummy_package(root: Path) -> Path:
    pkg_zip = root / "factory-package-nullperator.zip"
    dummy_imgs = [
        ("0x0", "bootloader.bin", b"BOOT"),
        ("0x8000", "partitions.bin", b"PART"),
        ("0x9000", "factory-nvs.bin", b"NVS0"),
        ("0xe000", "otadata.bin", b"OTAD"),
        ("0x10000", "launcher.bin", b"LNCH"),
        ("0x1a0000", "nullperator.bin", b"NULL"),
        ("0x700000", "factory.bin", b"FACT"),
    ]
    manifest = {
        "chip": "esp32s3",
        "protocol": "1",
        "serial_prefix": "NPFT ",
        "product": "NullPeratorFactoryTest",
        "board": "nullperator",
        "hardware": "v4-es8389-lcdrst0-phonedet9",
        "firmware": "1.2.1",
        "layout": "launcher-nullperator-factory-v1",
        "package_revision": 1,
        "flash_size": 16 * 1024 * 1024,
        "finish_keys": ["start"],
        "tests": ["buttons", "microphone", "midi", "sdcard", "battery", "imu", "wifi", "psram"],
        "launcher_version": "0.3.3-idf",
        "launcher_release": {"version": "0.3.3", "code": "CJS5X2"},
        "product_release": {"name": "NullPerator", "version": "0.2.0", "usb_vid": 0x0203, "usb_pid": 0x2040},
        "images": [
            {"offset": off, "file": name, "size": len(data), "sha256": hashlib.sha256(data).hexdigest()}
            for off, name, data in dummy_imgs
        ],
    }
    with ZipFile(pkg_zip, "w") as zf:
        for _, name, data in dummy_imgs:
            zf.writestr(name, data)
        zf.writestr("manifest.json", json.dumps(manifest))
    return pkg_zip


class TestStationCore(unittest.TestCase):
    def test_usb_ioreg_parsing(self):
        sample = """
+-o USB JTAG/serial debug unit@00100000  <class IOUSBHostDevice, id 0x10011bfff>
  |   "idVendor" = 12346
  |   "idProduct" = 4097
  |   "USB Serial Number" = "1C:29:04:51:4A:6C"
  |         "IOCalloutDevice" = "/dev/cu.usbmodem101"
+-o NullTracker@00200000  <class IOUSBHostDevice, id 0x10022aaaa>
  |   "idVendor" = 515
  |   "idProduct" = 8256
  |   "USB Serial Number" = "1C2904514A6C"
"""
        snap = parse_macos_ioreg(sample)
        self.assertEqual(len(snap.esp_serial), 1)
        self.assertEqual(snap.esp_serial[0].mac, "1c2904514a6c")
        self.assertEqual(snap.esp_serial[0].port, "/dev/cu.usbmodem101")
        self.assertIn("1c2904514a6c", snap.product_macs)

    def test_flasher_log_parsers(self):
        log = "Chip is ESP32-S3\nMAC: 1c:29:04:51:4a:6c\nDetected flash size: 16MB\n"
        self.assertEqual(parse_mac_from_log(log), "1c2904514a6c")
        self.assertTrue(detects_16mb_flash(log))
        self.assertTrue(is_transport_failure("Could not open port /dev/cu.usbmodem101", False))
        self.assertFalse(is_transport_failure("Invalid flash size", False))
        self.assertEqual(normalize_mac("AA-BB-CC-DD-EE-FF"), "aabbccddeeff")
        self.assertIsNone(normalize_mac("invalid"))

    def test_batch_roster_deduplication_and_retry(self):
        roster = BatchRoster()
        self.assertEqual(roster.observe([("1c2904514a6c", "/dev/cu.usbmodem101")]), [])
        roster.start(force_reflash=False)
        admitted = roster.observe([("1c2904514a6c", "/dev/cu.usbmodem101")])
        self.assertEqual(len(admitted), 1)
        # Re-observing same MAC (even on different port) must not re-admit.
        self.assertEqual(roster.observe([("1c2904514a6c", "/dev/cu.usbmodem201")]), [])
        self.assertEqual(roster.slots["1c2904514a6c"].port, "/dev/cu.usbmodem201")
        # Explicit retry allows re-admission.
        roster.allow_retry("1c2904514a6c")
        admitted2 = roster.observe([("1c2904514a6c", "/dev/cu.usbmodem201")])
        self.assertEqual(len(admitted2), 1)

    def test_full_device_run_pass_and_reports(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            pkg = FactoryPackage.load(make_dummy_package(root))
            try:
                run = DeviceRun(mac="1c2904514a6c", package=pkg)
                run.install_action = "installed"
                hello = parse_serial_packet(
                    'NPFT {"type":"hello","product":"NullPeratorFactoryTest","protocol":"1",'
                    '"board":"nullperator","hardware":"v4-es8389-lcdrst0-phonedet9","firmware":"1.2.1",'
                    '"device":"1c2904514a6c","flash_configured_bytes":16777216,"flash_physical_bytes":16777216,'
                    '"next_boot":"factory_locked","on_device_install":true,'
                    '"tests":["buttons","microphone","midi","sdcard","battery","imu","wifi","psram"]}'
                )
                assert hello is not None
                run.validate_hello(hello)
                self.assertEqual(run.apply_packet({"type": "started", "session": run.session}), "started")

                state_pkt = {
                    "type": "state",
                    "session": run.session,
                    "test": "buttons",
                    "buttons_down": "000",
                    "buttons_done": "1ff",
                    "button_count": 9,
                    "button_total": 9,
                    "buttons_passed": True,
                    "microphone_auto": {
                        "status": "passed",
                        "reason": "clicks_detected",
                        "attempts": 5,
                        "clicks": 3,
                        "required": 3,
                        "peak_rms": 820,
                        "noise_rms": 45,
                        "live_rms": 40,
                        "detail": "麦克风自动通过",
                    },
                    "midi_auto": {"status": "passed", "sent": 4, "matched": 2, "rx_bytes": 22},
                    "sd_auto": {"status": "passed", "mounted": True, "write_ok": True, "read_ok": True, "capacity_mb": 30436, "reason": "rw_verified"},
                    "battery_auto": {"status": "passed", "voltage_valid": True, "voltage_v": 4.12, "percent": 82, "charge": "charging", "reason": "chg_ok"},
                    "imu_auto": {"status": "passed", "present": True, "who_am_i": 106, "accel_g": 1.0, "gyro_dps": 1.2, "peak_gyro_dps": 48.0, "motion_ok": True},
                    "wifi_auto": {"status": "passed", "ap_count": 10, "best_rssi": -46, "best_ssid": "LabWiFi"},
                    "psram_auto": {"status": "passed", "initialized": True, "size_mb": 8, "tested_kb": 512, "reason": "rw_verified"},
                    "audio_output": {"route": "speaker", "playing": True, "headphone_inserted": False, "channel": "B", "volume": 78},
                }
                self.assertEqual(run.apply_packet(state_pkt), "state")
                self.assertTrue(run.passed)

                self.assertEqual(
                    run.apply_packet({
                        "type": "installing",
                        "session": run.session,
                        "physical": True,
                        "trigger_key": "start",
                        "hold_ms": 1005,
                    }),
                    "installing",
                )
                self.assertEqual(
                    run.apply_packet({
                        "type": "finished",
                        "session": run.session,
                        "on_device_install": True,
                        "physical": True,
                        "trigger_key": "start",
                        "installation_only": False,
                        "launcher_ready": True,
                    }),
                    "activated",
                )
                self.assertEqual(run.overall, "product_pending")
                self.assertTrue(run.confirm_product_usb("1c2904514a6c"))
                self.assertEqual(run.overall, "pass")

                writer = ReportWriter(root / "reports")
                report_path = writer.save_run(run, ["flash ok\n"])
                saved = json.loads(report_path.read_text(encoding="utf-8"))
                self.assertEqual(saved["overall"], "pass")
                self.assertEqual(saved["trigger_key"], "start")
                self.assertTrue(saved["product_usb_confirmed"])

                with (root / "reports/summary.csv").open(encoding="utf-8") as csv_file:
                    csv_rows = list(csv.DictReader(csv_file))
                self.assertEqual(len(csv_rows), 1)
                self.assertEqual(csv_rows[0]["overall"], "pass")
                self.assertEqual(csv_rows[0]["trigger_key"], "start")
            finally:
                pkg.close()

    def test_installation_only_when_not_tested(self):
        with tempfile.TemporaryDirectory() as tmp:
            pkg = FactoryPackage.load(make_dummy_package(Path(tmp)))
            try:
                run = DeviceRun(mac="1c2904514a6c", package=pkg)
                run.validate_hello({
                    "type": "hello", "product": "NullPeratorFactoryTest", "protocol": "1",
                    "board": "nullperator", "firmware": "1.2.1", "device": "1c2904514a6c",
                    "flash_configured_bytes": 16777216, "flash_physical_bytes": 16777216,
                    "on_device_install": True,
                })
                run.apply_packet({"type": "started", "session": run.session})
                run.apply_packet({
                    "type": "finished", "session": run.session, "on_device_install": True,
                    "physical": True, "trigger_key": "func", "installation_only": True, "launcher_ready": True,
                })
                run.confirm_product_usb("1c2904514a6c")
                self.assertEqual(run.overall, "installed_without_test")
            finally:
                pkg.close()

    def test_event_log_persistence_and_timeline(self):
        from station.event_log import DeviceTimelineTracker, StationEventLog

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            pkg = FactoryPackage.load(make_dummy_package(root))
            try:
                log = StationEventLog(root / "logs")
                log.record("USB", "检测到设备接入", mac="1c2904514a6c")
                run = DeviceRun(mac="1c2904514a6c", package=pkg)
                tracker = DeviceTimelineTracker("1c2904514a6c", log)

                # Press FUNC (bit 10), then release FUNC & pass IMU
                run.buttons_down_mask = 1 << 10
                run.telemetry = {
                    "microphone": {"clicks": 1, "live_rms": 180, "peak_rms": 600},
                    "audio_output": {"route": "speaker", "headphone_inserted": False},
                    "imu": {"who_am_i": 0x6A, "accel_g": 1.01},
                }
                tracker.observe_state(run)

                run.buttons_down_mask = 0
                run.buttons_done_mask = 1 << 10
                run.button_count = 1
                run.results["imu"] = "pass"
                tracker.observe_state(run)

                # Re-instantiate StationEventLog from disk to verify persistence across restarts
                reloaded = StationEventLog(root / "logs")
                entries = reloaded.recent(50, mac="1c2904514a6c")
                cats = [e["category"] for e in entries]
                self.assertIn("USB", cats)
                self.assertIn("BUTTON", cats)
                self.assertIn("MIC", cats)
                self.assertIn("AUDIO", cats)
                self.assertIn("TEST", cats)
                self.assertTrue(reloaded.today_log_path().exists())
                text = reloaded.today_log_path().read_text(encoding="utf-8")
                self.assertIn("FUNC(底边电源键)", text)
                self.assertIn("imu", text)
            finally:
                pkg.close()


if __name__ == "__main__":
    unittest.main()
