"""Guarded esptool provisioning engine supporting esptool 4.x and 5.x."""
from dataclasses import dataclass
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time
from typing import Callable

from .package import FactoryPackage
from .usb_discovery import normalize_mac

ProgressCallback = Callable[[str, int], None]


class UsbTransportError(IOError):
    """Retryable USB serial or port enumeration error."""


class FlashIdentityError(ValueError):
    """Hard failure: chip MAC or Flash capacity mismatch."""


@dataclass(frozen=True)
class EsptoolRunner:
    command: list[str]
    major_version: int

    def cmd_name(self, name: str) -> str:
        # esptool v5 uses hyphenated subcommands (write-flash), v4 uses underscores (write_flash).
        return name.replace("_", "-") if self.major_version >= 5 else name.replace("-", "_")

    def opt_val(self, val: str) -> str:
        return val.replace("_", "-") if self.major_version >= 5 else val.replace("-", "_")


def detect_esptool(explicit_python: str | None = None) -> EsptoolRunner:
    candidates: list[list[str]] = []
    if explicit_python:
        candidates.append([explicit_python, "-m", "esptool"])
    idf_py = Path.home() / ".espressif/python_env/idf5.3_py3.11_env/bin/python"
    if idf_py.exists():
        candidates.append([str(idf_py), "-m", "esptool"])
    idf6_py = Path.home() / ".espressif/python_env/idf6.0_py3.11_env/bin/python"
    if idf6_py.exists():
        candidates.append([str(idf6_py), "-m", "esptool"])
    candidates.append([sys.executable, "-m", "esptool"])
    for exe in ("esptool", "esptool.py"):
        found = shutil.which(exe)
        if found:
            candidates.append([found])

    for cmd in candidates:
        try:
            proc = subprocess.run(cmd + ["version"], capture_output=True, text=True, timeout=5)
            out = (proc.stdout or "") + "\n" + (proc.stderr or "")
            m = re.search(r"esptool(?:\.py)?\s+v?(\d+)\.", out, re.IGNORECASE)
            if proc.returncode == 0 and m:
                return EsptoolRunner(command=cmd, major_version=int(m.group(1)))
        except Exception:
            continue
    raise RuntimeError("esptool not found in ESP-IDF Python or PATH")


def parse_mac_from_log(output: str) -> str | None:
    m = re.search(r"(?im)^MAC:\s*([0-9a-f:]{17}|[0-9a-f]{12})\b", output)
    return normalize_mac(m.group(1)) if m else None


def detects_16mb_flash(output: str) -> bool:
    return bool(re.search(r"(?im)^Detected flash size:\s*16MB\b", output))


def is_transport_failure(output: str, timed_out: bool) -> bool:
    if timed_out:
        return True
    return bool(
        re.search(
            r"could not open port|failed to connect|no serial data|port (?:disappeared|is busy)|"
            r"resource busy|device disconnected|serial(?:exception| data stream stopped)|"
            r"packet (?:header|content)|device (?:not configured|reports readiness)|"
            r"write timeout|clearcommerror|no such file or directory",
            output,
            re.IGNORECASE,
        )
    )


class GuardedFlasher:
    def __init__(self, runner: EsptoolRunner | None = None, baud: int = 921600):
        self.runner = runner or detect_esptool()
        self.baud = baud

    def _run(
        self,
        args: list[str],
        timeout: float,
        on_line: Callable[[str], None] | None = None,
    ) -> tuple[int, str]:
        full_cmd = self.runner.command + args
        proc = subprocess.Popen(
            full_cmd,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            encoding="utf-8",
            errors="replace",
            bufsize=1,
        )
        lines: list[str] = []
        deadline = time.monotonic() + timeout
        timed_out = False
        assert proc.stdout is not None
        try:
            for line in proc.stdout:
                lines.append(line)
                if on_line:
                    on_line(line)
                if time.monotonic() > deadline:
                    timed_out = True
                    proc.kill()
                    break
            rc = proc.wait(timeout=max(1.0, deadline - time.monotonic()))
        except subprocess.TimeoutExpired:
            timed_out = True
            proc.kill()
            proc.wait()
            rc = -1
        output = "".join(lines)
        if rc != 0 and is_transport_failure(output, timed_out):
            raise UsbTransportError(output.strip() or "esptool transport error")
        return rc, output

    def _wait_for_port(self, find_port: Callable[[], str | None], timeout_s: float = 8.0) -> str:
        deadline = time.monotonic() + timeout_s
        while time.monotonic() < deadline:
            port = find_port()
            if port:
                return port
            time.sleep(0.12)
        raise UsbTransportError("等待设备 USB 串口超时")

    def probe_and_verify(
        self,
        expected_mac: str,
        find_port: Callable[[], str | None],
        log_sink: list[str],
        attempts: int = 6,
    ) -> str:
        """Connect to blank or running ESP32-S3, verify MAC & 16MB Flash, stay in stub."""
        last_err: Exception | None = None
        for attempt in range(attempts):
            try:
                port = self._wait_for_port(find_port, timeout_s=5.0)
                rc, out = self._run(
                    [
                        "--chip", "esp32s3",
                        "--port", port,
                        "--before", self.runner.opt_val("default_reset"),
                        "--after", self.runner.opt_val("no_reset"),
                        self.runner.cmd_name("flash_id"),
                    ],
                    timeout=20.0,
                )
                log_sink.append(f"[probe #{attempt + 1} port={port} rc={rc}]\n{out}\n")
                if rc != 0:
                    raise IOError(f"flash_id failed (rc={rc})")
                actual_mac = parse_mac_from_log(out)
                if actual_mac != expected_mac:
                    raise FlashIdentityError(
                        f"芯片 MAC ({actual_mac}) 与接入 USB 设备 ({expected_mac}) 不一致，已中止烧录"
                    )
                if not detects_16mb_flash(out):
                    raise FlashIdentityError("未检测到 16 MiB Flash，已中止烧录")
                return port
            except UsbTransportError as exc:
                last_err = exc
                log_sink.append(f"[probe #{attempt + 1} transport retry] {exc}\n")
                time.sleep(0.2)
        raise UsbTransportError(f"无法连接设备 {expected_mac}: {last_err}")

    def matches_installed(
        self,
        port: str,
        expected_mac: str,
        package: FactoryPackage,
        log_sink: list[str],
    ) -> bool:
        """Fast check via flash_md5 on partitions, launcher, product app, and factory app."""
        check_names = ("partitions.bin", "factory-nvs.bin", "launcher.bin", "nullperator.bin", "factory.bin")
        for name in check_names:
            img = package.image_by_name(name)
            expected_md5 = hashlib.md5(img.path.read_bytes()).hexdigest()
            rc, out = self._run(
                [
                    "--chip", "esp32s3",
                    "--port", port,
                    "--baud", str(self.baud),
                    "--before", self.runner.opt_val("no_reset"),
                    "--after", self.runner.opt_val("no_reset"),
                    self.runner.cmd_name("flash_md5"),
                    hex(img.offset),
                    str(img.size),
                ],
                timeout=30.0,
            )
            log_sink.append(f"[md5 {name} rc={rc}]\n{out}\n")
            if rc != 0:
                return False
            if parse_mac_from_log(out) != expected_mac:
                raise FlashIdentityError("校验期间芯片 MAC 不一致")
            m = re.search(r"([0-9a-f]{32})", out.lower())
            if not m or m.group(1) != expected_md5:
                return False
        return True

    def write_all_images(
        self,
        port: str,
        expected_mac: str,
        package: FactoryPackage,
        log_sink: list[str],
        progress: ProgressCallback | None = None,
    ) -> None:
        """Write all 7 images in one verified pass; leave stub ready for watchdog reset."""
        args = [
            "--chip", "esp32s3",
            "--port", port,
            "--baud", str(self.baud),
            "--before", self.runner.opt_val("no_reset"),
            "--after", self.runner.opt_val("no_reset"),
            self.runner.cmd_name("write_flash"),
            "--flash_mode" if self.runner.major_version < 5 else "--flash-mode", "keep",
            "--flash_freq" if self.runner.major_version < 5 else "--flash-freq", "keep",
            "--flash_size" if self.runner.major_version < 5 else "--flash-size", "16MB",
        ]
        for img in package.images:
            args.extend([hex(img.offset), str(img.path)])

        total_bytes = sum(img.size for img in package.images)
        written_files = 0
        current_pct = 0

        def handle_line(line: str) -> None:
            nonlocal written_files, current_pct
            if "Hash of data verified." in line:
                written_files += 1
            m = re.search(r"\((\d+)\s*%\)", line)
            if m and progress:
                file_pct = int(m.group(1))
                overall = min(99, int(((written_files + file_pct / 100.0) / max(1, len(package.images))) * 100))
                if overall != current_pct:
                    current_pct = overall
                    progress(f"正在烧录 ({written_files + 1}/{len(package.images)}) {overall}%", overall)

        if progress:
            progress(f"开始写入 {len(package.images)} 个镜像 ({total_bytes // 1024} KiB)", 1)
        rc, out = self._run(args, timeout=180.0, on_line=handle_line)
        log_sink.append(f"[write_flash port={port} rc={rc}]\n{out}\n")
        if rc != 0:
            raise IOError(f"write_flash failed (rc={rc})")
        if parse_mac_from_log(out) != expected_mac:
            raise FlashIdentityError("烧录回执中的芯片 MAC 与目标不一致")
        verified = len(re.findall(r"(?im)^Hash of data verified\.\s*$", out))
        if verified != len(package.images):
            raise UsbTransportError(f"镜像校验回执不完整 ({verified}/{len(package.images)})")
        if progress:
            progress("7 个镜像烧录并校验完成", 100)

    def watchdog_reset(
        self,
        port: str,
        expected_mac: str,
        log_sink: list[str],
    ) -> None:
        """Exit ESP32-S3 USB-Serial/JTAG download mode cleanly via watchdog reset."""
        rc, out = self._run(
            [
                "--chip", "esp32s3",
                "--port", port,
                "--no-stub",
                "--before", self.runner.opt_val("no_reset"),
                "--after", self.runner.opt_val("watchdog_reset"),
                self.runner.cmd_name("read_mac"),
            ],
            timeout=25.0,
        )
        log_sink.append(f"[watchdog_reset port={port} rc={rc}]\n{out}\n")
        if rc != 0:
            raise IOError(f"watchdog_reset failed (rc={rc})")
        actual = parse_mac_from_log(out)
        if actual and actual != expected_mac:
            raise FlashIdentityError(f"重启阶段芯片 MAC 不一致 ({actual} != {expected_mac})")

    def provision(
        self,
        expected_mac: str,
        package: FactoryPackage,
        inspect_existing: bool,
        find_port: Callable[[], str | None],
        log_sink: list[str],
        progress: ProgressCallback | None = None,
    ) -> tuple[str, str]:
        """Full guarded provisioning with retry. Returns (action, last_port)."""
        last_err: Exception | None = None
        for retry in range(3):
            try:
                if progress:
                    progress("正在探测设备芯片与 16 MiB Flash…", 0)
                port = self.probe_and_verify(expected_mac, find_port, log_sink)
                action = "reflashed" if not inspect_existing else "installed"
                skip_write = False
                if inspect_existing:
                    if progress:
                        progress("检查设备是否已烧录当前出厂包…", 5)
                    if self.matches_installed(port, expected_mac, package, log_sink):
                        action = "verified"
                        skip_write = True
                if not skip_write:
                    self.write_all_images(port, expected_mac, package, log_sink, progress=progress)
                if progress:
                    progress("触发看门狗重启进入工测…", 100)
                self.watchdog_reset(port, expected_mac, log_sink)
                return action, port
            except UsbTransportError as exc:
                last_err = exc
                if retry < 2:
                    if progress:
                        progress(f"串口重连重试 ({retry + 1}/2)…", -1)
                    time.sleep(0.8 * (retry + 1))
        raise UsbTransportError(f"烧录失败（已重试 3 次）: {last_err}")
