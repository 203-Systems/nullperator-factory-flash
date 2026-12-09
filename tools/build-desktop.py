#!/usr/bin/env python3
"""Build standalone macOS Universal (.app) and Windows 64-bit (.exe) NullPerator Factory Tools."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
from zipfile import ZipFile, ZIP_DEFLATED

ROOT = Path(__file__).resolve().parents[1]
DESKTOP = ROOT / "desktop"
STAGED = DESKTOP / "internal/assets/staged"
ESPTOOL_CACHE = ROOT / "out/esptool"
DEFAULT_PACKAGE = ROOT / "release/packages/factory-package-nullperator.zip"

ESPTOOL_VERSION = "v5.4.0"
ESPTOOL_SHA256 = {
    "esptool-v5.4.0-macos-arm64.tar.gz": "ba332671130939e2e6db90c2784488f7e62a1459b0fe3c5ec66e9a366821de7a",
    "esptool-v5.4.0-macos-amd64.tar.gz": "910bb64fe39a84c792752701293c8aa294faeef229fe8705ecd6955b01db3778",
    "esptool-v5.4.0-windows-amd64.zip": "b7f6b9dd301a210b31f4829118c909c84aae23107f9ca1fdc14ccf4d7384be2e",
}


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def ensure_esptool_archives() -> dict[str, Path]:
    ESPTOOL_CACHE.mkdir(parents=True, exist_ok=True)
    paths: dict[str, Path] = {}
    for name, expected in ESPTOOL_SHA256.items():
        p = ESPTOOL_CACHE / name
        if not p.exists():
            subprocess.run(
                ["gh", "release", "download", ESPTOOL_VERSION, "--repo", "espressif/esptool", "--pattern", name, "--clobber"],
                cwd=str(ESPTOOL_CACHE),
                check=True,
            )
        actual = sha256_file(p)
        if actual != expected:
            raise RuntimeError(f"SHA-256 mismatch for {name}: got {actual}, expected {expected}")
        paths[name] = p
    return paths


def extract_esptool_binaries(archives: dict[str, Path], dest_dir: Path) -> dict[str, Path]:
    dest_dir.mkdir(parents=True, exist_ok=True)
    out: dict[str, Path] = {}

    for key, arch_name, member_suffix, target_name in [
        ("darwin_arm64", "esptool-v5.4.0-macos-arm64.tar.gz", "/esptool", "esptool-macos-arm64"),
        ("darwin_amd64", "esptool-v5.4.0-macos-amd64.tar.gz", "/esptool", "esptool-macos-amd64"),
    ]:
        target = dest_dir / target_name
        with tarfile.open(archives[arch_name], "r:gz") as tf:
            member = next(m for m in tf.getmembers() if m.name.endswith(member_suffix) and m.isfile())
            src = tf.extractfile(member)
            assert src is not None
            target.write_bytes(src.read())
        target.chmod(0o755)
        out[key] = target

    win_target = dest_dir / "esptool-windows-amd64.exe"
    with ZipFile(archives["esptool-v5.4.0-windows-amd64.zip"], "r") as zf:
        member_name = next(n for n in zf.namelist() if n.endswith("/esptool.exe"))
        win_target.write_bytes(zf.read(member_name))
    out["windows_amd64"] = win_target
    return out


def generate_macos_icns(dest_icns: Path) -> bool:
    """Generate a crisp NullPerator-styled app icon (.icns) using Pillow + macOS iconutil."""
    try:
        from PIL import Image, ImageDraw
    except ImportError:
        return False
    if not shutil.which("iconutil"):
        return False

    with tempfile.TemporaryDirectory() as tmp:
        iconset = Path(tmp) / "AppIcon.iconset"
        iconset.mkdir()

        def draw_icon(size: int) -> Image.Image:
            img = Image.new("RGBA", (size, size), (0, 0, 0, 0))
            d = ImageDraw.Draw(img)
            pad = int(size * 0.06)
            r = int(size * 0.22)
            # Sleek metallic dark-slate body with cyan highlight border
            d.rounded_rectangle([pad, pad, size - pad, size - pad], radius=r, fill=(18, 24, 36, 255), outline=(56, 189, 248, 255), width=max(2, size // 42))
            # Top 240x240 display bezel
            sx0, sy0, sx1, sy1 = int(size * 0.19), int(size * 0.16), int(size * 0.81), int(size * 0.54)
            d.rounded_rectangle([sx0, sy0, sx1, sy1], radius=max(3, size // 28), fill=(10, 14, 22, 255), outline=(148, 163, 184, 255), width=max(1, size // 96))
            # 4-color inspection stripe inside screen
            colors = [(239, 68, 68), (34, 197, 94), (59, 130, 246), (250, 204, 21)]
            bw = (sx1 - sx0 - max(4, size // 32) * 2) // 4
            bx = sx0 + max(4, size // 32)
            by0, by1 = sy0 + max(4, size // 26), sy0 + max(8, size // 12)
            for idx, col in enumerate(colors):
                d.rectangle([bx + idx * bw, by0, bx + (idx + 1) * bw - 1, by1], fill=col + (255,))
            # Green PASS checkmark bars
            d.rounded_rectangle([bx, by1 + max(4, size // 28), sx1 - max(4, size // 32), sy1 - max(4, size // 26)], radius=max(2, size // 40), fill=(22, 163, 74, 255))
            # D-pad circles (left) + A/B & START yellow highlight (right)
            cr = max(2, int(size * 0.055))
            cx, cy = int(size * 0.31), int(size * 0.72)
            step = int(size * 0.095)
            for ox, oy in [(0, -step), (0, step), (-step, 0), (step, 0)]:
                d.ellipse([cx + ox - cr, cy + oy - cr, cx + ox + cr, cy + oy + cr], fill=(226, 232, 240, 255))
            for ox, oy, col in [(0.62, 0.71, (226, 232, 240, 255)), (0.74, 0.64, (226, 232, 240, 255)), (0.61, 0.82, (148, 163, 184, 255)), (0.74, 0.82, (250, 204, 21, 255))]:
                px, py = int(size * ox), int(size * oy)
                d.ellipse([px - cr, py - cr, px + cr, py + cr], fill=col)
            return img

        master = draw_icon(1024)
        for sz in (16, 32, 128, 256, 512):
            master.resize((sz, sz), Image.Resampling.LANCZOS).save(iconset / f"icon_{sz}x{sz}.png")
            master.resize((sz * 2, sz * 2), Image.Resampling.LANCZOS).save(iconset / f"icon_{sz}x{sz}@2x.png")

        subprocess.run(["iconutil", "-c", "icns", str(iconset), "-o", str(dest_icns)], check=True)
    return dest_icns.exists()


def verify_windows_pe_gui(exe_path: Path) -> None:
    data = exe_path.read_bytes()
    assert data[:2] == b"MZ", "Not a valid PE executable (missing MZ)"
    pe_off = struct.unpack_from("<I", data, 0x3C)[0]
    assert data[pe_off : pe_off + 4] == b"PE\x00\x00", "Missing PE signature"
    machine = struct.unpack_from("<H", data, pe_off + 4)[0]
    assert machine == 0x8664, f"Expected AMD64 PE (0x8664), got {hex(machine)}"
    opt_off = pe_off + 24
    opt_magic = struct.unpack_from("<H", data, opt_off)[0]
    assert opt_magic == 0x20B, f"Expected PE32+ (0x20B), got {hex(opt_magic)}"
    subsystem = struct.unpack_from("<H", data, opt_off + 68)[0]
    assert subsystem == 2, f"Expected Windows GUI subsystem (2), got {subsystem}"


def run_go(env_extra: dict[str, str], args: list[str]) -> None:
    env = os.environ.copy()
    env.update(env_extra)
    subprocess.run(["go"] + args, cwd=str(DESKTOP), env=env, check=True)


def write_usage_readme(dest: Path, firmware_ver: str, launcher_ver: str, product_ver: str, platform_label: str) -> None:
    text = f"""NullPerator（零序）工厂自动烧录与单屏测试工具 — {platform_label}
====================================================================
内置固件版本：
  - 工测固件：NullPeratorFactoryTest v{firmware_ver}
  - 启动器：  203 Launcher {launcher_ver}
  - 主固件：  NullPerator {product_ver}（V4 引脚适配版）
  - 烧录器：  官方独立版 esptool {ESPTOOL_VERSION}（无需安装 Python / 驱动）

使用步骤：
  1. 双击运行本程序，自动打开本地工位界面（默认自动监听 USB，支持 USB Hub 多台并行，右上角可调并发上限 1/2/4/8 台）。
  2. 直接插入多台零序 USB-C，工位在 0.15 秒内自动识别设备状态（ESP 烧录口 / 已激活零序 NullTracker），
     每口独立锁 + 每次写前/写后双校验 12 位 MAC 与 16 MiB Flash，绝不串台；
     USB Hub 波动自动降速重试（921600 -> 460800 -> 230400）；中途拔线自动停止烧录并释放进程树；
     烧录失败或中途拔线的板子重新插到任意 Hub 口会自动续刷重试。
  3. 界面顶部 6 个状态统计卡片可一键筛选：全部设备 / 未烧录(已停止) / 排队与烧录中 / 烧录成功 / 烧录失败 / 整机 PASS(已激活)。
     对任意一台设备不满意时，随时点击卡片上的「整机重新烧录」强制重写全部 7 个镜像并重新锁定工测首启；
     烧录中也可点击单台「停止烧录」或顶部「停止全部烧录」即时安全中止。
  4. 烧录完成后看门狗自动重启直入单屏工测界面（常亮，不会自动熄屏，且未长按 START 满 1 秒前断电重插仍锁在工测）。
     测试员全程只看机身屏幕即可完成全部 10 项检测（无需看电脑屏幕）：
       - 顶部 8 色条 + 四角白框 + 3 阶 PWM 背光自检：屏幕目测
       - 11 颗按键（正面 8 键 + 背面 LB/RB + 底边电源 FUNC）
       - 板载麦克风（按键时自动检测 3 次敲击声，也可轻敲/说话）
       - microSD 卡自动挂载 + 4 KiB 写入/回读校验
       - 3.5mm MIDI IN/OUT 回环线自动校验
       - 电池电压与充电 IC（CHG/FUL）自动校验（故障/过压直接报红）
       - 6 轴陀螺仪 LSM6DS3TR-C 自动校验（~1g 重力 + 拿起/轻晃动态角速度 ≥ 25 dps）
       - Wi-Fi 2.4GHz 射频扫描自动校验
       - 8 MB Octal PSRAM 容量与 512 KiB 三轮模式读写自动校验
       - 扬声器外放 & 插耳机 L/R 交替听音（含音频通道开关自检）
  5. 全部通过后，长按正面右下角 START 满 1 秒，松手即自动激活并重启进入零序主固件。
  6. 每次 USB 插拔、烧录、按键与测试结果均按天持久保存在 Logs/，整机 JSON/CSV 报告保存在 Reports/，
     可直接点击界面右上角「日志目录」「报告目录」查看。
"""
    dest.write_text("\ufeff" + text, encoding="utf-8")


def main() -> None:
    parser = argparse.ArgumentParser(description="Build macOS Universal .app and Windows x64 .exe factory tools")
    parser.add_argument("--package", type=Path, default=DEFAULT_PACKAGE)
    parser.add_argument("--out", type=Path, default=ROOT / "release")
    args = parser.parse_args()

    if not args.package.exists():
        raise SystemExit(f"Factory package not found: {args.package} (run tools/build-package.py first)")

    with ZipFile(args.package, "r") as zf:
        manifest = json.loads(zf.read("manifest.json").decode("utf-8"))
    fw_ver = manifest["firmware"]
    launcher_ver = manifest["launcher_release"]["version"]
    product_ver = manifest["product_release"]["version"]

    # 1. Run Go unit tests first.
    print("[1/5] Running Go unit tests…")
    run_go({"CGO_ENABLED": "0"}, ["test", "-v", "./..."])

    # 2. Prepare verified esptool v5.4.0 binaries + stage embedded assets for Windows build.
    print("[2/5] Preparing verified esptool v5.4.0 binaries…")
    archives = ensure_esptool_archives()
    if STAGED.exists():
        shutil.rmtree(STAGED)
    esptools = extract_esptool_binaries(archives, STAGED)
    shutil.copy2(args.package, STAGED / "factory-package-nullperator.zip")

    try:
        # 3. Build macOS Universal .app (Apple Silicon arm64 + Intel amd64)
        print("[3/5] Building macOS Universal .app (arm64 + amd64)…")
        mac_root = args.out / "macos"
        app_dir = mac_root / "NullPeratorFactoryTool.app"
        if app_dir.exists():
            shutil.rmtree(app_dir)
        macos_bin_dir = app_dir / "Contents/MacOS"
        macos_res_dir = app_dir / "Contents/Resources"
        macos_bin_dir.mkdir(parents=True, exist_ok=True)
        macos_res_dir.mkdir(parents=True, exist_ok=True)

        with tempfile.TemporaryDirectory() as tmp:
            arm_bin = Path(tmp) / "station-arm64"
            amd_bin = Path(tmp) / "station-amd64"
            run_go({"CGO_ENABLED": "0", "GOOS": "darwin", "GOARCH": "arm64"},
                   ["build", "-trimpath", "-ldflags", "-s -w", "-o", str(arm_bin), "./cmd/nullperator-station"])
            run_go({"CGO_ENABLED": "0", "GOOS": "darwin", "GOARCH": "amd64"},
                   ["build", "-trimpath", "-ldflags", "-s -w", "-o", str(amd_bin), "./cmd/nullperator-station"])

            uni_bin = macos_bin_dir / "NullPeratorFactoryTool"
            subprocess.run(["lipo", "-create", str(arm_bin), str(amd_bin), "-output", str(uni_bin)], check=True)
            uni_bin.chmod(0o755)

        shutil.copy2(args.package, macos_res_dir / "factory-package-nullperator.zip")
        shutil.copy2(esptools["darwin_arm64"], macos_res_dir / "esptool-arm64")
        shutil.copy2(esptools["darwin_amd64"], macos_res_dir / "esptool-amd64")
        (macos_res_dir / "esptool-arm64").chmod(0o755)
        (macos_res_dir / "esptool-amd64").chmod(0o755)

        has_icon = generate_macos_icns(macos_res_dir / "AppIcon.icns")
        icon_xml = "  <key>CFBundleIconFile</key>\n  <string>AppIcon</string>\n" if has_icon else ""
        info_plist = f"""<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>
  <string>NullPerator 工厂工具</string>
  <key>CFBundleDisplayName</key>
  <string>NullPerator 工厂工具</string>
  <key>CFBundleIdentifier</key>
  <string>io.203.nullperator.factory-tool</string>
  <key>CFBundleVersion</key>
  <string>{fw_ver}</string>
  <key>CFBundleShortVersionString</key>
  <string>{fw_ver}</string>
  <key>CFBundleExecutable</key>
  <string>NullPeratorFactoryTool</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>LSMinimumSystemVersion</key>
  <string>12.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
{icon_xml}</dict>
</plist>
"""
        (app_dir / "Contents/Info.plist").write_text(info_plist, encoding="utf-8")
        write_usage_readme(mac_root / "README-zh.txt", fw_ver, launcher_ver, product_ver, "macOS 通用版 (Apple Silicon + Intel)")

        if shutil.which("codesign"):
            subprocess.run(["codesign", "--force", "--deep", "--sign", "-", str(app_dir)], check=True)

        # Live self-test on macOS .app binary!
        self_test_out = mac_root / "macos-self-test.json"
        subprocess.run([str(app_dir / "Contents/MacOS/NullPeratorFactoryTool"), "--self-test", str(self_test_out)], check=True)

        mac_zip = args.out / f"NullPeratorFactoryTool-v{fw_ver}-macos-universal.zip"
        if mac_zip.exists():
            mac_zip.unlink()
        subprocess.run(["ditto", "-c", "-k", "--sequesterRsrc", "--keepParent", str(app_dir), str(mac_zip)], check=True)

        # 4. Build Windows 64-bit standalone single-file .exe (embeds esptool.exe + factory-package-nullperator.zip!)
        print("[4/5] Building Windows x64 standalone single-file .exe…")
        win_root = args.out / "windows"
        win_root.mkdir(parents=True, exist_ok=True)
        win_exe = win_root / f"NullPeratorFactoryTool-v{fw_ver}-win-x64.exe"
        run_go(
            {"CGO_ENABLED": "0", "GOOS": "windows", "GOARCH": "amd64"},
            [
                "build",
                "-tags", "embedded_bundle",
                "-trimpath",
                "-ldflags", "-H=windowsgui -s -w",
                "-o", str(win_exe),
                "./cmd/nullperator-station",
            ],
        )
        verify_windows_pe_gui(win_exe)
        write_usage_readme(win_root / "README-zh.txt", fw_ver, launcher_ver, product_ver, "Windows 64 位单文件免安装版")

        win_zip = args.out / f"NullPeratorFactoryTool-v{fw_ver}-windows-x64.zip"
        with ZipFile(win_zip, "w", ZIP_DEFLATED) as zf:
            zf.write(win_exe, win_exe.name)
            zf.write(win_root / "README-zh.txt", "README-zh.txt")

        # 5. Print summary with sizes and SHA-256 hashes.
        print("[5/5] Release build complete!")
        for label, p in [
            ("macOS .app", app_dir),
            ("macOS ZIP ", mac_zip),
            ("Win .exe  ", win_exe),
            ("Win ZIP   ", win_zip),
        ]:
            if p.is_file():
                mb = p.stat().st_size / (1024 * 1024)
                print(f"  {label}: {p} ({mb:.1f} MiB, sha256={sha256_file(p)[:16]}...)")
            else:
                print(f"  {label}: {p}")
    finally:
        if STAGED.exists():
            shutil.rmtree(STAGED)


if __name__ == "__main__":
    main()
