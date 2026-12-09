#!/usr/bin/env python3
"""Build the NullPerator factory test firmware offline using ESP-IDF 5.3.x."""
import argparse
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_IDF = Path.home() / "esp/esp-idf-v5.3.5"


def run_idf(idf_path: Path, args: list[str], cwd: Path) -> None:
    cmd = (
        f'set -e; export IDF_PATH="{idf_path}"; export IDF_COMPONENT_MANAGER=0; '
        f'source "$IDF_PATH/export.sh" > /dev/null; '
        + " ".join(args)
    )
    subprocess.run(["bash", "-c", cmd], cwd=str(cwd), check=True)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--idf", type=Path, default=DEFAULT_IDF)
    parser.add_argument("--build-dir", type=Path, default=ROOT / "out/firmware")
    parser.add_argument("--clean", action="store_true")
    args = parser.parse_args()

    idf = args.idf.resolve()
    if not (idf / "export.sh").exists():
        parser.error(f"ESP-IDF export.sh not found under {idf}")

    firmware_dir = ROOT / "firmware"
    build_dir = args.build_dir.resolve()
    if args.clean and build_dir.exists():
        import shutil
        shutil.rmtree(build_dir)

    if not (build_dir / "build.ninja").exists():
        run_idf(idf, ["idf.py", "-B", f'"{build_dir}"', "set-target", "esp32s3"], firmware_dir)
    run_idf(idf, ["idf.py", "-B", f'"{build_dir}"', "build"], firmware_dir)

    binary = build_dir / "nullperator_factory_test.bin"
    if not binary.exists():
        sys.exit(f"Build succeeded but {binary} is missing")
    print(f"Built factory firmware: {binary} ({binary.stat().st_size} bytes)")


if __name__ == "__main__":
    main()
