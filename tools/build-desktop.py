#!/usr/bin/env python3
"""Build standalone macOS Universal native WKWebView (.app, minos 10.15) and Windows 64-bit (.exe) NullPerator Factory Tools."""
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
DARWIN_HOST_SRC = DESKTOP / "helpers/desktop_window_darwin.m"

APP_VERSION = "1.3.0"
ESPTOOL_VERSION = "v5.4.0"
ESPTOOL_SHA256 = {
    "esptool-v5.4.0-macos-arm64.tar.gz": "ba332671130939e2e6db90c2784488f7e62a1459b0fe3c5ec66e9a366821de7a",
    "esptool-v5.4.0-macos-amd64.tar.gz": "910bb64fe39a84c792752701293c8aa294faeef229fe8705ecd6955b01db3778",
    "esptool-v5.4.0-windows-amd64.zip": "b7f6b9dd301a210b31f4829118c909c84aae23107f9ca1fdc14ccf4d7384be2e",
}


def resolve_go_bin() -> str:
    env_go = os.environ.get("GO_BIN")
    if env_go and Path(env_go).is_file():
        return env_go
    go120 = Path.home() / "sdk/go1.20.14/bin/go"
    if go120.is_file():
        return str(go120)
    return shutil.which("go") or "go"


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


def build_macos_native_host(dest_bin: Path) -> None:
    with tempfile.TemporaryDirectory() as tmp:
        tmp_dir = Path(tmp)
        arm_bin = tmp_dir / "host-arm64"
        x64_bin = tmp_dir / "host-x86_64"
        common_flags = [
            "-fobjc-arc", "-O2",
            "-framework", "Cocoa",
            "-framework", "WebKit",
            '-DAPP_TITLE="203 / NULLPERATOR"',
            '-DCORE_BIN="NullPeratorFactoryTool-core"',
            '-DSPLASH_SUBTITLE="INITIALIZING NULLPERATOR FACTORY TOOL…"',
            str(DARWIN_HOST_SRC),
        ]
        subprocess.run(
            ["clang", "-arch", "arm64", "-mmacosx-version-min=11.0", *common_flags, "-o", str(arm_bin)],
            check=True,
        )
        subprocess.run(
            ["clang", "-arch", "x86_64", "-mmacosx-version-min=10.15", *common_flags, "-o", str(x64_bin)],
            check=True,
        )
        subprocess.run(["lipo", "-create", str(arm_bin), str(x64_bin), "-output", str(dest_bin)], check=True)
    dest_bin.chmod(0o755)


def generate_macos_icns(dest_icns: Path) -> bool:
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
            d.rounded_rectangle([pad, pad, size - pad, size - pad], radius=r, fill=(14, 14, 16, 255), outline=(224, 72, 8, 255), width=max(2, size // 36))
            sx0, sy0, sx1, sy1 = int(size * 0.19), int(size * 0.16), int(size * 0.81), int(size * 0.54)
            d.rounded_rectangle([sx0, sy0, sx1, sy1], radius=max(3, size // 28), fill=(24, 24, 28, 255), outline=(140, 140, 146, 255), width=max(1, size // 96))
            d.rounded_rectangle([sx0 + max(6, size // 24), sy0 + max(6, size // 24), sx1 - max(6, size // 24), sy1 - max(6, size // 24)], radius=max(2, size // 42), fill=(224, 72, 8, 255))
            cr = max(2, int(size * 0.055))
            cx, cy = int(size * 0.31), int(size * 0.72)
            step = int(size * 0.095)
            for ox, oy in [(0, -step), (0, step), (-step, 0), (step, 0)]:
                d.ellipse([cx + ox - cr, cy + oy - cr, cx + ox + cr, cy + oy + cr], fill=(240, 240, 236, 255))
            for ox, oy, col in [(0.62, 0.71, (240, 240, 236, 255)), (0.74, 0.64, (240, 240, 236, 255)), (0.61, 0.82, (148, 148, 152, 255)), (0.74, 0.82, (224, 72, 8, 255))]:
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


def run_go(go_bin: str, env_extra: dict[str, str], args: list[str]) -> None:
    env = os.environ.copy()
    env.update(env_extra)
    subprocess.run([go_bin] + args, cwd=str(DESKTOP), env=env, check=True)


def write_usage_readme(dest: Path, firmware_ver: str, launcher_ver: str, product_ver: str, platform_label: str) -> None:
    text = f"""NullPerator（零序）工厂自动烧录与单屏测试工具 v{APP_VERSION} — {platform_label}
====================================================================
内置固件版本：
  - 工测固件：NullPeratorFactoryTest v{firmware_ver}
  - 启动器：  203 Launcher {launcher_ver}
  - 主固件：  NullPerator {product_ver}
  - 烧录器：  官方独立版 esptool {ESPTOOL_VERSION}（无需 Python / 零依赖）
  - 线上更新：https://factory.203.io/nullperator/release.json（RSA-3072 签名校验）

使用步骤：
  1. 双击运行本程序（macOS 原生独立窗口，兼容 Intel 10.15.8+ 与 Apple Silicon；Windows 自动以独立应用窗口打开）。
  2. 插入任意数量零序主板（USB Hub 多台并行），页面按实际接入台数动态生成缩小版裸板格子，实时显示烧录进度与 10 项工测状态。
  3. 点击「停止接入」会立即释放所有非烧录中的设备，无需拔掉 USB，切换「智能自动 / 强制重刷 / 仅联机」后点击「开始接入」即可重新开始。
  4. 点击任意设备格子可在侧边抽屉查看放大裸板、详细硬件遥测、实时日志及单台强制重刷。
  5. 点击右上角「线上更新」可一键验签并热更新固件包或下载桌面新版本。
"""
    dest.write_text("\ufeff" + text, encoding="utf-8")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--package", type=Path, default=DEFAULT_PACKAGE)
    parser.add_argument("--out", type=Path, default=ROOT / "release")
    args = parser.parse_args()

    if not args.package.exists():
        raise SystemExit(f"Factory package not found: {args.package} (run tools/build-package.py first)")
    if not DARWIN_HOST_SRC.is_file():
        raise SystemExit(f"Missing macOS native window host source: {DARWIN_HOST_SRC}")

    go_bin = resolve_go_bin()
    print(f"Using Go toolchain: {go_bin}")

    with ZipFile(args.package, "r") as zf:
        manifest = json.loads(zf.read("manifest.json").decode("utf-8"))
    fw_ver = manifest["firmware"]
    launcher_ver = manifest["launcher_release"]["version"]
    product_ver = manifest["product_release"]["version"]

    print("[1/5] Running Go unit tests…")
    run_go(go_bin, {"CGO_ENABLED": "0"}, ["test", "-count=1", "./..."])

    print("[2/5] Preparing verified esptool v5.4.0 binaries…")
    archives = ensure_esptool_archives()
    if STAGED.exists():
        shutil.rmtree(STAGED)
    esptools = extract_esptool_binaries(archives, STAGED)
    shutil.copy2(args.package, STAGED / "factory-package-nullperator.zip")

    try:
        print("[3/5] Building macOS Universal native WKWebView .app (minos 10.15, arm64 + amd64)…")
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
            run_go(
                go_bin,
                {"CGO_ENABLED": "0", "GOOS": "darwin", "GOARCH": "arm64"},
                ["build", "-trimpath", "-ldflags", f"-s -w -X main.appVersion={APP_VERSION}", "-o", str(arm_bin), "./cmd/nullperator-station"],
            )
            run_go(
                go_bin,
                {"CGO_ENABLED": "0", "GOOS": "darwin", "GOARCH": "amd64"},
                ["build", "-trimpath", "-ldflags", f"-s -w -X main.appVersion={APP_VERSION}", "-o", str(amd_bin), "./cmd/nullperator-station"],
            )
            core_bin = macos_bin_dir / "NullPeratorFactoryTool-core"
            subprocess.run(["lipo", "-create", str(arm_bin), str(amd_bin), "-output", str(core_bin)], check=True)
            core_bin.chmod(0o755)

        build_macos_native_host(macos_bin_dir / "NullPeratorFactoryTool")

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
  <key>CFBundleName</key><string>NullPerator 工厂工具</string>
  <key>CFBundleDisplayName</key><string>NullPerator 工厂工具</string>
  <key>CFBundleIdentifier</key><string>io.203.nullperator.factory-tool</string>
  <key>CFBundleVersion</key><string>{APP_VERSION}</string>
  <key>CFBundleShortVersionString</key><string>{APP_VERSION}</string>
  <key>CFBundleExecutable</key><string>NullPeratorFactoryTool</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>LSMinimumSystemVersion</key><string>10.15</string>
  <key>NSHighResolutionCapable</key><true/>
{icon_xml}</dict>
</plist>
"""
        (app_dir / "Contents/Info.plist").write_text(info_plist, encoding="utf-8")
        write_usage_readme(mac_root / "README-zh.txt", fw_ver, launcher_ver, product_ver, "macOS Universal 原生独立窗口版 (10.15+)")

        if shutil.which("codesign"):
            subprocess.run(["codesign", "--force", "--deep", "--sign", "-", str(app_dir)], check=True)
            subprocess.run(["codesign", "--verify", "--deep", "--strict", str(app_dir)], check=True)

        self_test_out = mac_root / "macos-self-test.json"
        subprocess.run([str(app_dir / "Contents/MacOS/NullPeratorFactoryTool"), "--self-test", str(self_test_out)], check=True)

        mac_zip = args.out / f"NullPeratorFactoryTool-v{APP_VERSION}-macos-universal.zip"
        if mac_zip.exists():
            mac_zip.unlink()
        subprocess.run(["ditto", "-c", "-k", "--sequesterRsrc", "--keepParent", str(app_dir), str(mac_zip)], check=True)

        print("[4/5] Building Windows x64 standalone single-file .exe…")
        win_root = args.out / "windows"
        win_root.mkdir(parents=True, exist_ok=True)
        win_exe = win_root / f"NullPeratorFactoryTool-v{APP_VERSION}-win-x64.exe"
        run_go(
            go_bin,
            {"CGO_ENABLED": "0", "GOOS": "windows", "GOARCH": "amd64"},
            [
                "build",
                "-tags", "embedded_bundle",
                "-trimpath",
                "-ldflags", f"-H=windowsgui -s -w -X main.appVersion={APP_VERSION}",
                "-o", str(win_exe),
                "./cmd/nullperator-station",
            ],
        )
        verify_windows_pe_gui(win_exe)
        write_usage_readme(win_root / "README-zh.txt", fw_ver, launcher_ver, product_ver, "Windows 64 位独立窗口免安装版")

        win_zip = args.out / f"NullPeratorFactoryTool-v{APP_VERSION}-windows-x64.zip"
        with ZipFile(win_zip, "w", ZIP_DEFLATED) as zf:
            zf.write(win_exe, win_exe.name)
            zf.write(win_root / "README-zh.txt", "README-zh.txt")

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
