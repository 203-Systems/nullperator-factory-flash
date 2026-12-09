#!/usr/bin/env python3
"""Assemble and verify the 7-image NullPerator factory provisioning bundle."""
import argparse
import csv
import hashlib
import json
from pathlib import Path
import re
import shutil
import struct
import subprocess
import sys
import tempfile
from uuid import UUID, uuid5
from zipfile import ZipFile, ZIP_DEFLATED
import zlib

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_IDF = Path.home() / "esp/esp-idf-v5.3.5"

TABLE = 0x8000
NVS = 0x9000
OTADATA = 0xE000
LAUNCHER = 0x10000
LAUNCHER_SIZE = 0x180000
COREDUMP = 0x190000
COREDUMP_SIZE = 0x10000
PRODUCT = 0x1A0000
FACTORY = 0x700000
FACTORY_SLOT_SIZE = 0x180000
FLASH_SIZE = 16 * 1024 * 1024

FIXED = [
    ("nvs", 1, 2, NVS, 0x5000),
    ("otadata", 1, 0, OTADATA, 0x2000),
    ("app0", 0, 0x20, LAUNCHER, LAUNCHER_SIZE),
    ("coredump", 1, 3, COREDUMP, COREDUMP_SIZE),
]
FACTORY_SLOT = ("factory_test", 0, 0x11, FACTORY, FACTORY_SLOT_SIZE)
PRODUCT_LABEL = "nullperator"
PRODUCT_APP_ID = "20300000-0000-4000-8000-000000000001"
LAYOUT = "launcher-nullperator-factory-v1"
DEFAULT_COMMUNITY_API = "https://apps.203.io/community/api"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def parse_partitions(data: bytes) -> list[tuple[str, int, int, int, int]]:
    entries = []
    for start in range(0, len(data), 32):
        chunk = data[start : start + 32]
        if chunk[:2] == b"\xeb\xeb":
            expected_md5 = hashlib.md5(data[:start]).digest()
            assert chunk[16:] == expected_md5, "partition table MD5 mismatch"
            return entries
        magic, kind, subtype, offset, size, name, flags = struct.unpack("<HBBII16sI", chunk)
        assert magic == 0x50AA and flags == 0, f"invalid partition entry at {start}"
        entries.append((name.split(b"\x00")[0].decode(), kind, subtype, offset, size))
    raise AssertionError("partition table missing MD5 sentinel")


def build_partition_table(entries: list[tuple[str, int, int, int, int]], total_len: int = 0x1000) -> bytes:
    buf = bytearray()
    for name, kind, subtype, offset, size in entries:
        encoded = name.encode("ascii")
        assert len(encoded) <= 15, f"partition label too long: {name}"
        buf += struct.pack("<HBBII16sI", 0x50AA, kind, subtype, offset, size, encoded.ljust(16, b"\x00"), 0)
    md5 = hashlib.md5(bytes(buf)).digest()
    buf += b"\xeb\xeb" + (b"\xff" * 14) + md5
    return bytes(buf).ljust(total_len, b"\xff")


def nvs_crc(data: bytes) -> int:
    return zlib.crc32(data, 0xFFFFFFFF)


def read_nvs_values(data: bytes) -> dict[tuple[str, str], object]:
    assert len(data) == OTADATA - NVS, "unexpected NVS partition size"
    namespaces: dict[int, str] = {}
    values: dict[tuple[str, str], object] = {}
    for start in range(0, len(data), 4096):
        page = data[start : start + 4096]
        slot = 0
        while slot < 126:
            bitmap = (page[32 + slot // 4] >> (2 * (slot % 4))) & 3
            if bitmap != 2:
                slot += 1
                continue
            at = 64 + slot * 32
            entry = page[at : at + 32]
            ns, kind, span = entry[:3]
            assert 0 < span <= 126 - slot
            assert struct.unpack_from("<I", entry, 4)[0] == nvs_crc(entry[:4] + entry[8:]), "NVS entry CRC"
            key = entry[8:24].split(b"\x00")[0].decode()
            if ns == 0:
                assert kind == 1 and span == 1
                namespaces[entry[24]] = key
            elif kind == 0x21:
                size = struct.unpack_from("<H", entry, 24)[0]
                assert 1 < size <= 32 * (span - 1)
                raw = page[at + 32 : at + 32 + size]
                assert raw[-1] == 0 and struct.unpack_from("<I", entry, 28)[0] == nvs_crc(raw), "NVS string CRC"
                values[(namespaces[ns], key)] = raw[:-1].decode()
            else:
                assert span == 1 and kind in (1, 8)
                val = entry[24] if kind == 1 else struct.unpack_from("<Q", entry, 24)[0]
                values[(namespaces[ns], key)] = val
            slot += span
    return values


def check_esp_app(data: bytes, expected_project: str | None = None, expected_version: str | None = None) -> tuple[str, str]:
    assert len(data) >= 288 and data[0] == 0xE9 and data[12:14] == b"\x09\x00", "not an ESP32-S3 app image"
    assert data[32:36] == bytes.fromhex("3254cdab"), "missing ESP app descriptor"
    version = data[48:80].split(b"\x00")[0].decode("utf-8", errors="replace")
    project = data[80:112].split(b"\x00")[0].decode("utf-8", errors="replace")
    if expected_project is not None:
        assert project == expected_project, f"expected project {expected_project}, got {project}"
    if expected_version is not None:
        assert version == expected_version, f"expected version {expected_version}, got {version}"
    return project, version


def download_launcher_recovery(cache_dir: Path, cli: str, api: str) -> tuple[dict, bytes]:
    cache_dir.mkdir(parents=True, exist_ok=True)
    plan_file = cache_dir / "plan.json"
    if not plan_file.exists():
        print(f"Downloading official NullPerator 203 Launcher recovery plan from {api} ...")
        subprocess.run(
            [cli, "--api", api, "devices", "recover", "--target", "nullperator", "--out", str(cache_dir), "--json"],
            check=True,
        )
    plan = json.loads(plan_file.read_text(encoding="utf-8"))
    assert plan["target"] == "nullperator" and plan["flash_size"] == FLASH_SIZE
    launcher_file = cache_dir / Path(plan["files"][0]).name
    data = launcher_file.read_bytes()
    assert len(data) == plan["launcher"]["size"], "Launcher size mismatch"
    assert sha256_hex(data) == plan["launcher"]["sha256"], "Launcher SHA-256 mismatch"
    return plan, data


def generate_factory_nvs(idf: Path, template: Path, product_record: str) -> bytes:
    generator = idf / "components/nvs_flash/nvs_partition_generator/nvs_partition_gen.py"
    assert generator.exists(), f"NVS generator not found: {generator}"
    idf_py = Path.home() / ".espressif/python_env/idf5.3_py3.11_env/bin/python"
    py = str(idf_py) if idf_py.exists() else sys.executable
    with tempfile.TemporaryDirectory() as staging:
        src = Path(staging) / "factory-nvs.csv"
        dst = Path(staging) / "factory-nvs.bin"
        with src.open("w", newline="", encoding="utf-8") as handle:
            handle.write(template.read_text(encoding="utf-8"))
            writer = csv.writer(handle)
            writer.writerow(("l_apps_v2", "namespace", "", ""))
            writer.writerow((PRODUCT_LABEL, "data", "string", product_record))
        subprocess.run([py, str(generator), "generate", str(src), str(dst), "0x5000"], check=True)
        image = dst.read_bytes()
    parsed = read_nvs_values(image)
    assert parsed == {
        ("sys_update", "state"): (1 << 32) | FACTORY,
        ("launcher", "DDLB"): 0,
        ("launcher", "bootToApp"): 0,
        ("l_apps_v2", PRODUCT_LABEL): product_record,
    }, "NVS verification failed"
    return image


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--firmware", type=Path, default=ROOT / "out/firmware")
    parser.add_argument("--product-app", type=Path, default=ROOT / "out/nullperator-app/picoTracker.bin")
    parser.add_argument("--product-meta", type=Path, default=ROOT / "out/nullperator-app/metadata.json")
    parser.add_argument("--launcher-cache", type=Path, default=ROOT / "out/launcher-recovery")
    parser.add_argument("--idf", type=Path, default=DEFAULT_IDF)
    parser.add_argument("--cli", default="203cli")
    parser.add_argument("--api", default=DEFAULT_COMMUNITY_API)
    parser.add_argument("--revision", type=int, default=1)
    parser.add_argument("--output", type=Path, default=ROOT / "release/packages/factory-package-nullperator.zip")
    args = parser.parse_args()

    cli = shutil.which(args.cli) or args.cli
    plan, merged_launcher = download_launcher_recovery(args.launcher_cache, cli, args.api)

    # 1. Verify official Launcher 0.3.3 merged binary.
    boot = merged_launcher[:TABLE]
    launcher_pt = merged_launcher[TABLE:NVS]
    otadata = merged_launcher[OTADATA:LAUNCHER]
    launcher_app = merged_launcher[LAUNCHER:]

    assert boot[0] == 0xE9 and (boot[3] >> 4) == 4, "Launcher bootloader must declare 16 MiB Flash"
    assert b"sys_update\x00" in boot and b"state\x00" in boot, "Launcher bootloader lacks sys_update routing"
    assert parse_partitions(launcher_pt) == FIXED, "Launcher fixed partition table mismatch"

    launcher_ver = plan["launcher"]["version"]
    check_esp_app(launcher_app, "launcher203", f"{launcher_ver}-nullperator")
    assert len(launcher_app) <= LAUNCHER_SIZE
    serial_launcher_ver = f"{launcher_ver}-idf"
    assert f"Launcher {serial_launcher_ver}\x00".encode() in launcher_app
    assert b"203 Systems NullPerator\x00" in launcher_app

    # 2. Verify factory test firmware.
    factory_bin = (args.firmware / "nullperator_factory_test.bin").read_bytes()
    _, factory_ver = check_esp_app(factory_bin, "nullperator_factory_test")
    assert len(factory_bin) <= FACTORY_SLOT_SIZE, f"factory firmware exceeds 1 MiB: {len(factory_bin)}"
    assert (factory_bin[3] >> 4) == 4, "factory firmware must declare 16 MiB Flash"
    assert b"NullPeratorFactoryTest\x00" in factory_bin
    factory_pt = (args.firmware / "partition_table/partition-table.bin").read_bytes()
    assert parse_partitions(factory_pt) == FIXED + [FACTORY_SLOT], "factory partitions.csv mismatch"

    # 3. Verify NullPerator product app (ota_0 @ 0x1A0000).
    product_bin = args.product_app.read_bytes()
    product_project, product_desc_ver = check_esp_app(product_bin)
    product_meta = {}
    if args.product_meta.exists():
        product_meta = json.loads(args.product_meta.read_text(encoding="utf-8"))
    product_version = product_meta.get("version") or product_desc_ver or "0.2.0"
    if product_version == "1" and product_meta.get("git_rev"):
        product_version = f"0.2.0-{product_meta['git_rev']}"
    if not re.fullmatch(r"[\x20-\x7e]{1,32}", product_version):
        product_version = "0.2.0"

    product_slot_size = (len(product_bin) + 0xFFFF) & ~0xFFFF
    assert product_slot_size > 0 and PRODUCT + product_slot_size <= FACTORY, (
        f"NullPerator image ({len(product_bin)} bytes) exceeds ota_0 region before 0x700000"
    )
    product_slot = (PRODUCT_LABEL, 0, 0x10, PRODUCT, product_slot_size)
    combined_pt = build_partition_table(FIXED + [product_slot, FACTORY_SLOT])
    assert parse_partitions(combined_pt) == FIXED + [product_slot, FACTORY_SLOT]

    # 4. Generate Launcher l_apps_v2 registration & factory-first-boot NVS.
    product_sha = sha256_hex(product_bin)
    template_backup_uuid = str(uuid5(UUID(PRODUCT_APP_ID), "nullperator-factory"))
    app_record = {
        "schema": 2,
        "id": PRODUCT_APP_ID,
        "target": "nullperator",
        "name": "NullPerator",
        "description": "Eight-track portable music tracker",
        "version": product_version,
        "build": 1,
        "source": "catalog",
        "image_sha256": product_sha,
        "offset": PRODUCT,
        "image_size": len(product_bin),
        "backup_key": template_backup_uuid,
        "spiffs": "",
        "fat": [],
    }
    app_record_json = json.dumps(app_record, ensure_ascii=False, separators=(",", ":"))
    nvs_bin = generate_factory_nvs(args.idf, ROOT / "firmware/factory-nvs.csv", app_record_json)

    # 5. Assemble 7-image bundle + manifest.
    images = [
        (0x0, "bootloader.bin", boot),
        (TABLE, "partitions.bin", combined_pt),
        (NVS, "factory-nvs.bin", nvs_bin),
        (OTADATA, "otadata.bin", otadata),
        (LAUNCHER, "launcher.bin", launcher_app),
        (PRODUCT, "nullperator.bin", product_bin),
        (FACTORY, "factory.bin", factory_bin),
    ]
    manifest = {
        "chip": "esp32s3",
        "protocol": "1",
        "serial_prefix": "NPFT ",
        "product": "NullPeratorFactoryTest",
        "board": "nullperator",
        "hardware": "v4-es8389-lcdrst0-phonedet9",
        "firmware": factory_ver,
        "layout": LAYOUT,
        "package_revision": args.revision,
        "flash_size": FLASH_SIZE,
        "finish_keys": ["start"],
        "tests": ["buttons", "microphone", "midi", "sdcard", "battery", "imu", "wifi", "psram"],
        "launcher_version": serial_launcher_ver,
        "launcher_release": plan["launcher"],
        "product_release": {
            "name": "NullPerator",
            "project_name": product_project,
            "version": product_version,
            "git_rev": product_meta.get("git_rev", ""),
            "v4_pins_patched": product_meta.get("v4_pins_patched", True),
            "app_id": PRODUCT_APP_ID,
            "partition": PRODUCT_LABEL,
            "offset": PRODUCT,
            "slot_size": product_slot_size,
            "size": len(product_bin),
            "sha256": product_sha,
            "usb_vid": 0x0203,
            "usb_pid": 0x2040,
            "usb_product": "NullTracker",
        },
        "images": [
            {"offset": hex(offset), "file": name, "size": len(data), "sha256": sha256_hex(data)}
            for offset, name, data in images
        ],
    }

    args.output.parent.mkdir(parents=True, exist_ok=True)
    with ZipFile(args.output, "w", ZIP_DEFLATED) as zf:
        for _, name, data in images:
            zf.writestr(name, data)
        zf.writestr("manifest.json", json.dumps(manifest, ensure_ascii=False, indent=2) + "\n")

    print(
        f"Assembled {args.output}: Factory {factory_ver}, Launcher {launcher_ver}, "
        f"NullPerator {product_version} ({len(product_bin)} B @ {hex(PRODUCT)})"
    )


if __name__ == "__main__":
    main()
