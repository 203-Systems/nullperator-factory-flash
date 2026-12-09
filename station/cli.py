#!/usr/bin/env python3
"""Cross-platform terminal auto-USB factory flash & test station."""
import argparse
from pathlib import Path
import signal
import sys
import time

from .core import BUTTON_NAMES, ReportWriter
from .event_log import StationEventLog
from .flasher import GuardedFlasher
from .package import FactoryPackage
from .worker import BatchController, SlotView

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_PACKAGE = ROOT / "release/packages/factory-package-nullperator.zip"


def format_buttons(down_mask: int, done_mask: int) -> str:
    parts = []
    for idx, name in enumerate(BUTTON_NAMES):
        bit = 1 << idx
        tag = name.upper()
        if down_mask & bit:
            parts.append(f"[{tag}*]")
        elif done_mask & bit:
            parts.append(f"[{tag}✓]")
        else:
            parts.append(f" {tag} ")
    return " ".join(parts)


def render_slot(v: SlotView) -> str:
    prog = f" ({v.progress_pct}%)" if v.progress_pct >= 0 and v.phase == "flashing" else ""
    line1 = f"#{v.number:02d} MAC={v.mac} PORT={v.port or '-'} [{v.phase.upper()}{prog}] {v.message}"
    if v.phase in ("testing", "activating", "confirming_product", "done"):
        btns = format_buttons(v.buttons_down_mask, v.buttons_done_mask)
        line2 = (
            f"     按键({v.button_count}/9 {v.buttons_result or '待测'}): {btns}\n"
            f"     麦({v.mic_clicks}/3 RMS={v.mic_live_rms} {v.mic_result or '..'}) | "
            f"MIDI({v.midi_result or '..'}) | 电池({v.battery_voltage:.2f}V {v.battery_charge} {v.battery_result or '..'}) | "
            f"IMU({v.imu_accel_g:.2f}g {v.imu_result or '..'}) | WiFi({v.wifi_rssi}dB/{v.wifi_ap_count}AP {v.wifi_result or '..'}) | "
            f"音频({v.audio_route}:{v.audio_channel.strip() or '-'})"
        )
        if v.hold_percent > 0:
            line2 += f" | 长按 {v.hold_key.upper()}: {v.hold_percent}%"
        if v.report_path:
            line2 += f"\n     报告: {v.report_path}"
        return f"{line1}\n{line2}"
    return line1


def main() -> None:
    parser = argparse.ArgumentParser(description="NullPerator 自动接入 USB 工厂烧录与测试工位")
    parser.add_argument("--package", type=Path, default=DEFAULT_PACKAGE, help="出厂镜像包 ZIP 路径")
    parser.add_argument("--mode", choices=("auto", "reflash", "connect"), default="auto", help="auto=校验后按需烧录，reflash=强制全量重刷，connect=直连已运行的工测")
    parser.add_argument("--baud", type=int, default=921600, help="esptool 烧录波特率")
    parser.add_argument("--reports", type=Path, default=None, help="报告输出目录")
    parser.add_argument("--logs", type=Path, default=None, help="操作日志目录（默认 logs/）")
    parser.add_argument("--once", action="store_true", help="处理完第一台设备（进入 done 或 error）后自动退出")
    args = parser.parse_args()

    package = FactoryPackage.load(args.package)
    flasher = GuardedFlasher(baud=args.baud)
    reports = ReportWriter(args.reports)
    event_log = StationEventLog(args.logs)

    last_rendered = ""

    def print_views(views: list[SlotView]) -> None:
        nonlocal last_rendered
        text = "\n".join(render_slot(v) for v in views)
        if text != last_rendered:
            last_rendered = text
            print("\n" + "=" * 78)
            print(
                f"NullPerator 产线工位 | 模式: {'强制重刷' if args.mode == 'reflash' else '自动初装+测试'} | "
                f"工测 v{package.firmware_version} | Launcher {package.launcher_release['version']} | "
                f"零序 {package.product_release['version']} | 日志: {event_log.today_log_path()}"
            )
            print("=" * 78)
            print(text if text else "等待接入零序 USB 设备（插上即自动烧录，Ctrl+C 退出）…")
            sys.stdout.flush()

    controller = BatchController(
        package=package,
        flasher=flasher,
        reports=reports,
        on_update=print_views,
        event_log=event_log,
    )

    stopping = False

    def handle_sigint(_sig, _frame) -> None:
        nonlocal stopping
        stopping = True

    signal.signal(signal.SIGINT, handle_sigint)
    signal.signal(signal.SIGTERM, handle_sigint)

    print_views([])
    controller.start_batch(mode=args.mode)
    try:
        while not stopping:
            views = controller.views()
            if args.once and views and all(v.phase in ("done", "error") for v in views):
                print_views(views)
                break
            time.sleep(0.2)
    finally:
        controller.shutdown()
        package.close()


if __name__ == "__main__":
    main()
