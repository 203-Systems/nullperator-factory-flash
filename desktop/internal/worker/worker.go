// Package worker orchestrates continuous USB polling and parallel per-device flashing/testing goroutines
// with zero port conflicts, explicit flash-status tracking, USB-hub auto-retry, and clean per-unit reflash.
package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nullperator-factory-tool/internal/eventlog"
	"nullperator-factory-tool/internal/flasher"
	"nullperator-factory-tool/internal/pkgbundle"
	"nullperator-factory-tool/internal/protocol"
	"nullperator-factory-tool/internal/serialport"
	"nullperator-factory-tool/internal/usb"
)

const (
	FlashStatusUnflashed = "unflashed"
	FlashStatusQueued    = "queued"
	FlashStatusFlashing  = "flashing"
	FlashStatusFlashed   = "flashed"
	FlashStatusFailed    = "flash_failed"
)

type SlotView struct {
	Number          int     `json:"number"`
	MAC             string  `json:"mac"`
	Port            string  `json:"port"`
	Online          bool    `json:"online"`
	USBMode         string  `json:"usb_mode"`     // "esp_serial" | "nulltracker" | "offline"
	FlashStatus     string  `json:"flash_status"` // "unflashed" | "queued" | "flashing" | "flashed" | "flash_failed"
	Phase           string  `json:"phase"`        // "queued" | "flashing" | "booting" | "testing" | "activating" | "confirming_product" | "done" | "error" | "stopped" | "waiting_replug"
	Message         string  `json:"message"`
	LastError       string  `json:"last_error"`
	ProgressPct     int     `json:"progress_pct"`
	RetryCount      int     `json:"retry_count"`
	BaudUsed        int     `json:"baud_used"`
	ReflashPending  bool    `json:"reflash_pending"`
	InstallAction   string  `json:"install_action"`
	ButtonCount     int     `json:"button_count"`
	ButtonTotal     int     `json:"button_total"`
	ButtonsDownMask uint64  `json:"buttons_down_mask"`
	ButtonsDoneMask uint64  `json:"buttons_done_mask"`
	ButtonsResult   string  `json:"buttons_result"`
	MicResult       string  `json:"mic_result"`
	MicClicks       int     `json:"mic_clicks"`
	MicAttempts     int     `json:"mic_attempts"`
	MicLiveRMS      int     `json:"mic_live_rms"`
	MicPeakRMS      int     `json:"mic_peak_rms"`
	MicDetail       string  `json:"mic_detail"`
	MidiResult      string  `json:"midi_result"`
	SdResult        string  `json:"sd_result"`
	SdCapacityMB    int     `json:"sd_capacity_mb"`
	SdReason        string  `json:"sd_reason"`
	BatteryResult   string  `json:"battery_result"`
	BatteryVoltage  float64 `json:"battery_voltage"`
	BatteryCharge   string  `json:"battery_charge"`
	BatteryReason   string  `json:"battery_reason"`
	ImuResult       string  `json:"imu_result"`
	ImuAccelG       float64 `json:"imu_accel_g"`
	ImuGyroDps      float64 `json:"imu_gyro_dps"`
	ImuPeakGyroDps  float64 `json:"imu_peak_gyro_dps"`
	WifiResult      string  `json:"wifi_result"`
	WifiRSSI        int     `json:"wifi_rssi"`
	WifiAPCount     int     `json:"wifi_ap_count"`
	PsramResult     string  `json:"psram_result"`
	PsramSizeMB     int     `json:"psram_size_mb"`
	PsramReason     string  `json:"psram_reason"`
	AudioRoute      string  `json:"audio_route"`
	AudioChannel    string  `json:"audio_channel"`
	HoldKey         string  `json:"hold_key"`
	HoldPercent     int     `json:"hold_percent"`
	TriggerKey      string  `json:"trigger_key"`
	Overall         string  `json:"overall"`
	ReportPath      string  `json:"report_path"`
}

type DeviceWorker struct {
	slot     protocol.BatchSlot
	pkg      *pkgbundle.FactoryPackage
	flasher  *flasher.GuardedFlasher
	reports  *protocol.ReportWriter
	mode     string // "auto" | "reflash" | "connect"
	snapFn   func() usb.Snapshot
	eventLog *eventlog.StationLog
	timeline *eventlog.DeviceTimelineTracker

	run         *protocol.DeviceRun
	flashLogs   []string
	ctx         context.Context
	cancel      context.CancelFunc
	doneCh      chan struct{}
	reportSaved bool

	mu   sync.Mutex
	view SlotView
}

func newDeviceWorker(
	slot protocol.BatchSlot,
	pkg *pkgbundle.FactoryPackage,
	fl *flasher.GuardedFlasher,
	rep *protocol.ReportWriter,
	mode string,
	snapFn func() usb.Snapshot,
	log *eventlog.StationLog,
) *DeviceWorker {
	ctx, cancel := context.WithCancel(context.Background())
	initFlashStatus := FlashStatusQueued
	if mode == "connect" {
		initFlashStatus = FlashStatusFlashed
	}
	return &DeviceWorker{
		slot:     slot,
		pkg:      pkg,
		flasher:  fl,
		reports:  rep,
		mode:     mode,
		snapFn:   snapFn,
		eventLog: log,
		timeline: eventlog.NewDeviceTimelineTracker(slot.MAC, log),
		run:      protocol.NewDeviceRun(slot.MAC, pkg),
		ctx:      ctx,
		cancel:   cancel,
		doneCh:   make(chan struct{}),
		view: SlotView{
			Number:      slot.Number,
			MAC:         slot.MAC,
			Port:        slot.Port,
			Online:      slot.Port != "",
			USBMode:     "esp_serial",
			FlashStatus: initFlashStatus,
			Phase:       "queued",
			Message:     "已接入设备，排队等待烧录…",
			ProgressPct: 0,
			ButtonTotal: len(eventlog.ButtonNames),
			WifiRSSI:    -127,
			AudioRoute:  "off",
		},
	}
}

func newStaticSlotView(number int, mac string, online bool, usbMode, flashStatus, phase, overall, msg string) SlotView {
	return SlotView{
		Number:      number,
		MAC:         mac,
		Online:      online,
		USBMode:     usbMode,
		FlashStatus: flashStatus,
		Phase:       phase,
		Overall:     overall,
		Message:     msg,
		ProgressPct: -1,
		ButtonTotal: len(eventlog.ButtonNames),
		WifiRSSI:    -127,
		AudioRoute:  "off",
	}
}

func (w *DeviceWorker) Start() {
	go func() {
		defer close(w.doneCh)
		w.loop()
	}()
}

func (w *DeviceWorker) Stop() {
	w.cancel()
}

// StopAndWait cancels any in-flight esptool/serial I/O and waits for port release so a
// subsequent reflash never collides on COMx / /dev/cu.usbmodem*.
func (w *DeviceWorker) StopAndWait(timeout time.Duration) {
	w.cancel()
	select {
	case <-w.doneCh:
	case <-time.After(timeout):
	}
}

func (w *DeviceWorker) isStopped() bool {
	return w.ctx.Err() != nil
}

func (w *DeviceWorker) View() SlotView {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.view
}

func (w *DeviceWorker) update(fn func(*SlotView)) {
	w.mu.Lock()
	fn(&w.view)
	w.mu.Unlock()
}

func (w *DeviceWorker) UpdatePresence(online bool, usbMode, port string) {
	w.update(func(v *SlotView) {
		v.Online = online
		v.USBMode = usbMode
		if port != "" {
			v.Port = port
		}
	})
}

func (w *DeviceWorker) log(cat, msg string) {
	if w.eventLog != nil {
		w.eventLog.Record(cat, w.slot.MAC, msg, nil)
	}
}

func (w *DeviceWorker) findMyPort() string {
	return w.snapFn().PortFor(w.slot.MAC)
}

func (w *DeviceWorker) isProductOnline() bool {
	return w.snapFn().ProductMACs[w.slot.MAC]
}

func (w *DeviceWorker) saveReportOnce() {
	if w.reportSaved || w.reports == nil {
		return
	}
	w.reportSaved = true
	p, err := w.reports.SaveRun(w.run, w.flashLogs)
	if err == nil {
		w.update(func(v *SlotView) { v.ReportPath = p })
		w.log("REPORT", fmt.Sprintf("已保存整机报告 (%s): %s", w.run.Overall(), p))
	}
}

func (w *DeviceWorker) syncView(phase, msg string) {
	ts := w.run.TimelineSnapshot()
	aud := w.run.Telemetry["audio_output"]
	mic := w.run.Telemetry["microphone"]
	bat := w.run.Telemetry["battery"]
	imu := w.run.Telemetry["imu"]
	ch, _ := aud["channel"].(string)
	detail, _ := mic["detail"].(string)
	batReason, _ := bat["reason"].(string)
	gyro, _ := imu["gyro_dps"].(float64)

	w.update(func(v *SlotView) {
		v.Phase = phase
		v.Message = msg
		v.InstallAction = w.run.InstallAction
		v.ButtonCount = ts.ButtonCount
		v.ButtonTotal = len(eventlog.ButtonNames)
		v.ButtonsDownMask = ts.ButtonsDownMask
		v.ButtonsDoneMask = ts.ButtonsDoneMask
		v.ButtonsResult = w.run.Results["buttons"]
		v.MicResult = w.run.Results["microphone"]
		v.MicClicks = ts.MicClicks
		if att, ok := mic["attempts"].(float64); ok {
			v.MicAttempts = int(att)
		}
		v.MicLiveRMS = ts.MicLiveRMS
		v.MicPeakRMS = ts.MicPeakRMS
		v.MicDetail = detail
		v.MidiResult = w.run.Results["midi"]
		v.SdResult = w.run.Results["sdcard"]
		v.SdCapacityMB = ts.SdCapacityMB
		v.SdReason = ts.SdReason
		v.BatteryResult = w.run.Results["battery"]
		v.BatteryVoltage = ts.BatteryVoltage
		v.BatteryCharge = ts.BatteryCharge
		v.BatteryReason = batReason
		v.ImuResult = w.run.Results["imu"]
		v.ImuAccelG = ts.ImuAccelG
		v.ImuGyroDps = gyro
		v.ImuPeakGyroDps = ts.ImuPeakGyroDps
		v.WifiResult = w.run.Results["wifi"]
		v.WifiRSSI = ts.WifiRSSI
		v.WifiAPCount = ts.WifiAPCount
		v.PsramResult = w.run.Results["psram"]
		v.PsramSizeMB = ts.PsramSizeMB
		v.PsramReason = ts.PsramReason
		if ts.AudioRoute != "" {
			v.AudioRoute = ts.AudioRoute
		}
		v.AudioChannel = ch
		v.HoldKey = ts.HoldKey
		v.HoldPercent = ts.HoldPercent
		v.TriggerKey = w.run.TriggerKey
		v.Overall = w.run.Overall()
	})
}

func (w *DeviceWorker) loop() {
	w.log("SESSION", fmt.Sprintf("工位 #%02d 开始处理（模式=%s，端口=%s）", w.slot.Number, w.mode, w.slot.Port))
	if w.mode != "connect" {
		w.update(func(v *SlotView) {
			v.FlashStatus = FlashStatusQueued
			v.Phase = "queued"
			v.ProgressPct = 0
			v.LastError = ""
			v.Message = "等待并发烧录槽位…"
		})
		w.log("FLASH", fmt.Sprintf("开始识别芯片与烧录校验 (inspect_existing=%v)", w.mode == "auto"))

		res, err := w.flasher.Provision(
			w.ctx,
			w.slot.MAC,
			w.pkg,
			w.mode == "auto",
			w.findMyPort,
			&w.flashLogs,
			func(info flasher.ProgressInfo) {
				w.update(func(v *SlotView) {
					if strings.Contains(info.Message, "排队") {
						v.FlashStatus = FlashStatusQueued
						v.Phase = "queued"
					} else {
						v.FlashStatus = FlashStatusFlashing
						v.Phase = "flashing"
					}
					v.Message = info.Message
					if info.Percent >= 0 {
						v.ProgressPct = info.Percent
					}
					v.RetryCount = info.RetryCount
					if info.Baud > 0 {
						v.BaudUsed = info.Baud
					}
				})
			},
		)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				w.log("FLASH", "烧录已手动停止")
				w.update(func(v *SlotView) {
					v.FlashStatus = FlashStatusUnflashed
					v.Phase = "stopped"
					v.Overall = "stopped"
					v.Message = "已手动停止烧录（点击「整机重新烧录」可随时重刷）"
				})
				return
			}
			var discErr *flasher.DeviceDisconnectedError
			if errors.As(err, &discErr) {
				w.log("WARN", "设备拔出，自动停止烧录: "+discErr.Error())
				w.update(func(v *SlotView) {
					v.FlashStatus = FlashStatusUnflashed
					v.Phase = "waiting_replug"
					v.LastError = discErr.Error()
					v.Overall = "unflashed"
					v.Message = discErr.Error()
				})
				return
			}
			w.log("ERROR", "烧录失败: "+err.Error())
			w.update(func(v *SlotView) {
				v.FlashStatus = FlashStatusFailed
				v.Phase = "error"
				v.LastError = err.Error()
				v.Overall = "error"
				v.Message = "烧录失败：" + err.Error()
			})
			w.saveReportOnce()
			return
		}

		w.run.InstallAction = res.Action
		w.log("FLASH", fmt.Sprintf("烧录成功 (action=%s, port=%s, baud=%d, retries=%d)，已触发看门狗重启进工测",
			res.Action, res.LastPort, res.BaudUsed, res.Retries))
		bootMsg := "烧录成功，等待工测固件启动…"
		if res.Action == "verified" {
			bootMsg = "已校验匹配，等待工测启动…"
		}
		w.update(func(v *SlotView) {
			v.Port = res.LastPort
			v.FlashStatus = FlashStatusFlashed
			v.Phase = "booting"
			v.ProgressPct = 100
			v.RetryCount = res.Retries
			v.BaudUsed = res.BaudUsed
			v.InstallAction = res.Action
			v.LastError = ""
			v.Message = bootMsg
		})
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
	} else {
		w.run.InstallAction = "connected"
		w.update(func(v *SlotView) {
			v.FlashStatus = FlashStatusFlashed
			v.Phase = "booting"
			v.Message = "正在直连运行中的工测固件…"
		})
	}

	if err := w.runFactorySession(); err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		w.log("ERROR", "工测连接异常: "+err.Error())
		w.update(func(v *SlotView) {
			v.Phase = "error"
			v.LastError = err.Error()
			v.Overall = "error"
			v.Message = err.Error()
		})
		w.saveReportOnce()
		return
	}

	if !w.isStopped() && w.run.PhysicalActivation {
		w.waitForProductBoot()
	}
}

func (w *DeviceWorker) runFactorySession() error {
	helloDeadline := time.Now().Add(25 * time.Second)
	var ser serialport.Port
	defer func() {
		if ser != nil {
			_ = ser.Close()
		}
	}()

	var lastHelloQuery time.Time
	var buf []byte
	readTmp := make([]byte, 4096)
	missingPortTicks := 0

	for !w.isStopped() {
		if w.run.Started && w.isProductOnline() {
			if w.run.ConfirmProductUSB(w.slot.MAC) {
				w.saveReportOnce()
				w.syncView("done", w.finalMessage())
				return nil
			}
		}

		// Immediately release stale OS COM handles on unplug (critical for Windows usbser.sys
		// so replugging into any USB Hub port cleanly re-opens without ERROR_ACCESS_DENIED).
		if ser != nil {
			if w.findMyPort() == "" {
				missingPortTicks++
				if missingPortTicks >= 3 {
					_ = ser.Close()
					ser = nil
					missingPortTicks = 0
					if w.run.PhysicalActivation {
						return nil
					}
					continue
				}
			} else {
				missingPortTicks = 0
			}
		}

		if ser == nil {
			if !w.run.Started && time.Now().After(helloDeadline) {
				return fmt.Errorf("烧录已写入但等待工测固件开机握手超时（25 秒）")
			}
			port := w.findMyPort()
			if port == "" {
				select {
				case <-w.ctx.Done():
					return w.ctx.Err()
				case <-time.After(150 * time.Millisecond):
				}
				continue
			}
			p, err := serialport.Open(port, 115200)
			if err != nil {
				select {
				case <-w.ctx.Done():
					return w.ctx.Err()
				case <-time.After(200 * time.Millisecond):
				}
				continue
			}
			ser = p
			w.update(func(v *SlotView) { v.Port = port })
			buf = buf[:0]
			lastHelloQuery = time.Time{}
		}

		if !w.run.Started && time.Since(lastHelloQuery) >= 700*time.Millisecond {
			if err := ser.Write([]byte(`{"cmd":"hello"}` + "\n")); err != nil {
				_ = ser.Close()
				ser = nil
				continue
			}
			lastHelloQuery = time.Now()
		}

		n, err := ser.Read(readTmp, 80*time.Millisecond)
		if err != nil {
			_ = ser.Close()
			ser = nil
			if w.run.PhysicalActivation {
				return nil
			}
			select {
			case <-w.ctx.Done():
				return w.ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}
		if n == 0 {
			continue
		}

		buf = append(buf, readTmp[:n]...)
		for {
			idx := bytes.IndexByte(buf, '\n')
			if idx < 0 {
				break
			}
			rawLine := strings.TrimSpace(string(buf[:idx]))
			buf = buf[idx+1:]

			pkt := protocol.ParseSerialPacket(rawLine, w.pkg.Manifest.SerialPrefix)
			if pkt == nil {
				if rawLine != "" && containsAny(rawLine, "rst:", "Launcher", "Power:", "ESP_RST", "Guru", "ERROR", "assert") {
					if len(rawLine) > 220 {
						rawLine = rawLine[:220]
					}
					w.log("DEVICE", "串口原文: "+rawLine)
				}
				continue
			}

			if w.run.DeviceFirmware == "" {
				if pkt["type"] == "hello" {
					if err := w.run.ValidateHello(pkt); err != nil {
						return err
					}
					fw, _ := pkt["firmware"].(string)
					nb, _ := pkt["next_boot"].(string)
					w.log("HANDSHAKE", fmt.Sprintf("工测固件已上线 v%s (next_boot=%s)", fw, nb))
					startCmd, _ := json.Marshal(map[string]any{
						"cmd":     "start",
						"session": w.run.Session,
						"tests":   w.run.Selected,
					})
					_ = ser.Write(append(startCmd, '\n'))
					w.syncView("testing", "烧录完成 · 工测已上线：请逐按 11 键并插 SD/MIDI")
				}
				continue
			}

			// Seamless mid-test power-cycle reconnect: re-issue start when a rebooted board greets again.
			if pkt["type"] == "hello" {
				if err := w.run.ValidateHello(pkt); err == nil {
					startCmd, _ := json.Marshal(map[string]any{
						"cmd":     "start",
						"session": w.run.Session,
						"tests":   w.run.Selected,
					})
					_ = ser.Write(append(startCmd, '\n'))
				}
				continue
			}

			ev := w.run.ApplyPacket(pkt)
			switch ev {
			case "started":
				w.log("SESSION", fmt.Sprintf("工测会话已开始 (session=%s)", w.run.Session))
				w.syncView("testing", "烧录完成 · 工测进行中：请逐按 11 键、插 SD/MIDI 并听音看屏")
			case "state":
				if w.timeline != nil {
					w.timeline.Observe(w.run.TimelineSnapshot())
				}
				var msg string
				if w.run.Passed {
					msg = "8 项自动测试全通！听音看屏后长按 START 满 1 秒完成激活"
				} else if hasFail(w.run.Results) {
					msg = "检测到异常项！请检查硬件或长按 START 跳过结束"
				} else {
					doneN := 0
					for _, v := range w.run.Results {
						if v == "pass" {
							doneN++
						}
					}
					msg = fmt.Sprintf("工测进行中 (%d/%d)：按键 %d/%d · 麦 %d/3",
						doneN, len(w.run.Selected), w.run.ButtonCount, len(eventlog.ButtonNames),
						w.run.TimelineSnapshot().MicClicks)
				}
				if w.run.HoldPercent > 0 {
					msg = fmt.Sprintf("长按 %s 激活中 %d%%…", strings.ToUpper(w.run.HoldKey), w.run.HoldPercent)
				}
				w.syncView("testing", msg)
			case "installing":
				w.log("ACTIVATE", fmt.Sprintf("长按 %s 触发激活零序主固件", strings.ToUpper(w.run.TriggerKey)))
				w.syncView("activating", fmt.Sprintf("已触发 %s 长按，正在校验并激活零序主固件…", strings.ToUpper(w.run.TriggerKey)))
			case "activated":
				w.log("ACTIVATE", "零序主固件激活写入完成，等待松开 START 自动重启")
				w.syncView("confirming_product", "零序主固件已激活，请松开 START 等待自动重启…")
				return nil
			case "activation_failed":
				w.log("ERROR", "主固件激活失败，请重新长按 START 1 秒重试")
				w.syncView("testing", "激活失败，请重新长按 START 1 秒重试")
			}
		}
	}
	return w.ctx.Err()
}

func (w *DeviceWorker) waitForProductBoot() {
	deadline := time.Now().Add(30 * time.Second)
	for !w.isStopped() && time.Now().Before(deadline) {
		if w.isProductOnline() {
			w.run.ConfirmProductUSB(w.slot.MAC)
			w.log("PRODUCT", fmt.Sprintf("已确认零序主固件 USB (0203:2040 NullTracker) 上线，整机结论=%s", w.run.Overall()))
			w.saveReportOnce()
			w.syncView("done", w.finalMessage())
			return
		}
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	if w.isStopped() {
		return
	}
	w.log("WARN", "已激活但等待零序主固件 USB 枚举超时（30s）")
	w.saveReportOnce()
	w.syncView("done", "已激活但等待零序主固件 USB 枚举超时，请核对设备屏幕")
}

func (w *DeviceWorker) finalMessage() string {
	switch w.run.Overall() {
	case "pass":
		return fmt.Sprintf("整机 PASS · 零序已启动（触发键: %s）", strings.ToUpper(w.run.TriggerKey))
	case "fail":
		return "工测 FAIL · 零序已启动（请送返修）"
	default:
		return "零序已启动 · 工测未全部通过（installed_without_test）"
	}
}

type BatchController struct {
	Package  *pkgbundle.FactoryPackage
	Flasher  *flasher.GuardedFlasher
	Reports  *protocol.ReportWriter
	EventLog *eventlog.StationLog
	Roster   *protocol.BatchRoster

	// ScanFunc defaults to usb.Scan; injectable for deterministic multi-device unit tests.
	ScanFunc func(vid, pid int) usb.Snapshot

	mu                sync.Mutex
	workers           map[string]*DeviceWorker
	staticSlots       map[string]*SlotView // Tracks already-activated NullTracker units & pending reflashes without an active worker
	forceReflashMACs  map[string]bool      // Per-MAC clean 7-image reflash override (even in global "auto" mode!)
	offlineSince      map[string]time.Time // Tracks physical unplug duration for automatic USB Hub replug retry
	mode              string
	autoRetryReplug   bool
	lastSnap          usb.Snapshot
	seenSerial        map[string]string
	seenProducts      map[string]bool
	lastScanWarnAt    time.Time
	running           atomic.Bool
	stopCh            chan struct{}
	stopOnce          sync.Once
}

func NewBatchController(pkg *pkgbundle.FactoryPackage, fl *flasher.GuardedFlasher, rep *protocol.ReportWriter, log *eventlog.StationLog) *BatchController {
	return &BatchController{
		Package:          pkg,
		Flasher:          fl,
		Reports:          rep,
		EventLog:         log,
		Roster:           protocol.NewBatchRoster(),
		ScanFunc:         usb.Scan,
		workers:          map[string]*DeviceWorker{},
		staticSlots:      map[string]*SlotView{},
		forceReflashMACs: map[string]bool{},
		offlineSince:     map[string]time.Time{},
		mode:             "auto",
		autoRetryReplug:  true,
		lastSnap:         usb.Snapshot{ProductMACs: map[string]bool{}},
		seenSerial:       map[string]string{},
		seenProducts:     map[string]bool{},
		stopCh:           make(chan struct{}),
	}
}

func (c *BatchController) CurrentPackage() *pkgbundle.FactoryPackage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Package
}

// SwapPackage atomically activates a verified OTA factory package for all subsequent boards.
func (c *BatchController) SwapPackage(pkg *pkgbundle.FactoryPackage) {
	if pkg == nil {
		return
	}
	c.mu.Lock()
	c.Package = pkg
	c.mu.Unlock()
	if c.EventLog != nil {
		c.EventLog.Record("STATION", "", fmt.Sprintf("已热切换线上签名固件包：工测 v%s · Launcher %s · 主固件 %s",
			pkg.Manifest.Firmware, pkg.Manifest.LauncherRelease.Version, pkg.Manifest.ProductRelease.Version), nil)
	}
}

func (c *BatchController) StartBatch(mode string) {
	if mode != "auto" && mode != "reflash" && mode != "connect" {
		mode = "auto"
	}
	c.mu.Lock()
	c.mode = mode
	pkg := c.Package
	// If switching into clean reflash while already-finished or stopped units remain plugged in,
	// immediately release non-flashing workers so no physical USB unplug is required.
	var toStop []*DeviceWorker
	var toRelease []string
	if mode == "reflash" {
		for mac, w := range c.workers {
			v := w.View()
			if v.FlashStatus != FlashStatusFlashing {
				toStop = append(toStop, w)
				toRelease = append(toRelease, mac)
				delete(c.workers, mac)
			}
		}
	}
	c.mu.Unlock()
	for _, w := range toStop {
		w.StopAndWait(2 * time.Second)
	}
	for _, mac := range toRelease {
		c.Roster.Release(mac)
	}
	c.Roster.Start(mode == "reflash")
	if c.EventLog != nil {
		c.EventLog.Record("STATION", "", fmt.Sprintf("开启自动 USB 接入监听（模式=%s，并发=%d，Hub断线重插续刷=%v，工测 v%s）",
			mode, c.Flasher.MaxConcurrent(), c.AutoRetryReplug(), pkg.Manifest.Firmware), nil)
	}
	if c.running.CompareAndSwap(false, true) {
		go c.pollLoop()
	}
}

func (c *BatchController) StopAccepting() {
	c.Roster.Stop()
	c.mu.Lock()
	var toStop []*DeviceWorker
	var releasedMACs []string
	flashingCount := 0
	for mac, w := range c.workers {
		v := w.View()
		if v.FlashStatus == FlashStatusFlashing {
			flashingCount++
			continue
		}
		toStop = append(toStop, w)
		releasedMACs = append(releasedMACs, mac)
		delete(c.workers, mac)
		delete(c.offlineSince, mac)
	}
	for mac, st := range c.staticSlots {
		if st.Phase == "stopped" || st.Phase == "waiting_replug" {
			delete(c.staticSlots, mac)
			releasedMACs = append(releasedMACs, mac)
		}
	}
	c.mu.Unlock()

	for _, w := range toStop {
		w.StopAndWait(2 * time.Second)
	}
	for _, mac := range releasedMACs {
		c.Roster.Release(mac)
	}
	if c.EventLog != nil {
		if flashingCount > 0 {
			c.EventLog.Record("STATION", "", fmt.Sprintf("已立即停止接入并释放 %d 台非烧录设备（%d 台写入中将安全收尾，可免拔线直接重新开始）", len(toStop), flashingCount), nil)
		} else {
			c.EventLog.Record("STATION", "", fmt.Sprintf("已立即停止接入并释放 %d 台设备（无需拔掉 USB，点击开始即可重新接入）", len(toStop)), nil)
		}
	}
}

func (c *BatchController) Mode() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}

func (c *BatchController) AutoRetryReplug() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.autoRetryReplug
}

func (c *BatchController) SetMode(mode string) {
	if mode != "auto" && mode != "reflash" && mode != "connect" {
		return
	}
	c.mu.Lock()
	c.mode = mode
	c.mu.Unlock()
	if c.Roster.IsAccepting() {
		c.Roster.Start(mode == "reflash")
	}
}

func (c *BatchController) SetConfig(maxConcurrent int, autoRetryReplug *bool, mode string) {
	if maxConcurrent >= 1 && maxConcurrent <= 16 {
		c.Flasher.SetMaxConcurrent(maxConcurrent)
	}
	if mode != "" {
		c.SetMode(mode)
	}
	c.mu.Lock()
	if autoRetryReplug != nil {
		c.autoRetryReplug = *autoRetryReplug
	}
	ar := c.autoRetryReplug
	m := c.mode
	c.mu.Unlock()
	if c.EventLog != nil {
		c.EventLog.Record("STATION", "", fmt.Sprintf("更新工位配置：模式=%s，并发烧录=%d，Hub重插自动续刷=%v",
			m, c.Flasher.MaxConcurrent(), ar), nil)
	}
}

func (c *BatchController) USBWarnings() []string {
	c.mu.Lock()
	snap := c.lastSnap
	c.mu.Unlock()
	return snap.ConflictDetails()
}

// StopDevice cleanly cancels any in-flight flash/session for one MAC and releases its port.
func (c *BatchController) StopDevice(mac string) {
	c.mu.Lock()
	w := c.workers[mac]
	delete(c.forceReflashMACs, mac)
	if st, ok := c.staticSlots[mac]; ok {
		st.ReflashPending = false
		if st.Phase == "waiting_replug" {
			st.Phase = "stopped"
			st.Message = "已取消整机重刷等待"
		}
	}
	c.mu.Unlock()
	if w != nil {
		w.StopAndWait(3 * time.Second)
	}
	if c.EventLog != nil {
		c.EventLog.Record("STATION", mac, "已停止该设备的烧录/会话", nil)
	}
}

// StopAllFlashing cancels all currently queued or flashing workers without harming completed units.
func (c *BatchController) StopAllFlashing() int {
	c.mu.Lock()
	targets := make([]*DeviceWorker, 0)
	for _, w := range c.workers {
		v := w.View()
		if v.FlashStatus == FlashStatusQueued || v.FlashStatus == FlashStatusFlashing {
			targets = append(targets, w)
		}
	}
	c.mu.Unlock()
	for _, w := range targets {
		w.StopAndWait(3 * time.Second)
	}
	if c.EventLog != nil {
		c.EventLog.Record("STATION", "", fmt.Sprintf("已一键停止 %d 台正在烧录/排队的设备", len(targets)), nil)
	}
	return len(targets)
}

// ReflashDevice forces a clean full 7-image reflash for ANY unit (passed, failed, unflashed,
// or already-activated NullTracker), releasing the old worker first so ports never collide.
func (c *BatchController) ReflashDevice(mac string) {
	if mac == "" {
		return
	}
	num := c.Roster.EnsureNumber(mac)

	c.mu.Lock()
	old := c.workers[mac]
	delete(c.workers, mac)
	c.forceReflashMACs[mac] = true
	snap := c.lastSnap
	// Keep an immediate placeholder card visible during old.StopAndWait so UI never flickers.
	portNow := snap.PortFor(mac)
	if portNow != "" {
		st := newStaticSlotView(num, mac, true, "esp_serial", FlashStatusQueued, "queued", "in_progress", "正在安全释放旧任务，准备整机全量重刷…")
		st.Port = portNow
		st.ReflashPending = true
		c.staticSlots[mac] = &st
	} else {
		usbMode := "offline"
		online := false
		msg := "已登记整机重新烧录：请插入 USB-C（或轻按底边电源键 FUNC 进入烧录口）"
		if snap.ProductMACs[mac] {
			usbMode = "nulltracker"
			online = true
			msg = "已登记整机重刷（当前在零序主固件）：请重启并轻按底边 FUNC 进入烧录口，接入即自动全量重刷"
		}
		st := newStaticSlotView(num, mac, online, usbMode, FlashStatusUnflashed, "waiting_replug", "unflashed", msg)
		st.ReflashPending = true
		c.staticSlots[mac] = &st
	}
	c.mu.Unlock()

	if old != nil {
		old.StopAndWait(4 * time.Second)
	}

	c.Roster.AllowRetry(mac)

	if c.EventLog != nil {
		c.EventLog.Record("STATION", mac, "已触发整机强制重新烧录（全量重写 7 个镜像 + 全新工测锁）", nil)
	}
}

// RetryDevice is an alias to ReflashDevice for backwards compatibility with /api/retry.
func (c *BatchController) RetryDevice(mac string) {
	c.ReflashDevice(mac)
}

// RetryAllFailed triggers clean reflash on every device whose flash_status is flash_failed or unflashed.
func (c *BatchController) RetryAllFailed() int {
	views := c.Views()
	count := 0
	for _, v := range views {
		if v.FlashStatus == FlashStatusFailed || v.FlashStatus == FlashStatusUnflashed {
			c.ReflashDevice(v.MAC)
			count++
		}
	}
	return count
}

func (c *BatchController) Shutdown() {
	c.Roster.Stop()
	c.stopOnce.Do(func() { close(c.stopCh) })
	c.mu.Lock()
	ws := make([]*DeviceWorker, 0, len(c.workers))
	for _, w := range c.workers {
		ws = append(ws, w)
	}
	c.mu.Unlock()
	for _, w := range ws {
		w.StopAndWait(2 * time.Second)
	}
}

func (c *BatchController) Views() []SlotView {
	c.mu.Lock()
	byMAC := map[string]SlotView{}
	for mac, st := range c.staticSlots {
		byMAC[mac] = *st
	}
	for mac, w := range c.workers {
		byMAC[mac] = w.View()
	}
	c.mu.Unlock()

	views := make([]SlotView, 0, len(byMAC))
	for _, v := range byMAC {
		views = append(views, v)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Number < views[j].Number })
	return views
}

func (c *BatchController) currentSnap() usb.Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSnap
}

// PollOnce runs one single USB discovery + reconciliation cycle (also directly testable in unit tests).
func (c *BatchController) PollOnce() {
	scan := c.ScanFunc
	if scan == nil {
		scan = usb.Scan
	}
	pkg := c.CurrentPackage()
	snap := scan(pkg.ProductUSBVid(), pkg.ProductUSBPid())
	now := time.Now()

	// Preserve existing presence snapshot on transient OS USB enumeration timeouts/errors.
	if snap.ScanFailed {
		c.mu.Lock()
		shouldWarn := now.Sub(c.lastScanWarnAt) >= 10*time.Second
		if shouldWarn {
			c.lastScanWarnAt = now
		}
		c.mu.Unlock()
		if shouldWarn && c.EventLog != nil {
			c.EventLog.Record("WARN", "", "系统 USB 枚举短暂超时，已保留当前在线状态并在下个周期自动恢复", nil)
		}
		return
	}

	c.mu.Lock()
	c.lastSnap = snap
	globalMode := c.mode
	autoRetryReplug := c.autoRetryReplug
	c.mu.Unlock()

	// 1. Log USB attach / detach transitions (only unambiguously mapped ports enter curSerial).
	curSerial := make(map[string]string, len(snap.EspSerial))
	obs := make([]struct{ MAC, Port string }, 0, len(snap.EspSerial))
	seenObsMAC := map[string]bool{}
	for _, d := range snap.EspSerial {
		if seenObsMAC[d.MAC] {
			continue
		}
		seenObsMAC[d.MAC] = true
		uniquePort := snap.PortFor(d.MAC)
		if uniquePort == "" {
			// Ambiguous duplicate MAC/port or non-existent device node: refuse to spawn!
			continue
		}
		curSerial[d.MAC] = uniquePort
		obs = append(obs, struct{ MAC, Port string }{MAC: d.MAC, Port: uniquePort})
		if _, existed := c.seenSerial[d.MAC]; !existed && c.EventLog != nil {
			c.EventLog.Record("USB", d.MAC, "检测到 ESP32-S3 USB 串口接入: "+uniquePort, nil)
		}
	}
	for mac, port := range c.seenSerial {
		if _, still := curSerial[mac]; !still && c.EventLog != nil {
			c.EventLog.Record("USB", mac, "ESP32-S3 USB 串口断开: "+port, nil)
		}
	}
	c.seenSerial = curSerial

	for mac := range snap.ProductMACs {
		if !c.seenProducts[mac] && c.EventLog != nil {
			c.EventLog.Record("USB", mac, "检测到零序主固件 USB (NullTracker 0203:2040) 接入", nil)
		}
	}
	for mac := range c.seenProducts {
		if !snap.ProductMACs[mac] && c.EventLog != nil {
			c.EventLog.Record("USB", mac, "零序主固件 USB (NullTracker) 断开", nil)
		}
	}
	c.seenProducts = snap.ProductMACs

	// 2. Sync live online/offline presence & detect automatic USB-Hub replug recovery.
	accepting := c.Roster.IsAccepting()
	var autoReplugMACs []string
	var newProductMACs []string
	c.mu.Lock()
	for mac, w := range c.workers {
		port := curSerial[mac]
		prod := snap.ProductMACs[mac]
		switch {
		case port != "":
			w.UpdatePresence(true, "esp_serial", port)
			if offAt, wasOff := c.offlineSince[mac]; wasOff {
				delete(c.offlineSince, mac)
				v := w.View()
				if autoRetryReplug && accepting &&
					now.Sub(offAt) >= 700*time.Millisecond &&
					(v.FlashStatus == FlashStatusFailed || v.FlashStatus == FlashStatusUnflashed) {
					autoReplugMACs = append(autoReplugMACs, mac)
				}
			}
		case prod:
			w.UpdatePresence(true, "nulltracker", "")
			delete(c.offlineSince, mac)
		default:
			w.UpdatePresence(false, "offline", "")
			if _, ok := c.offlineSince[mac]; !ok {
				c.offlineSince[mac] = now
			}
		}
	}

	// Track already-activated NullTracker units plugged into the hub that have no worker yet.
	for mac := range snap.ProductMACs {
		if _, hasW := c.workers[mac]; hasW {
			continue
		}
		if st, exists := c.staticSlots[mac]; exists {
			st.Online = true
			st.USBMode = "nulltracker"
		} else {
			newProductMACs = append(newProductMACs, mac)
		}
	}
	c.mu.Unlock()

	for _, mac := range newProductMACs {
		num := c.Roster.EnsureNumber(mac)
		c.mu.Lock()
		if _, hasW := c.workers[mac]; !hasW {
			if _, exists := c.staticSlots[mac]; !exists {
				st := newStaticSlotView(
					num, mac, true, "nulltracker",
					FlashStatusFlashed, "done", "already_activated",
					"已检测到已激活的零序主固件（无需重复烧录；如需重刷请点击「整机重新烧录」）",
				)
				c.staticSlots[mac] = &st
			}
		}
		c.mu.Unlock()
	}

	c.mu.Lock()
	for mac, st := range c.staticSlots {
		if port := curSerial[mac]; port != "" {
			st.Online = true
			st.USBMode = "esp_serial"
			st.Port = port
		} else if snap.ProductMACs[mac] {
			st.Online = true
			st.USBMode = "nulltracker"
		} else {
			st.Online = false
			st.USBMode = "offline"
		}
	}
	c.mu.Unlock()

	// Fire automatic replug recovery for previously failed/unflashed devices!
	for _, mac := range autoReplugMACs {
		if c.EventLog != nil {
			c.EventLog.Record("USB", mac, "检测到失败/未完成设备重新插入 USB Hub，自动触发续刷重试", nil)
		}
		c.ReflashDevice(mac)
	}

	// 3. Observe new or retried ESP-Serial devices and spawn workers cleanly.
	newSlots := c.Roster.Observe(obs)
	for _, slot := range newSlots {
		c.mu.Lock()
		workerMode := globalMode
		if c.forceReflashMACs[slot.MAC] {
			workerMode = "reflash"
			delete(c.forceReflashMACs, slot.MAC)
		}
		delete(c.staticSlots, slot.MAC)
		w := newDeviceWorker(slot, c.Package, c.Flasher, c.Reports, workerMode, c.currentSnap, c.EventLog)
		c.workers[slot.MAC] = w
		c.mu.Unlock()
		w.Start()
	}
}

func (c *BatchController) pollLoop() {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			c.PollOnce()
		}
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func hasFail(m map[string]string) bool {
	for _, v := range m {
		if v == "fail" {
			return true
		}
	}
	return false
}
