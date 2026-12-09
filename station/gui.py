#!/usr/bin/env python3
"""Cross-platform Tkinter desktop UI for NullPerator auto-USB batch flashing & testing."""
import argparse
from pathlib import Path
import queue
import tkinter as tk
from tkinter import filedialog, messagebox, ttk

from .core import BUTTON_NAMES, ReportWriter
from .flasher import GuardedFlasher
from .package import FactoryPackage
from .worker import BatchController, SlotView

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_PACKAGE = ROOT / "release/packages/factory-package-nullperator.zip"


class StationApp(tk.Tk):
    def __init__(self, package_path: Path, reports_dir: Path | None = None):
        super().__init__()
        self.title("NullPerator 零序产线自动烧录工位")
        self.geometry("980x600")
        self.minsize(820, 520)

        self.package_path = package_path
        self.reports_dir = reports_dir
        self.package: FactoryPackage | None = None
        self.controller: BatchController | None = None
        self._queue: queue.Queue[list[SlotView]] = queue.Queue()
        self._views: list[SlotView] = []

        self.mode_var = tk.StringVar(value="auto")
        self.status_var = tk.StringVar(value="准备就绪：点击「开始自动接入」后插入零序 USB 即可自动烧录。")
        self.pkg_var = tk.StringVar(value=str(package_path))

        self._build_ui()
        self._load_package(package_path)
        self.protocol("WM_DELETE_WINDOW", self._on_close)
        self.after(100, self._drain_updates)

    def _build_ui(self) -> None:
        top = ttk.Frame(self, padding=10)
        top.pack(fill=tk.X)

        ttk.Label(top, text="出厂包:").pack(side=tk.LEFT)
        ttk.Entry(top, textvariable=self.pkg_var, width=56).pack(side=tk.LEFT, padx=6, fill=tk.X, expand=True)
        ttk.Button(top, text="选择…", command=self._choose_package).pack(side=tk.LEFT)

        ctrl = ttk.Frame(self, padding=(10, 0, 10, 8))
        ctrl.pack(fill=tk.X)
        ttk.Radiobutton(ctrl, text="初装 + 测试（自动跳过已匹配）", variable=self.mode_var, value="auto").pack(side=tk.LEFT, padx=(0, 12))
        ttk.Radiobutton(ctrl, text="强制重刷全包", variable=self.mode_var, value="reflash").pack(side=tk.LEFT, padx=(0, 18))

        self.start_btn = ttk.Button(ctrl, text="开始自动接入", command=self._toggle_batch)
        self.start_btn.pack(side=tk.LEFT, padx=(0, 8))
        ttk.Button(ctrl, text="重试选中设备", command=self._retry_selected).pack(side=tk.LEFT, padx=(0, 8))
        ttk.Label(ctrl, text="测试完成：长按零序右下角 FUNC 或 START 满 1 秒").pack(side=tk.RIGHT)

        cols = ("slot", "mac", "port", "phase", "buttons", "mic", "overall", "message")
        self.tree = ttk.Treeview(self, columns=cols, show="headings", height=12)
        headings = {
            "slot": ("槽位", 52),
            "mac": ("设备 MAC", 118),
            "port": ("串口", 140),
            "phase": ("阶段", 110),
            "buttons": ("按键", 78),
            "mic": ("麦克风", 110),
            "overall": ("结果", 90),
            "message": ("状态说明", 260),
        }
        for key, (label, width) in headings.items():
            self.tree.heading(key, text=label)
            self.tree.column(key, width=width, anchor=tk.W)
        self.tree.pack(fill=tk.BOTH, expand=True, padx=10, pady=4)
        self.tree.bind("<<TreeviewSelect>>", lambda _e: self._refresh_detail())

        detail = ttk.LabelFrame(self, text="实时按键与麦克风遥测", padding=10)
        detail.pack(fill=tk.X, padx=10, pady=(4, 8))

        self.btn_labels: list[tk.Label] = []
        btn_row = ttk.Frame(detail)
        btn_row.pack(fill=tk.X, pady=(0, 6))
        for name in BUTTON_NAMES:
            lbl = tk.Label(btn_row, text=name.upper(), width=7, relief=tk.GROOVE, bg="#2b3342", fg="white", pady=4)
            lbl.pack(side=tk.LEFT, padx=3)
            self.btn_labels.append(lbl)

        self.detail_var = tk.StringVar(value="选中一台设备查看实时 9 键覆盖、麦克风 RMS/按键声与长按进度。")
        ttk.Label(detail, textvariable=self.detail_var).pack(anchor=tk.W)

        bar = ttk.Label(self, textvariable=self.status_var, relief=tk.SUNKEN, anchor=tk.W, padding=(10, 4))
        bar.pack(fill=tk.X, side=tk.BOTTOM)

    def _load_package(self, path: Path) -> None:
        try:
            if self.controller:
                self.controller.shutdown()
            if self.package:
                self.package.close()
            self.package = FactoryPackage.load(path)
            self.controller = BatchController(
                package=self.package,
                flasher=GuardedFlasher(),
                reports=ReportWriter(self.reports_dir),
                on_update=lambda views: self._queue.put(views),
            )
            self.status_var.set(
                f"已加载出厂包：工测 v{self.package.firmware_version} · "
                f"Launcher {self.package.launcher_release['version']} · "
                f"零序 {self.package.product_release['version']}"
            )
        except Exception as exc:
            self.status_var.set(f"加载出厂包失败：{exc}")

    def _choose_package(self) -> None:
        chosen = filedialog.askopenfilename(
            title="选择 NullPerator 出厂镜像包",
            filetypes=[("Factory Package ZIP", "*.zip"), ("All files", "*.*")],
        )
        if chosen:
            self.pkg_var.set(chosen)
            self._load_package(Path(chosen))

    def _toggle_batch(self) -> None:
        if not self.controller:
            messagebox.showerror("未加载出厂包", "请先选择有效的 factory-package-nullperator.zip。")
            return
        if self.controller.roster.accepting:
            self.controller.stop_accepting()
            self.start_btn.configure(text="开始自动接入")
            self.status_var.set("已停止新设备接入，已分配设备将继续完成当前流程。")
        else:
            force = self.mode_var.get() == "reflash"
            self.controller.start_batch(force_reflash=force)
            self.start_btn.configure(text="停止接入")
            self.status_var.set("正在监听 USB：直接插入零序即自动烧录并进入工测…")

    def _retry_selected(self) -> None:
        if not self.controller:
            return
        sel = self.tree.selection()
        if not sel:
            return
        mac = sel[0]
        self.controller.retry_device(mac)
        self.status_var.set(f"已允许设备 {mac} 重新接入并执行。")

    def _drain_updates(self) -> None:
        latest = None
        while True:
            try:
                latest = self._queue.get_nowait()
            except queue.Empty:
                break
        if latest is not None:
            self._views = latest
            self._refresh_table()
            self._refresh_detail()
        self.after(120, self._drain_updates)

    def _refresh_table(self) -> None:
        seen = set()
        for v in self._views:
            seen.add(v.mac)
            phase_txt = f"{v.phase} ({v.progress_pct}%)" if v.phase == "flashing" and v.progress_pct >= 0 else v.phase
            btn_txt = f"{v.button_count}/9 {v.buttons_result}".strip()
            mic_txt = f"{v.mic_clicks}/3 R:{v.mic_live_rms} {v.mic_result}".strip()
            values = (f"#{v.number:02d}", v.mac, v.port or "-", phase_txt, btn_txt, mic_txt, v.overall or "-", v.message)
            if self.tree.exists(v.mac):
                self.tree.item(v.mac, values=values)
            else:
                self.tree.insert("", tk.END, iid=v.mac, values=values)
        for iid in list(self.tree.get_children()):
            if iid not in seen:
                self.tree.delete(iid)

    def _refresh_detail(self) -> None:
        sel = self.tree.selection()
        target = None
        if sel:
            target = next((v for v in self._views if v.mac == sel[0]), None)
        elif self._views:
            target = self._views[-1]
        if not target:
            return
        for idx, lbl in enumerate(self.btn_labels):
            bit = 1 << idx
            if target.buttons_down_mask & bit:
                lbl.configure(bg="#22d3ee", fg="black")
            elif target.buttons_done_mask & bit:
                lbl.configure(bg="#16a34a", fg="white")
            else:
                lbl.configure(bg="#2b3342", fg="white")
        extra = f" | 长按 {target.hold_key.upper()} {target.hold_percent}%" if target.hold_percent > 0 else ""
        self.detail_var.set(
            f"设备 {target.mac} | 按键 {target.button_count}/9 ({target.buttons_result or '待测'}) | "
            f"麦克风 {target.mic_clicks}/3 尝试 {target.mic_attempts} 实时RMS={target.mic_live_rms} 峰值RMS={target.mic_peak_rms} ({target.mic_result or '待测'}){extra}"
        )

    def _on_close(self) -> None:
        if self.controller:
            self.controller.shutdown()
        if self.package:
            self.package.close()
        self.destroy()


def main() -> None:
    parser = argparse.ArgumentParser(description="NullPerator 产线自动烧录桌面工具")
    parser.add_argument("--package", type=Path, default=DEFAULT_PACKAGE)
    parser.add_argument("--reports", type=Path, default=None)
    args = parser.parse_args()
    app = StationApp(args.package, args.reports)
    app.mainloop()


if __name__ == "__main__":
    main()
