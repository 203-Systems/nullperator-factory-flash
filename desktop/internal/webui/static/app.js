(() => {
  'use strict';

  const CHECKS = [
    { id: 'buttons', label: '键' },
    { id: 'microphone', label: '麦' },
    { id: 'midi', label: 'MIDI' },
    { id: 'sdcard', label: 'SD' },
    { id: 'battery', label: '电' },
    { id: 'imu', label: 'IMU' },
    { id: 'wifi', label: 'WiFi' },
    { id: 'psram', label: 'RAM' },
    { id: 'audio', label: '音' },
    { id: 'screen', label: '屏' },
  ];

  const state = {
    live: null,
    svgMarkup: '',
    demoMode: false,
    demoTick: 0,
    demoTimer: null,
    selectedMAC: null,
    tileNodes: new Map(),
    es: null,
  };

  const $ = (id) => document.getElementById(id);

  function fmtMAC(mac) {
    if (!mac) return '—';
    const clean = mac.replace(/[^0-9a-fA-F]/g, '').toUpperCase();
    return clean.length === 12 ? clean.match(/.{2}/g).join(':') : mac.toUpperCase();
  }
  function shortMAC(mac) {
    const f = fmtMAC(mac);
    return f.length >= 8 ? f.slice(-8) : f;
  }
  function pad2(n) {
    return String(Math.max(0, Number(n) || 0)).padStart(2, '0');
  }

  function applyTheme(dark) {
    document.body.classList.toggle('dark', dark);
    localStorage.setItem('np_theme', dark ? 'dark' : 'light');
    try {
      if (window.webkit && window.webkit.messageHandlers && window.webkit.messageHandlers.themeChanged) {
        window.webkit.messageHandlers.themeChanged.postMessage(dark ? 'dark' : 'light');
      }
    } catch (_) {}
  }

  async function apiPost(path, payload) {
    const res = await fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload || {}),
    });
    return res.json();
  }

  function classifySlot(slot) {
    if (slot.overall === 'pass' || slot.overall === 'already_activated') {
      return { cls: 'state-pass', label: slot.overall === 'already_activated' ? '已激活' : '整机 PASS', pct: 100 };
    }
    if (slot.flash_status === 'flash_failed' || slot.phase === 'error' || slot.overall === 'fail') {
      return { cls: 'state-fail', label: slot.overall === 'fail' ? '工测异常' : '烧录失败', pct: Math.max(8, slot.progress_pct || 0) };
    }
    if (slot.flash_status === 'flashing') {
      return { cls: 'state-flashing', label: `烧录 ${slot.progress_pct || 0}%`, pct: Math.max(4, slot.progress_pct || 0) };
    }
    if (slot.flash_status === 'queued' || slot.phase === 'queued') {
      return { cls: 'state-queued', label: '排队中', pct: 4 };
    }
    if (slot.phase === 'testing' || slot.phase === 'booting' || slot.phase === 'activating' || slot.phase === 'confirming_product') {
      const lbl = slot.phase === 'activating' ? '激活中'
        : slot.phase === 'confirming_product' ? '验证启动'
        : slot.phase === 'booting' ? '启动工测' : '单屏工测';
      return { cls: 'state-testing', label: lbl, pct: 100 };
    }
    if (slot.phase === 'waiting_replug') {
      return { cls: 'state-queued', label: '等待重插', pct: 0 };
    }
    return { cls: 'state-idle', label: slot.phase || '待机', pct: Math.max(0, slot.progress_pct || 0) };
  }

  function evalChecks(slot) {
    const testing = slot.phase === 'testing' || slot.phase === 'activating' || slot.phase === 'confirming_product' || slot.overall === 'pass';
    const passedAll = slot.overall === 'pass' || slot.overall === 'already_activated';
    const map = {
      buttons: slot.buttons_result || (passedAll ? 'pass' : ''),
      microphone: slot.mic_result || (passedAll ? 'pass' : ''),
      midi: slot.midi_result || (passedAll ? 'pass' : ''),
      sdcard: slot.sd_result || (passedAll ? 'pass' : ''),
      battery: slot.battery_result || (passedAll ? 'pass' : ''),
      imu: slot.imu_result || (passedAll ? 'pass' : ''),
      wifi: slot.wifi_result || (passedAll ? 'pass' : ''),
      psram: slot.psram_result || (passedAll ? 'pass' : ''),
      audio: passedAll ? 'pass' : (slot.audio_route && slot.audio_route !== 'off' ? 'active' : ''),
      screen: passedAll ? 'pass' : (testing ? 'pass' : ''),
    };
    return CHECKS.map((c) => {
      let st = map[c.id] || '';
      if (!st && slot.phase === 'testing' && c.id === 'buttons' && slot.button_count > 0) st = 'active';
      return { id: c.id, label: c.label, status: st };
    });
  }

  function createTileNode(slot) {
    const el = document.createElement('article');
    el.className = 'tile';
    el.dataset.mac = slot.mac;
    el.innerHTML = `
      <div class="tile-head">
        <div class="tile-id">
          <span class="tile-num"></span>
          <span class="tile-mac"></span>
        </div>
        <div class="status-pill"><i class="led"></i><span class="pill-txt"></span></div>
      </div>
      <div class="tile-pcb">
        <div class="pcb-svg">${state.svgMarkup}</div>
        <span class="pcb-overlay-pct"></span>
      </div>
      <div class="prog-track"><div class="prog-fill"></div></div>
      <div class="micro-matrix">
        ${CHECKS.map((c) => `<span class="chk" data-chk="${c.id}">${c.label}</span>`).join('')}
      </div>
      <div class="tile-foot">
        <div class="tile-msg"></div>
        <div class="tile-btns">
          <button class="mini-btn" data-act="reflash">重刷</button>
          <button class="mini-btn danger" data-act="stop">停止</button>
        </div>
      </div>
    `;
    el.addEventListener('click', (ev) => {
      const btn = ev.target.closest('button[data-act]');
      if (btn) {
        ev.stopPropagation();
        if (state.demoMode) return;
        const act = btn.dataset.act;
        if (act === 'reflash') apiPost('/api/reflash', { mac: slot.mac });
        if (act === 'stop') apiPost('/api/stop-device', { mac: slot.mac });
        return;
      }
      openDetailDrawer(slot.mac);
    });
    return el;
  }

  function patchTileNode(el, slot) {
    const info = classifySlot(slot);
    el.className = `tile ${info.cls}${slot.online ? '' : ' offline'}`;
    el.querySelector('.tile-num').textContent = `#${pad2(slot.number)}`;
    el.querySelector('.tile-mac').textContent = shortMAC(slot.mac);
    el.querySelector('.pill-txt').textContent = info.label;
    el.querySelector('.pcb-overlay-pct').textContent =
      slot.flash_status === 'flashing' ? `${info.pct}%`
      : slot.phase === 'testing' ? `${slot.button_count || 0}/${slot.button_total || 11}键`
      : slot.overall === 'pass' || slot.overall === 'already_activated' ? 'PASS'
      : info.cls === 'state-fail' ? 'ERR' : (slot.port ? slot.port.split('/').pop() : 'USB');
    el.querySelector('.prog-fill').style.width = `${info.pct}%`;
    el.querySelector('.tile-msg').textContent = slot.last_error || slot.message || '';

    const checks = evalChecks(slot);
    for (const c of checks) {
      const node = el.querySelector(`.chk[data-chk="${c.id}"]`);
      if (node) {
        node.className = `chk${c.status ? ' ' + c.status : ''}`;
      }
    }
    const stopBtn = el.querySelector('button[data-act="stop"]');
    if (stopBtn) {
      const busy = slot.flash_status === 'flashing' || slot.flash_status === 'queued' || slot.phase === 'testing';
      stopBtn.classList.toggle('hidden', !busy);
    }
  }

  function buildDemoState() {
    const t = state.demoTick;
    const p1 = (t * 7) % 101;
    const btnCnt = Math.min(11, 4 + (t % 8));
    return {
      app_version: (state.live && state.live.app_version) || '1.3.0',
      accepting: true,
      mode: 'auto',
      max_concurrent: 4,
      usb_warnings: [],
      package: (state.live && state.live.package) || { firmware: '1.2.1', launcher: '0.3.3', product: '0.2.0' },
      counts: { total: 4, flashing: 1, pass: 1, flash_failed: 1 },
      updates: state.live ? state.live.updates : null,
      slots: [
        {
          number: 1, mac: '1c2904514a01', port: 'USB-HUB-1', online: true,
          flash_status: 'flashing', phase: 'flashing', progress_pct: p1,
          message: `正在写入 7 个出厂镜像 (${p1}% @ 921600 bps)`, button_total: 11,
        },
        {
          number: 2, mac: '1c2904514a02', port: 'USB-HUB-2', online: true,
          flash_status: 'flashed', phase: 'testing', progress_pct: 100,
          button_count: btnCnt, button_total: 11,
          buttons_result: btnCnt >= 11 ? 'pass' : '',
          mic_result: 'pass', mic_clicks: 3, midi_result: 'pass', sd_result: 'pass', sd_capacity_mb: 30436,
          battery_result: 'pass', battery_voltage: 4.12, battery_charge: 'CHG',
          imu_result: 'pass', imu_accel_g: 1.01, wifi_result: 'pass', wifi_rssi: -46,
          psram_result: 'pass', psram_size_mb: 8, audio_route: 'speaker',
          message: `单屏工测进行中：按键 ${btnCnt}/11 · 麦 3/3 · 8 项自动检测通过`,
        },
        {
          number: 3, mac: '1c2904514a03', port: 'USB-HUB-3', online: true,
          flash_status: 'flashed', phase: 'done', overall: 'pass', progress_pct: 100,
          button_count: 11, button_total: 11,
          message: '整机 PASS · 零序主固件已激活并确认 USB 上线',
        },
        {
          number: 4, mac: '1c2904514a04', port: 'USB-HUB-4', online: true,
          flash_status: 'flash_failed', phase: 'error', progress_pct: 38,
          last_error: 'Hub 口供电波动导致校验中断，重插将自动降速续刷',
          message: '烧录失败，等待重插或点击重刷', button_total: 11,
        },
      ],
    };
  }

  function render(data) {
    if (!data) return;

    // Primary button
    const pri = $('btn-primary');
    pri.classList.toggle('running', !!data.accepting);
    $('primary-text').textContent = data.accepting ? '停止接入' : '开始接入';

    // Mode + Concurrency
    document.querySelectorAll('#mode-group .seg').forEach((b) => {
      b.classList.toggle('active', b.dataset.mode === data.mode);
    });
    document.querySelectorAll('#conc-group .seg').forEach((b) => {
      b.classList.toggle('active', Number(b.dataset.conc) === Number(data.max_concurrent));
    });

    // Counters
    const cnt = data.counts || {};
    $('cnt-total').textContent = pad2(cnt.total || (data.slots || []).length);
    $('cnt-flashing').textContent = pad2(cnt.flashing || 0);
    $('cnt-pass').textContent = pad2(cnt.pass || 0);
    $('cnt-fail').textContent = pad2(cnt.flash_failed || 0);

    $('btn-retry-failed').classList.toggle('hidden', state.demoMode || !(cnt.flash_failed > 0));
    $('btn-stop-flashing').classList.toggle('hidden', state.demoMode || !(cnt.flashing > 0));

    // Warnings
    const warns = data.usb_warnings || [];
    const warnBar = $('usb-warn-bar');
    if (warns.length > 0) {
      warnBar.textContent = 'USB Hub 冲突提示：' + warns.join(' ｜ ');
      warnBar.classList.remove('hidden');
    } else {
      warnBar.classList.add('hidden');
    }

    // Footer & package info
    const pkg = data.package || {};
    $('pkg-meta').textContent =
      `NULLPERATOR · 工测 v${pkg.firmware || '—'} · LAUNCHER ${pkg.launcher || '—'} · 主固件 ${pkg.product || '—'}${state.demoMode ? ' · [状态预览模式]' : ''}`;
    if (data.app_version) $('ver-tag').textContent = 'v' + data.app_version;

    // Update badge
    if (data.updates) renderUpdateStatus(data.updates);

    // Dynamic Grid (0 -> centered radar PCB; N -> exact N live miniature tiles!)
    const slots = data.slots || [];
    const emptyStage = $('empty-stage');
    const grid = $('tile-grid');
    if (slots.length === 0) {
      emptyStage.classList.remove('hidden');
      grid.classList.add('hidden');
      $('empty-card').classList.toggle('listening', !!data.accepting);
      $('empty-title').textContent = data.accepting ? '正在监听 USB · 等待接入零序主板' : '已暂停接收新设备';
      $('empty-sub').textContent = data.accepting
        ? '通过 USB Hub 插入任意台数 NullPerator，工位将动态生成对应数量格子并自动烧录直入单屏工测'
        : '所有非烧录设备已立即释放（无需拔掉 USB），切换模式后点击「开始接入」即可重新开始';
      // Clear detached DOM cache
      for (const node of state.tileNodes.values()) node.remove();
      state.tileNodes.clear();
    } else {
      emptyStage.classList.add('hidden');
      grid.classList.remove('hidden');
      grid.dataset.count = String(slots.length);

      const alive = new Set();
      slots.forEach((slot) => {
        alive.add(slot.mac);
        let node = state.tileNodes.get(slot.mac);
        if (!node) {
          node = createTileNode(slot);
          state.tileNodes.set(slot.mac, node);
          grid.appendChild(node);
        }
        patchTileNode(node, slot);
      });
      for (const [mac, node] of state.tileNodes.entries()) {
        if (!alive.has(mac)) {
          node.remove();
          state.tileNodes.delete(mac);
        }
      }
    }

    if (state.selectedMAC) {
      const found = slots.find((s) => s.mac === state.selectedMAC);
      if (found) renderDetailDrawer(found);
    }
  }

  function renderUpdateStatus(u) {
    const dot = $('update-dot');
    const hasNew = !!(u.can_update_pkg || u.can_update_tool);
    dot.className = 'update-dot' + (hasNew ? ' has-update' : (u.signed_ok ? ' ok' : ''));
    $('update-label').textContent = hasNew ? '有新版本' : '线上更新';
    $('upd-feed-url').textContent = u.feed_url || 'https://factory.203.io/nullperator/release.json';
    $('upd-signed').textContent = u.signed_ok ? 'RSA-3072 已验签' : (u.checking ? '检查中…' : '未检查');
    $('upd-cur-tool').textContent = u.current_tool || '—';
    $('upd-new-tool').textContent = u.latest_tool || '—';
    $('upd-pkg-rev').textContent = u.latest_pkg_rev ? `R${u.current_pkg_rev} → R${u.latest_pkg_rev}` : `R${u.current_pkg_rev || 1}`;
    $('upd-checked').textContent = u.last_checked || '—';
    if (u.status_message) $('upd-msg').textContent = u.status_message;
    $('upd-apply-pkg-btn').classList.toggle('hidden', !u.can_update_pkg);
    $('upd-apply-tool-btn').classList.toggle('hidden', !u.can_update_tool);
  }

  async function openDetailDrawer(mac) {
    state.selectedMAC = mac;
    const data = state.demoMode ? buildDemoState() : state.live;
    const slot = data && (data.slots || []).find((s) => s.mac === mac);
    if (!slot) return;
    $('drawer-pcb-host').innerHTML = state.svgMarkup;
    renderDetailDrawer(slot);
    $('drawer-backdrop').classList.remove('hidden');
    $('detail-drawer').classList.remove('hidden');
    $('update-drawer').classList.add('hidden');
    if (!state.demoMode) {
      try {
        const res = await fetch('/api/logs?mac=' + encodeURIComponent(mac));
        const j = await res.json();
        const lines = (j.logs || []).slice(-60).map((e) => `[${e.time || ''}] ${e.category || ''} ${e.message || ''}`);
        $('drawer-logs').textContent = lines.length ? lines.join('\n') : '暂无该设备日志';
      } catch (_) {}
    } else {
      $('drawer-logs').textContent = `[预览] #${pad2(slot.number)} ${fmtMAC(slot.mac)}\n状态：${slot.message}`;
    }
  }

  function renderDetailDrawer(slot) {
    const info = classifySlot(slot);
    $('drawer-title').textContent = `#${pad2(slot.number)} · ${fmtMAC(slot.mac)}`;
    $('drawer-sub').textContent = `${info.label} · ${slot.port || slot.usb_mode || '—'}`;

    const rows = [
      { k: '按键 (11键)', v: `${slot.button_count || 0}/${slot.button_total || 11}`, s: slot.buttons_result },
      { k: '麦克风', v: slot.mic_clicks ? `${slot.mic_clicks}/3 敲击` : (slot.mic_result || '—'), s: slot.mic_result },
      { k: '3.5mm MIDI', v: slot.midi_result || '—', s: slot.midi_result },
      { k: 'microSD', v: slot.sd_capacity_mb ? `${slot.sd_capacity_mb} MB` : (slot.sd_result || '—'), s: slot.sd_result },
      { k: '电池 / 充电', v: slot.battery_voltage ? `${slot.battery_voltage.toFixed(2)}V ${slot.battery_charge || ''}` : '—', s: slot.battery_result },
      { k: '6轴 IMU', v: slot.imu_accel_g ? `${slot.imu_accel_g.toFixed(2)}g` : '—', s: slot.imu_result },
      { k: 'Wi-Fi 射频', v: slot.wifi_rssi > -120 ? `${slot.wifi_rssi} dBm` : '—', s: slot.wifi_result },
      { k: '8MB PSRAM', v: slot.psram_size_mb ? `${slot.psram_size_mb} MB` : '—', s: slot.psram_result },
      { k: '音频通道', v: slot.audio_route || 'off', s: slot.overall === 'pass' ? 'pass' : '' },
      { k: '屏幕目测', v: slot.phase === 'testing' || slot.overall === 'pass' ? '常亮自检' : '—', s: slot.overall === 'pass' ? 'pass' : '' },
    ];
    $('drawer-checks').innerHTML = rows.map((r) =>
      `<div class="check-item ${r.s || ''}"><span>${r.k}</span><span>${r.v}</span></div>`
    ).join('');
  }

  function closeDrawers() {
    state.selectedMAC = null;
    $('drawer-backdrop').classList.add('hidden');
    $('detail-drawer').classList.add('hidden');
    $('update-drawer').classList.add('hidden');
  }

  function connectSSE() {
    if (state.es) state.es.close();
    const es = new EventSource('/api/events');
    es.onmessage = (ev) => {
      try {
        state.live = JSON.parse(ev.data);
        if (!state.demoMode) render(state.live);
      } catch (_) {}
    };
    es.onerror = () => {
      es.close();
      setTimeout(connectSSE, 1500);
    };
    state.es = es;
  }

  async function init() {
    if (window.__MACOS_NATIVE_SHELL__ || location.search.includes('native=macos')) {
      document.body.classList.add('macos-native');
    }
    applyTheme(localStorage.getItem('np_theme') === 'dark');

    try {
      const resp = await fetch('/svg/nullperator-cad.svg');
      state.svgMarkup = await resp.text();
      $('empty-pcb-host').innerHTML = state.svgMarkup;
    } catch (_) {}

    $('btn-theme').addEventListener('click', () => applyTheme(!document.body.classList.contains('dark')));

    $('btn-demo').addEventListener('click', () => {
      state.demoMode = !state.demoMode;
      $('btn-demo').classList.toggle('active', state.demoMode);
      if (state.demoMode) {
        state.demoTick = 12;
        render(buildDemoState());
        state.demoTimer = setInterval(() => {
          state.demoTick++;
          render(buildDemoState());
        }, 650);
      } else {
        clearInterval(state.demoTimer);
        state.demoTimer = null;
        if (state.live) render(state.live);
      }
    });

    $('btn-primary').addEventListener('click', async () => {
      if (state.demoMode) return;
      if (state.live && state.live.accepting) {
        await apiPost('/api/stop', {});
      } else {
        const mode = (state.live && state.live.mode) || 'auto';
        await apiPost('/api/start', { mode });
      }
    });

    document.querySelectorAll('#mode-group .seg').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (state.demoMode) return;
        apiPost('/api/config', { mode: btn.dataset.mode });
      });
    });

    document.querySelectorAll('#conc-group .seg').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (state.demoMode) return;
        apiPost('/api/config', { max_concurrent: Number(btn.dataset.conc) });
      });
    });

    $('btn-retry-failed').addEventListener('click', () => apiPost('/api/retry-failed', {}));
    $('btn-stop-flashing').addEventListener('click', () => apiPost('/api/stop-flashing', {}));
    $('btn-logs').addEventListener('click', () => apiPost('/api/open-dir', { target: 'logs' }));
    $('btn-reports').addEventListener('click', () => apiPost('/api/open-dir', { target: 'reports' }));

    $('drawer-close').addEventListener('click', closeDrawers);
    $('upd-close').addEventListener('click', closeDrawers);
    $('drawer-backdrop').addEventListener('click', closeDrawers);
    $('drawer-reflash').addEventListener('click', () => {
      if (state.selectedMAC && !state.demoMode) apiPost('/api/reflash', { mac: state.selectedMAC });
    });
    $('drawer-stop').addEventListener('click', () => {
      if (state.selectedMAC && !state.demoMode) apiPost('/api/stop-device', { mac: state.selectedMAC });
    });

    $('btn-update').addEventListener('click', async () => {
      $('drawer-backdrop').classList.remove('hidden');
      $('update-drawer').classList.remove('hidden');
      $('detail-drawer').classList.add('hidden');
      try {
        const res = await fetch('/api/updates/state');
        renderUpdateStatus(await res.json());
      } catch (_) {}
    });

    $('upd-check-btn').addEventListener('click', async () => {
      $('upd-msg').textContent = '正在连接 https://factory.203.io/nullperator/ 并校验 RSA-3072 签名…';
      const r = await apiPost('/api/updates/check', {});
      if (r.status) renderUpdateStatus(r.status);
      if (!r.ok && r.error) $('upd-msg').textContent = r.error;
    });

    $('upd-apply-pkg-btn').addEventListener('click', async () => {
      $('upd-msg').textContent = '正在下载并 SHA-256 校验出厂固件包…';
      const r = await apiPost('/api/updates/apply', {});
      if (r.status) renderUpdateStatus(r.status);
      $('upd-msg').textContent = r.ok ? (r.message || '固件包已热更新') : (r.error || '更新失败');
    });

    $('upd-apply-tool-btn').addEventListener('click', async () => {
      $('upd-msg').textContent = '正在下载已签名的桌面新版本…';
      const r = await apiPost('/api/updates/apply-tool', {});
      if (r.status) renderUpdateStatus(r.status);
      $('upd-msg').textContent = r.ok ? `已下载至 ${r.path} 并打开所在目录` : (r.error || '下载失败');
    });

    try {
      const r = await fetch('/api/state');
      state.live = await r.json();
      render(state.live);
    } catch (_) {}
    connectSSE();
  }

  document.addEventListener('DOMContentLoaded', init);
})();
