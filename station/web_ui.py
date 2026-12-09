#!/usr/bin/env python3
"""Zero-dependency cross-platform local Web UI for NullPerator auto-USB batch station."""
import argparse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import threading
import webbrowser

from .core import BUTTON_NAMES, ReportWriter
from .event_log import StationEventLog
from .flasher import GuardedFlasher
from .package import FactoryPackage
from .worker import BatchController

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_PACKAGE = ROOT / "release/packages/factory-package-nullperator.zip"

INDEX_HTML = r"""<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8"/>
<meta name="viewport" content="width=device-width,initial-scale=1"/>
<title>NullPerator 零序产线自动烧录工位</title>
<style>
  :root { --bg:#0c0f14; --panel:#141923; --line:#293347; --text:#eef2f7; --dim:#8c9bb3; --cyan:#22d3ee; --green:#16a34a; --yellow:#facc15; --red:#dc2626; }
  * { box-sizing:border-box; }
  body { margin:0; font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif; background:var(--bg); color:var(--text); }
  header { display:flex; align-items:center; justify-content:space-between; padding:14px 20px; background:var(--panel); border-bottom:1px solid var(--line); }
  h1 { margin:0; font-size:18px; letter-spacing:0.3px; }
  .meta { font-size:12px; color:var(--dim); margin-top:4px; }
  .controls { display:flex; gap:10px; align-items:center; flex-wrap:wrap; }
  select, button { background:#1d2534; color:var(--text); border:1px solid var(--line); border-radius:6px; padding:8px 14px; font-size:13px; cursor:pointer; }
  button.primary { background:#0ea5e9; border-color:#38bdf8; color:#061018; font-weight:600; }
  button.danger { background:#991b1b; border-color:#dc2626; color:#fff; }
  main { padding:16px 20px; display:grid; gap:14px; }
  .hint { background:#172030; border:1px solid #2b3a55; padding:10px 14px; border-radius:8px; font-size:13px; color:#cbd5e1; }
  .grid { display:grid; grid-template-columns:repeat(auto-fill,minmax(390px,1fr)); gap:14px; }
  .card { background:var(--panel); border:1px solid var(--line); border-radius:10px; padding:14px; display:grid; gap:10px; }
  .card.pass { border-color:var(--green); }
  .card.fail, .card.error { border-color:var(--red); }
  .row { display:flex; justify-content:space-between; align-items:center; gap:8px; }
  .mac { font-family:ui-monospace,SFMono-Regular,Menlo,monospace; font-weight:700; font-size:14px; }
  .badge { padding:3px 8px; border-radius:999px; font-size:11px; font-weight:700; background:#243045; color:#cbd5e1; text-transform:uppercase; }
  .badge.pass { background:var(--green); color:#fff; }
  .badge.fail, .badge.error { background:var(--red); color:#fff; }
  .badge.testing, .badge.flashing { background:#0284c7; color:#fff; }
  .badge.activating, .badge.confirming_product { background:var(--yellow); color:#0b0f14; }
  .msg { font-size:13px; color:#e2e8f0; min-height:20px; }
  .bar { height:8px; background:#1f2837; border-radius:4px; overflow:hidden; }
  .bar > div { height:100%; background:var(--cyan); transition:width .12s; }
  .keys { display:grid; grid-template-columns:repeat(9,1fr); gap:4px; }
  .key { text-align:center; padding:6px 2px; border-radius:5px; font-size:11px; font-weight:700; background:#1e2636; border:1px solid #334155; color:#94a3b8; }
  .key.finish { border-color:var(--yellow); }
  .key.done { background:var(--green); color:#fff; border-color:#4ade80; }
  .key.down { background:var(--cyan); color:#000; border-color:#fff; }
  .mic { display:flex; align-items:center; gap:8px; font-size:12px; color:var(--dim); }
  .dots { display:flex; gap:4px; }
  .dot { width:10px; height:10px; border-radius:2px; background:#232d3f; border:1px solid #3b4963; }
  .dot.hit { background:#4ade80; border-color:#fff; }
  .small { font-size:11px; color:var(--dim); word-break:break-all; }
  .logbox { background:var(--panel); border:1px solid var(--line); border-radius:10px; padding:12px 14px; }
  .logbox h2 { margin:0 0 8px 0; font-size:13px; color:#cbd5e1; display:flex; justify-content:space-between; }
  .loglines { font-family:ui-monospace,SFMono-Regular,Menlo,monospace; font-size:12px; line-height:1.5; max-height:240px; overflow-y:auto; white-space:pre-wrap; color:#cbd5e1; }
</style>
</head>
<body>
<header>
  <div>
    <h1>NullPerator 零序产线自动烧录工位</h1>
    <div id="pkgMeta" class="meta">加载中…</div>
  </div>
  <div class="controls">
    <select id="mode">
      <option value="auto">初装 + 测试（自动跳过已匹配）</option>
      <option value="reflash">强制重刷全包</option>
      <option value="connect">直连运行中的工测（复测）</option>
    </select>
    <button id="toggleBtn" class="primary" onclick="toggleBatch()">开始自动接入</button>
  </div>
</header>
<main>
  <div class="hint">操作说明：点击「开始自动接入」后直接插入零序 USB-C（空白板无需按 BOOT），工位自动烧录 Launcher + 零序主固件 + 全能工测固件并重启进入工测；测试员<strong>无需看电脑屏幕</strong>，在零序单屏内即可完成全部 8 项测试（9 键、麦克风、3.5mm MIDI 回环、电池充电/电压、陀螺仪、Wi-Fi、屏幕目测、扬声器/耳机左右声道听音），测完后<strong>长按右下角 FUNC 或 START 满 1 秒</strong>自动激活并进入零序主固件。</div>
  <div id="grid" class="grid"></div>
  <div class="logbox">
    <h2><span>操作与硬件事件日志（自动按天持久化保存，重启可回看历史）</span><span id="logPath" class="small"></span></h2>
    <div id="logLines" class="loglines">暂无记录…</div>
  </div>
</main>
<script>
const BUTTONS = ["UP","DN","LT","RT","B","A","SEL","STA","FUNC"];
let accepting = false;
async function api(path, body) {
  const res = await fetch(path, body ? {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify(body)} : {});
  return res.json();
}
async function toggleBatch() {
  const mode = document.getElementById("mode").value;
  await api(accepting ? "/api/stop" : "/api/start", {mode});
  await refresh();
}
async function retryMac(mac) {
  await api("/api/retry", {mac});
  await refresh();
}
function render(data) {
  accepting = data.accepting;
  const btn = document.getElementById("toggleBtn");
  btn.textContent = accepting ? "停止新设备接入" : "开始自动接入";
  btn.className = accepting ? "danger" : "primary";
  document.getElementById("pkgMeta").textContent =
    `工测 v${data.package.firmware} · Launcher ${data.package.launcher} · 零序 ${data.package.product} · 报告目录: ${data.reports}`;
  const grid = document.getElementById("grid");
  if (!data.slots.length) {
    grid.innerHTML = `<div class="card"><div class="msg">${accepting ? "正在监听 USB，插入零序即自动开始…" : "尚未开启自动接入。"}</div></div>`;
    return;
  }
  grid.innerHTML = data.slots.map(s => {
    const cls = s.overall === "pass" ? "pass" : (s.overall === "fail" || s.phase === "error") ? "fail" : "";
    const badgeCls = s.overall === "pass" ? "pass" : (s.overall === "fail" || s.phase === "error") ? "fail" : s.phase;
    const keysHtml = BUTTONS.map((name, i) => {
      const bit = 1 << i;
      const kcls = (s.buttons_down_mask & bit) ? "down" : (s.buttons_done_mask & bit) ? "done" : "";
      const fin = (i === 7 || i === 8) ? "finish" : "";
      return `<div class="key ${kcls} ${fin}">${name}</div>`;
    }).join("");
    const dotsHtml = [0,1,2].map(i => `<span class="dot ${i < s.mic_clicks ? 'hit' : ''}"></span>`).join("");
    const pct = s.phase === "flashing" && s.progress_pct >= 0 ? s.progress_pct : (s.hold_percent > 0 ? s.hold_percent : Math.min(100, Math.round(s.mic_live_rms / 12)));
    const barColor = s.hold_percent > 0 ? "#facc15" : (s.mic_result === "pass" ? "#4ade80" : "#22d3ee");
    return `<div class="card ${cls}">
      <div class="row">
        <span class="mac">#${String(s.number).padStart(2,'0')} · ${s.mac}</span>
        <span class="badge ${badgeCls}">${s.overall && s.phase === "done" ? s.overall : s.phase}</span>
      </div>
      <div class="msg">${s.message}</div>
      <div class="bar"><div style="width:${pct}%;background:${barColor}"></div></div>
      <div class="keys">${keysHtml}</div>
      <div class="mic">
        <span>MIC ${s.mic_clicks}/3 (R:${s.mic_live_rms})</span>
        <div class="dots">${dotsHtml}</div>
        <span>MIDI:${s.midi_result || '..'}</span>
        <span>电池:${Number(s.battery_voltage || 0).toFixed(2)}V/${s.battery_charge || '-'} (${s.battery_result || '..'})</span>
      </div>
      <div class="mic">
        <span>IMU:${Number(s.imu_accel_g || 0).toFixed(2)}g (${s.imu_result || '..'})</span>
        <span>WiFi:${s.wifi_rssi}dB/${s.wifi_ap_count}AP (${s.wifi_result || '..'})</span>
        <span>音频:${s.audio_route}${s.audio_channel && s.audio_channel.trim() ? ':' + s.audio_channel : ''}</span>
      </div>
      <div class="row">
        <span class="small">串口: ${s.port || '-'} ${s.install_action ? '· ' + s.install_action : ''} ${s.report_path ? '· 已保存报告' : ''}</span>
        <button onclick="retryMac('${s.mac}')">重测</button>
      </div>
    </div>`;
  }).join("");
  document.getElementById("logPath").textContent = data.log_file || "";
  const logs = data.logs || [];
  const logEl = document.getElementById("logLines");
  if (logs.length) {
    logEl.textContent = logs.map(e => `${e.ts} [${e.category}] ${e.mac ? '['+e.mac+'] ' : ''}${e.message}`).join("\n");
    logEl.scrollTop = logEl.scrollHeight;
  }
}
async function refresh() {
  try { render(await api("/api/state")); } catch (e) {}
}
refresh();
setInterval(refresh, 350);
</script>
</body>
</html>
"""


def main() -> None:
    parser = argparse.ArgumentParser(description="NullPerator 本地 Web 产线工位（跨平台零依赖）")
    parser.add_argument("--package", type=Path, default=DEFAULT_PACKAGE)
    parser.add_argument("--reports", type=Path, default=None)
    parser.add_argument("--logs", type=Path, default=None)
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=8765)
    parser.add_argument("--auto-start", action="store_true", help="启动后立即开始监听 USB 自动接入")
    parser.add_argument("--mode", choices=("auto", "reflash", "connect"), default="auto")
    parser.add_argument("--no-browser", action="store_true")
    args = parser.parse_args()

    package = FactoryPackage.load(args.package)
    reports = ReportWriter(args.reports)
    event_log = StationEventLog(args.logs)
    controller = BatchController(package=package, flasher=GuardedFlasher(), reports=reports, event_log=event_log)
    if args.auto_start:
        controller.start_batch(mode=args.mode)

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, fmt, *a):
            return

        def _send_json(self, obj: dict, code: int = 200) -> None:
            raw = json.dumps(obj, ensure_ascii=False).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self) -> None:
            if self.path == "/" or self.path.startswith("/?"):
                raw = INDEX_HTML.encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "text/html; charset=utf-8")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)
                return
            if self.path == "/api/state":
                self._send_json({
                    "accepting": controller.roster.accepting,
                    "force_reflash": controller.roster.force_reflash,
                    "reports": str(reports.directory),
                    "log_file": str(event_log.today_log_path()),
                    "package": {
                        "firmware": package.firmware_version,
                        "launcher": package.launcher_release.get("version", ""),
                        "product": package.product_release.get("version", ""),
                    },
                    "slots": [v.__dict__ for v in controller.views()],
                    "logs": event_log.recent(80),
                })
                return
            if self.path == "/api/logs":
                self._send_json({
                    "log_file": str(event_log.today_log_path()),
                    "jsonl_file": str(event_log.jsonl_path),
                    "logs": event_log.recent(300),
                })
                return
            self.send_error(404)

        def do_POST(self) -> None:
            length = int(self.headers.get("Content-Length", "0"))
            body = json.loads(self.rfile.read(length).decode("utf-8")) if length > 0 else {}
            if self.path == "/api/start":
                controller.start_batch(mode=str(body.get("mode", "auto")))
                self._send_json({"ok": True})
            elif self.path == "/api/stop":
                controller.stop_accepting()
                self._send_json({"ok": True})
            elif self.path == "/api/retry":
                mac = str(body.get("mac", ""))
                if mac:
                    controller.retry_device(mac)
                self._send_json({"ok": True})
            else:
                self.send_error(404)

    server = ThreadingHTTPServer((args.host, args.port), Handler)
    url = f"http://{args.host}:{args.port}/"
    print(f"NullPerator 产线 Web 工位已启动: {url}")
    if not args.no_browser:
        threading.Timer(0.4, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.shutdown()
        controller.shutdown()
        package.close()


if __name__ == "__main__":
    main()
