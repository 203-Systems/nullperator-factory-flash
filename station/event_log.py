"""Persistent, thread-safe operation & hardware event logger for the factory station."""
from collections import deque
from dataclasses import dataclass, field
from datetime import datetime
import json
from pathlib import Path
import threading
from typing import Any

from .core import BUTTON_NAMES, TEST_META

DEFAULT_LOG_DIR = Path(__file__).resolve().parents[1] / "logs"

BUTTON_ZH = {
    "up": "方向上(UP)",
    "down": "方向下(DN)",
    "left": "方向左(LT)",
    "right": "方向右(RT)",
    "b": "B键(右上偏左)",
    "a": "A键(右上角)",
    "select": "SELECT(正面左下)",
    "start": "START(正面右下)",
    "lb": "背面左键(LB)",
    "rb": "背面右键(RB)",
    "func": "FUNC(底边电源键)",
}


class StationEventLog:
    """Writes human-readable daily logs + JSONL history and serves live tail queries."""

    def __init__(self, directory: Path | None = None, max_memory: int = 500):
        self.directory = Path(directory) if directory else DEFAULT_LOG_DIR
        self.directory.mkdir(parents=True, exist_ok=True)
        self.jsonl_path = self.directory / "station-events.jsonl"
        self._lock = threading.Lock()
        self._recent: deque[dict[str, Any]] = deque(maxlen=max_memory)
        self._load_tail(max_memory)

    def _load_tail(self, limit: int) -> None:
        if not self.jsonl_path.exists():
            return
        try:
            with self.jsonl_path.open("r", encoding="utf-8", errors="replace") as fh:
                tail = deque(fh, maxlen=limit)
            for raw in tail:
                raw = raw.strip()
                if not raw:
                    continue
                try:
                    entry = json.loads(raw)
                    if isinstance(entry, dict):
                        self._recent.append(entry)
                except json.JSONDecodeError:
                    continue
        except OSError:
            pass

    def today_log_path(self, when: datetime | None = None) -> Path:
        dt = when or datetime.now()
        return self.directory / f"station-{dt.strftime('%Y%m%d')}.log"

    def record(
        self,
        category: str,
        message: str,
        mac: str = "",
        data: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        now = datetime.now()
        ts = now.strftime("%Y-%m-%d %H:%M:%S.%f")[:-3]
        cat = category.upper()
        entry: dict[str, Any] = {
            "ts": ts,
            "date": now.strftime("%Y-%m-%d"),
            "category": cat,
            "mac": mac,
            "message": message,
        }
        if data:
            entry["data"] = data

        mac_col = f"[{mac}]" if mac else "[------------]"
        line = f"{ts} [{cat:<9}] {mac_col} {message}\n"

        with self._lock:
            self._recent.append(entry)
            try:
                with self.today_log_path(now).open("a", encoding="utf-8") as fh:
                    fh.write(line)
                with self.jsonl_path.open("a", encoding="utf-8") as fh:
                    fh.write(json.dumps(entry, ensure_ascii=False) + "\n")
            except OSError:
                pass
        return entry

    def recent(self, limit: int = 120, mac: str | None = None) -> list[dict[str, Any]]:
        with self._lock:
            items = list(self._recent)
        if mac:
            items = [e for e in items if e.get("mac") == mac]
        if limit > 0:
            items = items[-limit:]
        return items


@dataclass
class DeviceTimelineTracker:
    """Diffs periodic device state snapshots and logs only meaningful operator/hardware events."""

    mac: str
    event_log: StationEventLog
    _prev_down: int = 0
    _prev_done: int = 0
    _prev_results: dict[str, str] = field(default_factory=dict)
    _prev_mic_clicks: int = 0
    _prev_audio_route: str = ""
    _prev_hold_key: str = ""
    _prev_hold_bucket: int = 0

    def observe_state(self, run: Any) -> None:
        # 1. Button press & release edges (exact physical key names!)
        down = int(run.buttons_down_mask)
        done = int(run.buttons_done_mask)
        pressed = down & ~self._prev_down
        released = self._prev_down & ~down
        newly_done = done & ~self._prev_done

        for idx, name in enumerate(BUTTON_NAMES):
            bit = 1 << idx
            label = BUTTON_ZH.get(name, name.upper())
            if pressed & bit:
                self.event_log.record(
                    "BUTTON",
                    f"按下 {label}",
                    mac=self.mac,
                    data={"button": name, "action": "down"},
                )
            if released & bit:
                suffix = f"（已通过，按键 {run.button_count}/{len(BUTTON_NAMES)}）" if (newly_done & bit) else ""
                self.event_log.record(
                    "BUTTON",
                    f"松开 {label}{suffix}",
                    mac=self.mac,
                    data={"button": name, "action": "up", "completed": bool(newly_done & bit)},
                )
        self._prev_down = down
        self._prev_done = done

        # 2. Microphone click counter progress
        mic = run.telemetry.get("microphone", {})
        clicks = int(mic.get("clicks", 0))
        if clicks > self._prev_mic_clicks:
            self.event_log.record(
                "MIC",
                f"麦克风识别到按键敲击声 {clicks}/3 (live_rms={mic.get('live_rms', 0)}, peak={mic.get('peak_rms', 0)})",
                mac=self.mac,
                data={"clicks": clicks, "live_rms": mic.get("live_rms", 0)},
            )
            self._prev_mic_clicks = clicks

        # 3. Audio output route switches (speaker <-> headphone)
        audio = run.telemetry.get("audio_output", {})
        route = str(audio.get("route", ""))
        if route and route != self._prev_audio_route:
            route_zh = {"speaker": "板载扬声器", "headphone": "3.5mm 耳机(L/R交替)", "off": "静音待机"}.get(route, route)
            self.event_log.record(
                "AUDIO",
                f"音频输出切换 -> {route_zh}",
                mac=self.mac,
                data={"route": route, "headphone": bool(audio.get("headphone_inserted", False))},
            )
            self._prev_audio_route = route

        # 4. Per-test result transitions (pending -> pass / fail)
        for tid, (zh_name, _) in TEST_META.items():
            cur = str(run.results.get(tid, ""))
            prev = self._prev_results.get(tid, "")
            if cur and cur != prev:
                detail = self._format_test_detail(tid, cur, run.telemetry)
                self.event_log.record(
                    "TEST",
                    f"{zh_name}({tid}) -> {cur.upper()}{detail}",
                    mac=self.mac,
                    data={"test": tid, "result": cur},
                )
                self._prev_results[tid] = cur

        # 5. Long-press finish progress milestones (25% / 50% / 75% / 100%)
        hold_key = str(run.hold_key or "")
        hold_pct = int(run.hold_percent or 0)
        bucket = (hold_pct // 25) * 25
        if hold_key and bucket >= 25 and (hold_key != self._prev_hold_key or bucket > self._prev_hold_bucket):
            self.event_log.record(
                "HOLD",
                f"长按 {BUTTON_ZH.get(hold_key, hold_key.upper())} 完成激活进度 {bucket}%",
                mac=self.mac,
                data={"key": hold_key, "percent": hold_pct},
            )
            self._prev_hold_key = hold_key
            self._prev_hold_bucket = bucket
        elif hold_pct == 0 and self._prev_hold_bucket > 0:
            self._prev_hold_key = ""
            self._prev_hold_bucket = 0

    @staticmethod
    def _format_test_detail(tid: str, verdict: str, telemetry: dict[str, Any]) -> str:
        if tid == "battery":
            b = telemetry.get("battery", {})
            return f" ({float(b.get('voltage_v', 0.0)):.2f}V, {b.get('charge', '-')})"
        if tid == "imu":
            im = telemetry.get("imu", {})
            return f" (WHO_AM_I=0x{int(im.get('who_am_i', 0)):02X}, {float(im.get('accel_g', 0.0)):.2f}g, peak={float(im.get('peak_gyro_dps', 0.0)):.1f}dps)"
        if tid == "wifi":
            w = telemetry.get("wifi", {})
            return f" (RSSI={w.get('best_rssi', -127)}dBm, AP数={w.get('ap_count', 0)})"
        if tid == "psram":
            pm = telemetry.get("psram", {})
            return f" ({int(pm.get('size_mb', 0))}MB, {pm.get('reason', '')})"
        if tid == "midi":
            m = telemetry.get("midi", {})
            return f" (回环匹配 {m.get('matched', 0)} 帧)"
        if tid == "sdcard":
            sd = telemetry.get("sdcard", {})
            cap = int(sd.get("capacity_mb", 0))
            if verdict == "pass" and cap >= 1024:
                return f" ({(cap + 512) // 1024}GB 读写校验通过)"
            if cap >= 1024:
                return f" ({(cap + 512) // 1024}GB, {sd.get('reason', '')})"
            return f" ({cap}MB, {sd.get('reason', '')})"
        if tid == "microphone":
            mc = telemetry.get("microphone", {})
            return f" (敲击 {mc.get('clicks', 0)}/3, {mc.get('reason', '')})"
        return ""
