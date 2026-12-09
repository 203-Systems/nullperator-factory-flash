"""Cross-platform USB discovery for ESP32-S3 USB-Serial/JTAG and NullPerator product USB."""
from dataclasses import dataclass
import os
import platform
import re
import subprocess

ESP_USB_VID = 0x303A
ESP_USB_PID = 0x1001
PRODUCT_USB_VID = 0x0203
PRODUCT_USB_PID = 0x2040


@dataclass(frozen=True)
class SerialDevice:
    mac: str
    port: str
    vid: int
    pid: int


@dataclass(frozen=True)
class UsbSnapshot:
    esp_serial: list[SerialDevice]
    product_macs: set[str]

    def port_for(self, mac: str) -> str | None:
        matches = [d for d in self.esp_serial if d.mac == mac]
        if len(matches) != 1:
            return None
        port = matches[0].port
        if sum(1 for d in self.esp_serial if d.port == port) != 1:
            return None
        if platform.system() != "Windows" and not os.path.exists(port):
            return None
        return port


def normalize_mac(raw: str | None) -> str | None:
    if not raw:
        return None
    cleaned = raw.strip().lower().replace(":", "").replace("-", "")
    return cleaned if re.fullmatch(r"[0-9a-f]{12}", cleaned) else None


def parse_macos_ioreg(text: str, product_vid: int = PRODUCT_USB_VID, product_pid: int = PRODUCT_USB_PID) -> UsbSnapshot:
    """Parse `ioreg -r -c IOUSBHostDevice -l` output into ESP serial and NullPerator product sets."""
    esp_serial: list[SerialDevice] = []
    product_macs: set[str] = set()

    # Split at top-level IOUSBHostDevice entries (`+-o ... <class IOUSBHostDevice`).
    blocks = re.split(r"(?=^\+-o\s+.*<class IOUSBHostDevice\b)", text, flags=re.MULTILINE)
    for block in blocks:
        if "<class IOUSBHostDevice" not in block:
            continue
        vid_m = re.search(r'"idVendor"\s*=\s*(\d+)', block)
        pid_m = re.search(r'"idProduct"\s*=\s*(\d+)', block)
        ser_m = re.search(r'"(?:kUSBSerialNumberString|USB Serial Number)"\s*=\s*"([^"]+)"', block)
        if not (vid_m and pid_m and ser_m):
            continue
        vid = int(vid_m.group(1))
        pid = int(pid_m.group(1))
        mac = normalize_mac(ser_m.group(1))
        if not mac:
            continue
        if vid == ESP_USB_VID and pid == ESP_USB_PID:
            port_m = re.search(r'"IOCalloutDevice"\s*=\s*"(/dev/cu\.[^"]+)"', block)
            if port_m:
                esp_serial.append(SerialDevice(mac=mac, port=port_m.group(1), vid=vid, pid=pid))
        elif vid == product_vid and pid == product_pid:
            product_macs.add(mac)

    esp_serial.sort(key=lambda d: d.port)
    return UsbSnapshot(esp_serial=esp_serial, product_macs=product_macs)


def scan_usb(product_vid: int = PRODUCT_USB_VID, product_pid: int = PRODUCT_USB_PID) -> UsbSnapshot:
    if platform.system() == "Darwin":
        try:
            proc = subprocess.run(
                ["ioreg", "-r", "-c", "IOUSBHostDevice", "-l"],
                capture_output=True,
                text=True,
                timeout=4,
                check=False,
            )
            if proc.returncode == 0 and proc.stdout:
                return parse_macos_ioreg(proc.stdout, product_vid=product_vid, product_pid=product_pid)
        except Exception:
            pass

    # Fallback / Windows / Linux path using pyserial.
    esp_serial: list[SerialDevice] = []
    product_macs: set[str] = set()
    try:
        from serial.tools import list_ports

        for info in list_ports.comports():
            mac = normalize_mac(info.serial_number)
            if not mac:
                continue
            if info.vid == ESP_USB_VID and info.pid == ESP_USB_PID:
                esp_serial.append(SerialDevice(mac=mac, port=info.device, vid=info.vid, pid=info.pid))
            elif info.vid == product_vid and info.pid == product_pid:
                product_macs.add(mac)
    except Exception:
        pass

    esp_serial.sort(key=lambda d: d.port)
    return UsbSnapshot(esp_serial=esp_serial, product_macs=product_macs)
