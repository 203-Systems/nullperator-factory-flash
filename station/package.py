"""Factory provisioning package loader and SHA-256 verifier."""
from dataclasses import dataclass
import hashlib
import json
from pathlib import Path
import shutil
import tempfile
from zipfile import ZipFile


@dataclass(frozen=True)
class FlashImage:
    offset: int
    filename: str
    path: Path
    size: int
    sha256: str


@dataclass
class FactoryPackage:
    source_path: Path
    extracted_root: Path
    temporary: bool
    manifest: dict
    images: list[FlashImage]

    @property
    def product(self) -> str:
        return self.manifest["product"]

    @property
    def protocol(self) -> str:
        return str(self.manifest["protocol"])

    @property
    def serial_prefix(self) -> str:
        return self.manifest.get("serial_prefix", "NPFT ")

    @property
    def board(self) -> str:
        return self.manifest["board"]

    @property
    def firmware_version(self) -> str:
        return self.manifest["firmware"]

    @property
    def flash_size(self) -> int:
        return int(self.manifest["flash_size"])

    @property
    def tests(self) -> list[str]:
        return list(self.manifest.get("tests", ["buttons", "microphone", "midi", "battery", "imu", "wifi"]))

    @property
    def finish_keys(self) -> list[str]:
        return list(self.manifest.get("finish_keys", ["func", "start"]))

    @property
    def product_release(self) -> dict:
        return dict(self.manifest["product_release"])

    @property
    def launcher_release(self) -> dict:
        return dict(self.manifest["launcher_release"])

    @property
    def launcher_version(self) -> str:
        return self.manifest["launcher_version"]

    @property
    def product_usb_vid(self) -> int:
        return int(self.product_release.get("usb_vid", 0x0203))

    @property
    def product_usb_pid(self) -> int:
        return int(self.product_release.get("usb_pid", 0x2040))

    def image_by_name(self, name: str) -> FlashImage:
        for img in self.images:
            if img.filename == name:
                return img
        raise KeyError(f"Missing image in package: {name}")

    def close(self) -> None:
        if self.temporary and self.extracted_root.exists():
            shutil.rmtree(self.extracted_root, ignore_errors=True)

    @classmethod
    def load(cls, path: Path) -> "FactoryPackage":
        path = Path(path).resolve()
        if not path.exists():
            raise FileNotFoundError(f"Factory package not found: {path}")

        temporary = False
        if path.is_file():
            root = Path(tempfile.mkdtemp(prefix="np_factory_pkg_"))
            temporary = True
            try:
                with ZipFile(path, "r") as zf:
                    for member in zf.infolist():
                        target = (root / member.filename).resolve()
                        if root.resolve() not in target.parents and target != root.resolve():
                            raise ValueError(f"Unsafe archive member: {member.filename}")
                        if member.is_dir():
                            target.mkdir(parents=True, exist_ok=True)
                        else:
                            target.parent.mkdir(parents=True, exist_ok=True)
                            target.write_bytes(zf.read(member))
            except Exception:
                shutil.rmtree(root, ignore_errors=True)
                raise
        else:
            root = path

        manifest_file = root / "manifest.json"
        if not manifest_file.exists():
            if temporary:
                shutil.rmtree(root, ignore_errors=True)
            raise ValueError("Package missing manifest.json")

        manifest = json.loads(manifest_file.read_text(encoding="utf-8"))
        if manifest.get("chip") != "esp32s3" or manifest.get("board") != "nullperator":
            if temporary:
                shutil.rmtree(root, ignore_errors=True)
            raise ValueError("Package is not built for NullPerator (esp32s3)")

        images: list[FlashImage] = []
        for entry in manifest["images"]:
            img_path = (root / entry["file"]).resolve()
            if not img_path.exists():
                if temporary:
                    shutil.rmtree(root, ignore_errors=True)
                raise ValueError(f"Package missing image file: {entry['file']}")
            data = img_path.read_bytes()
            actual_sha = hashlib.sha256(data).hexdigest()
            if actual_sha != entry["sha256"]:
                if temporary:
                    shutil.rmtree(root, ignore_errors=True)
                raise ValueError(f"SHA-256 mismatch for {entry['file']}")
            images.append(
                FlashImage(
                    offset=int(entry["offset"], 16) if isinstance(entry["offset"], str) else int(entry["offset"]),
                    filename=entry["file"],
                    path=img_path,
                    size=len(data),
                    sha256=actual_sha,
                )
            )
        return cls(
            source_path=path,
            extracted_root=root,
            temporary=temporary,
            manifest=manifest,
            images=images,
        )
