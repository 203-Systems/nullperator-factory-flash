#!/usr/bin/env python3
"""Build NullPerator product firmware in a clean staging tree with V4 pin patch."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_IDF = Path.home() / "esp/esp-idf-v5.3.5"
DEFAULT_SRC = ROOT.parent / "NullPerator"


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, default=DEFAULT_SRC, help="Path to 203-Systems/NullPerator checkout")
    parser.add_argument("--idf", type=Path, default=DEFAULT_IDF, help="Path to ESP-IDF 5.3.x")
    parser.add_argument("--stage", type=Path, default=ROOT / "out/nullperator-stage")
    parser.add_argument("--out", type=Path, default=ROOT / "out/nullperator-app")
    parser.add_argument("--no-v4-patch", action="store_true", help="Skip V4 LCD_RST=GPIO0 / PHONE_DET=GPIO9 patch")
    parser.add_argument("--clean", action="store_true")
    args = parser.parse_args()

    src = args.source.resolve()
    idf = args.idf.resolve()
    stage = args.stage.resolve()
    out = args.out.resolve()

    if not (src / "sources/CMakeLists.txt").exists():
        parser.error(f"Invalid NullPerator repo: {src}")
    if not (idf / "export.sh").exists():
        parser.error(f"ESP-IDF export.sh not found under {idf}")

    rev = subprocess.check_output(["git", "-C", str(src), "rev-parse", "--short=8", "HEAD"], text=True).strip()

    if args.clean and stage.exists():
        shutil.rmtree(stage)

    if not (stage / "sources/CMakeLists.txt").exists():
        stage.mkdir(parents=True, exist_ok=True)
        print(f"Staging NullPerator @ {rev} into {stage} ...")
        # Export committed tree + preserve managed_components cleanly without mutating upstream checkout.
        archive = subprocess.Popen(["git", "-C", str(src), "archive", "HEAD"], stdout=subprocess.PIPE)
        subprocess.run(["tar", "-x", "-C", str(stage)], stdin=archive.stdout, check=True)
        if archive.wait() != 0:
            sys.exit("git archive failed")
        etl_src = src / "sources/Externals/etl"
        if not (etl_src / "version.txt").exists():
            sys.exit(f"Missing submodule {etl_src}. Run: git -C {src} submodule update --init --recursive")
        etl_dst = stage / "sources/Externals/etl"
        if etl_dst.exists():
            shutil.rmtree(etl_dst)
        shutil.copytree(etl_src, etl_dst, ignore=shutil.ignore_patterns(".git"))
        if not args.no_v4_patch:
            patch = ROOT / "patches/nullperator-v4-pins.patch"
            print(f"Applying V4 pin patch: {patch.name}")
            subprocess.run(["patch", "-p1", "-i", str(patch)], cwd=str(stage), check=True)

    cmd = (
        f'set -e; export IDF_PATH="{idf}"; export IDF_COMPONENT_MANAGER=0; '
        f'source "$IDF_PATH/export.sh" > /dev/null; '
        f'idf.py --project-dir sources -B sources/build/node -DNode=true build'
    )
    subprocess.run(["bash", "-c", cmd], cwd=str(stage), check=True)

    built_bin = stage / "sources/build/node/picoTracker.bin"
    if not built_bin.exists():
        sys.exit(f"Expected output missing: {built_bin}")

    data = built_bin.read_bytes()
    if len(data) < 288 or data[0] != 0xE9 or data[32:36] != bytes.fromhex("3254cdab"):
        sys.exit("Built NullPerator image has invalid ESP32-S3 header")
    app_version = data[48:80].split(b"\x00")[0].decode("utf-8", errors="replace") or f"0.2.0-{rev}"
    project_name = data[80:112].split(b"\x00")[0].decode("utf-8", errors="replace")

    out.mkdir(parents=True, exist_ok=True)
    target_bin = out / "picoTracker.bin"
    shutil.copy2(built_bin, target_bin)
    meta = {
        "name": "NullPerator",
        "project_name": project_name,
        "version": app_version,
        "git_rev": rev,
        "v4_pins_patched": not args.no_v4_patch,
        "size": len(data),
        "sha256": hashlib.sha256(data).hexdigest(),
    }
    (out / "metadata.json").write_text(json.dumps(meta, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"Built NullPerator app: {target_bin} ({len(data)} bytes, version={app_version}, sha256={meta['sha256'][:12]})")


if __name__ == "__main__":
    main()
