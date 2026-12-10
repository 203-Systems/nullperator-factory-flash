#!/usr/bin/env python3
"""Sign and publish standalone NullPerator Factory Tool firmware & desktop packages to https://factory.203.io/nullperator/."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_KEY = Path.home() / ".config/203-factory-release/signing.pem"
DEFAULT_DEST = os.environ.get("NULLPERATOR_RSYNC_DEST", "")
BASE_URL = "https://factory.203.io/nullperator/"
APP_VERSION = "1.3.0"


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def sign_payload_openssl(payload: bytes, key_path: Path) -> bytes:
    with tempfile.NamedTemporaryFile(delete=False) as tf:
        tf.write(payload)
        tmp_path = Path(tf.name)
    try:
        proc = subprocess.run(
            ["openssl", "dgst", "-sha256", "-sign", str(key_path), str(tmp_path)],
            capture_output=True,
            check=True,
        )
        return proc.stdout
    finally:
        tmp_path.unlink(missing_ok=True)


def stage_asset(src: Path, assets_dir: Path, ext: str) -> dict:
    digest = sha256_file(src)
    size = src.stat().st_size
    dst = assets_dir / f"{digest}{ext}"
    shutil.copy2(src, dst)
    os.chmod(dst, 0o644)
    return {"sha256": digest, "size": size}


def run_rsync(args: list[str], ssh_cmd: str | None) -> None:
    env = os.environ.copy()
    env["RSYNC_RSH"] = ssh_cmd or "ssh -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=3"
    subprocess.run(["rsync"] + args, cwd=str(ROOT), env=env, check=True)


def verify_https_bytes(url: str) -> bytes:
    req = urllib.request.Request(url, headers={"User-Agent": "NullPeratorPublisher/1.0", "Cache-Control": "no-cache"})
    with urllib.request.urlopen(req, timeout=60) as resp:
        if resp.status != 200:
            raise RuntimeError(f"HTTP {resp.status} for {url}")
        return resp.read()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--key", type=Path, default=Path(os.environ.get("FACTORY_SIGNING_KEY", str(DEFAULT_KEY))))
    parser.add_argument("--dest", default=DEFAULT_DEST)
    parser.add_argument("--ssh", default=None)
    parser.add_argument("--package", type=Path, default=ROOT / "release/packages/factory-package-nullperator.zip")
    parser.add_argument("--release-dir", type=Path, default=ROOT / "release")
    parser.add_argument("--output", type=Path, default=ROOT / "out/nullperator-feed")
    parser.add_argument("--pkg-rev", type=int, default=1)
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()

    if not args.key.is_file():
        raise SystemExit(f"Signing private key not found: {args.key}")
    if not args.package.is_file():
        raise SystemExit(f"Factory package not found: {args.package}")

    if args.output.exists():
        shutil.rmtree(args.output)
    assets_dir = args.output / "assets"
    assets_dir.mkdir(parents=True, exist_ok=True)
    os.chmod(args.output, 0o755)
    os.chmod(assets_dir, 0o755)

    fw_meta = stage_asset(args.package, assets_dir, ".zip")
    win_zip = args.release_dir / f"NullPeratorFactoryTool-v{APP_VERSION}-windows-x64.zip"
    mac_zip = args.release_dir / f"NullPeratorFactoryTool-v{APP_VERSION}-macos-universal.zip"

    desktop_entry: dict = {"version": APP_VERSION, "platforms": {}, "macos": {}}
    if win_zip.is_file():
        m = stage_asset(win_zip, assets_dir, ".zip")
        desktop_entry["sha256"] = m["sha256"]
        desktop_entry["size"] = m["size"]
        desktop_entry["platforms"]["windows-amd64"] = {**m, "version": APP_VERSION}
    if mac_zip.is_file():
        m = stage_asset(mac_zip, assets_dir, ".zip")
        desktop_entry["macos"]["universal"] = {**m, "version": APP_VERSION}
        desktop_entry["platforms"]["darwin-universal"] = {**m, "version": APP_VERSION}

    catalog = {
        "schema": 1,
        "board": "nullperator",
        "desktop": desktop_entry if desktop_entry["platforms"] else None,
        "firmware": {
            "package_revision": args.pkg_rev,
            "selected_package": True,
            "sha256": fw_meta["sha256"],
            "size": fw_meta["size"],
            "min_tool": APP_VERSION,
        },
    }
    payload_bytes = json.dumps(catalog, ensure_ascii=False, separators=(",", ":"), sort_keys=True).encode("utf-8")
    sig_bytes = sign_payload_openssl(payload_bytes, args.key)
    envelope = {
        "payload": base64.b64encode(payload_bytes).decode("ascii"),
        "signature": base64.b64encode(sig_bytes).decode("ascii"),
    }
    rel_file = args.output / "release.json"
    rel_file.write_text(json.dumps(envelope, indent=2) + "\n", encoding="utf-8")
    os.chmod(rel_file, 0o644)

    if args.dry_run:
        print(f"[DRY-RUN] Signed release.json & staged {len(list(assets_dir.iterdir()))} assets in {args.output}")
        return

    if not args.dest:
        raise SystemExit("Publish destination required: pass --dest or set NULLPERATOR_RSYNC_DEST")
    dest = args.dest.rstrip("/") + "/"
    print(f"[1/3] Uploading assets to {dest}…")
    run_rsync(["-rpt", "--progress", "--checksum", "--", str(assets_dir), dest], args.ssh)
    print(f"[2/3] Atomically publishing release.json to {dest}…")
    run_rsync(["-rpt", "--delay-updates", "--include=/release.json", "--exclude=*", "--", str(args.output) + "/", dest], args.ssh)
    print(f"[3/3] Verifying live {BASE_URL}release.json…")
    live = verify_https_bytes(BASE_URL + "release.json")
    if live != rel_file.read_bytes():
        raise SystemExit("Live release.json mismatch after publish!")
    print(f"SUCCESS: {BASE_URL}release.json is live and verified!")


if __name__ == "__main__":
    main()
