// Package protocol implements the pure, UI-independent NPFT protocol state machine, batch roster, and report writer.
package protocol

import (
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nullperator-factory-tool/internal/eventlog"
	"nullperator-factory-tool/internal/pkgbundle"
)

// ParseSerialPacket parses one NPFT-prefixed JSON line; returns nil for non-protocol lines.
func ParseSerialPacket(line, prefix string) map[string]any {
	if line == "" || len(line) > 16384 || !strings.HasPrefix(line, prefix) {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(line[len(prefix):]), &obj); err != nil {
		return nil
	}
	return obj
}

type BatchSlot struct {
	Number int
	MAC    string
	Port   string
}

// BatchRoster deduplicates USB plugs by normalized 12-hex MAC, assigns permanent unique slot
// numbers across both ESP-Serial and already-activated NullTracker devices, and supports per-MAC retry.
type BatchRoster struct {
	mu           sync.Mutex
	Accepting    bool
	ForceReflash bool
	nextNumber   int
	numbers      map[string]int
	slots        map[string]*BatchSlot
	pendingRetry map[string]bool
}

func NewBatchRoster() *BatchRoster {
	return &BatchRoster{
		nextNumber:   1,
		numbers:      map[string]int{},
		slots:        map[string]*BatchSlot{},
		pendingRetry: map[string]bool{},
	}
}

func (r *BatchRoster) IsAccepting() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Accepting
}

func (r *BatchRoster) IsForceReflash() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ForceReflash
}

func (r *BatchRoster) Start(forceReflash bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Accepting = true
	r.ForceReflash = forceReflash
}

func (r *BatchRoster) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Accepting = false
}

// Release forgets the active slot reservation for mac (preserving its permanent slot number)
// so a subsequent Start() can immediately re-accept the still-plugged-in board without physical unplug.
func (r *BatchRoster) Release(mac string) {
	if mac == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.slots, mac)
	delete(r.pendingRetry, mac)
}

func (r *BatchRoster) ensureNumberLocked(mac string) int {
	if n, ok := r.numbers[mac]; ok {
		return n
	}
	n := r.nextNumber
	r.nextNumber++
	r.numbers[mac] = n
	return n
}

// EnsureNumber allocates or returns the permanent monotonic slot number for mac
// so ESP-Serial devices and already-activated NullTracker units never collide on #01/#02...
func (r *BatchRoster) EnsureNumber(mac string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureNumberLocked(mac)
}

// AllowRetry schedules an explicit per-unit reflash/retry for mac (even if mac was previously
// only seen as an already-activated NullTracker or accepting is currently paused).
func (r *BatchRoster) AllowRetry(mac string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.ensureNumberLocked(mac)
	if _, ok := r.slots[mac]; !ok {
		r.slots[mac] = &BatchSlot{
			Number: n,
			MAC:    mac,
		}
	}
	r.pendingRetry[mac] = true
}

func (r *BatchRoster) Observe(connected []struct{ MAC, Port string }) []BatchSlot {
	r.mu.Lock()
	defer r.mu.Unlock()
	var spawn []BatchSlot
	for _, d := range connected {
		if d.MAC == "" {
			continue
		}
		if existing, ok := r.slots[d.MAC]; ok {
			existing.Port = d.Port
			if r.pendingRetry[d.MAC] {
				delete(r.pendingRetry, d.MAC)
				spawn = append(spawn, *existing)
			}
			continue
		}
		if !r.Accepting && !r.pendingRetry[d.MAC] {
			continue
		}
		delete(r.pendingRetry, d.MAC)
		slot := &BatchSlot{
			Number: r.ensureNumberLocked(d.MAC),
			MAC:    d.MAC,
			Port:   d.Port,
		}
		r.slots[d.MAC] = slot
		spawn = append(spawn, *slot)
	}
	return spawn
}

type DeviceRun struct {
	MAC                string
	Package            *pkgbundle.FactoryPackage
	Session            string
	Selected           []string
	StartedAt          time.Time
	FinishedAt         *time.Time
	InstallAction      string
	DeviceFirmware     string
	DeviceBoard        string
	FlashConfigured    int64
	FlashPhysical      int64
	Started            bool
	Complete           bool
	Passed             bool
	OnDeviceInstall    bool
	PhysicalActivation bool
	TriggerKey         string
	InstallationOnly   bool
	LauncherReady      bool
	ProductConfirmed   bool
	ButtonCount        int
	ButtonsDownMask    uint64
	ButtonsDoneMask    uint64
	HoldKey            string
	HoldPercent        int
	Results            map[string]string
	Telemetry          map[string]map[string]any
}

func NewDeviceRun(mac string, pkg *pkgbundle.FactoryPackage) *DeviceRun {
	var b [16]byte
	_, _ = rand.Read(b[:])
	sel := append([]string(nil), pkg.Manifest.Tests...)
	if len(sel) == 0 {
		sel = append([]string(nil), eventlog.TestOrder...)
	}
	return &DeviceRun{
		MAC:       mac,
		Package:   pkg,
		Session:   hex.EncodeToString(b[:]),
		Selected:  sel,
		StartedAt: time.Now().UTC(),
		Results:   map[string]string{},
		Telemetry: map[string]map[string]any{},
	}
}

func (d *DeviceRun) ValidateHello(pkt map[string]any) error {
	if strField(pkt, "type") != "hello" {
		return fmt.Errorf("expected hello packet, got %q", strField(pkt, "type"))
	}
	if strField(pkt, "product") != d.Package.Manifest.Product {
		return fmt.Errorf("unexpected product %q", strField(pkt, "product"))
	}
	if strField(pkt, "protocol") != d.Package.Manifest.Protocol {
		return fmt.Errorf("unsupported protocol %q", strField(pkt, "protocol"))
	}
	if strField(pkt, "board") != d.Package.Manifest.Board {
		return fmt.Errorf("unexpected board %q", strField(pkt, "board"))
	}
	if strField(pkt, "firmware") != d.Package.Manifest.Firmware {
		return fmt.Errorf("firmware mismatch: got %q, expected %q", strField(pkt, "firmware"), d.Package.Manifest.Firmware)
	}
	dev := strings.ToLower(strings.TrimSpace(strField(pkt, "device")))
	if dev != d.MAC {
		return fmt.Errorf("MAC mismatch: hello=%q expected=%q", dev, d.MAC)
	}
	cfgBytes := intField64(pkt, "flash_configured_bytes")
	phyBytes := intField64(pkt, "flash_physical_bytes")
	if cfgBytes < d.Package.Manifest.FlashSize || phyBytes < d.Package.Manifest.FlashSize {
		return fmt.Errorf("insufficient flash size: configured=%d physical=%d", cfgBytes, phyBytes)
	}
	d.DeviceFirmware = strField(pkt, "firmware")
	d.DeviceBoard = strField(pkt, "board")
	d.FlashConfigured = cfgBytes
	d.FlashPhysical = phyBytes
	d.OnDeviceInstall = boolField(pkt, "on_device_install")
	return nil
}

func (d *DeviceRun) ApplyPacket(pkt map[string]any) string {
	typ := strField(pkt, "type")
	sess := strField(pkt, "session")
	if sess != "" && sess != d.Session && sess != "standalone" {
		return "ignored"
	}

	switch typ {
	case "started":
		d.Started = true
		return "started"

	case "state":
		if !d.Started {
			return "ignored"
		}
		d.ButtonCount = intField(pkt, "button_count")
		d.ButtonsDownMask = parseHexMask(strField(pkt, "buttons_down"))
		d.ButtonsDoneMask = parseHexMask(strField(pkt, "buttons_done"))
		if boolField(pkt, "buttons_passed") {
			d.Results["buttons"] = "pass"
		}
		if mic := mapField(pkt, "microphone_auto"); mic != nil {
			d.Telemetry["microphone"] = mic
			applyAutoStatus(d.Results, "microphone", strField(mic, "status"))
		}
		if aud := mapField(pkt, "audio_output"); aud != nil {
			d.Telemetry["audio_output"] = aud
		}
		if midi := mapField(pkt, "midi_auto"); midi != nil {
			d.Telemetry["midi"] = midi
			applyAutoStatus(d.Results, "midi", strField(midi, "status"))
		}
		if sd := mapField(pkt, "sd_auto"); sd != nil {
			d.Telemetry["sdcard"] = sd
			applyAutoStatus(d.Results, "sdcard", strField(sd, "status"))
		}
		if bat := mapField(pkt, "battery_auto"); bat != nil {
			d.Telemetry["battery"] = bat
			applyAutoStatus(d.Results, "battery", strField(bat, "status"))
		}
		if imu := mapField(pkt, "imu_auto"); imu != nil {
			d.Telemetry["imu"] = imu
			applyAutoStatus(d.Results, "imu", strField(imu, "status"))
		}
		if wifi := mapField(pkt, "wifi_auto"); wifi != nil {
			d.Telemetry["wifi"] = wifi
			applyAutoStatus(d.Results, "wifi", strField(wifi, "status"))
		}
		if psram := mapField(pkt, "psram_auto"); psram != nil {
			d.Telemetry["psram"] = psram
			applyAutoStatus(d.Results, "psram", strField(psram, "status"))
		}
		// Compute Complete & Passed across all selected tests.
		allDone := len(d.Selected) > 0
		allPass := allDone
		for _, tid := range d.Selected {
			v := d.Results[tid]
			if v == "" {
				allDone = false
				allPass = false
			} else if v != "pass" {
				allPass = false
			}
		}
		d.Complete = allDone
		d.Passed = allPass
		d.HoldKey = strField(pkt, "hold_key")
		d.HoldPercent = intField(pkt, "hold_percent")
		return "state"

	case "installing":
		d.PhysicalActivation = boolField(pkt, "physical")
		if k := strField(pkt, "trigger_key"); k != "" {
			d.TriggerKey = k
		}
		return "installing"

	case "finished":
		d.OnDeviceInstall = boolField(pkt, "on_device_install")
		d.PhysicalActivation = boolField(pkt, "physical")
		if k := strField(pkt, "trigger_key"); k != "" {
			d.TriggerKey = k
		}
		d.InstallationOnly = boolField(pkt, "installation_only")
		d.LauncherReady = boolField(pkt, "launcher_ready")
		now := time.Now().UTC()
		d.FinishedAt = &now
		if d.LauncherReady {
			return "activated"
		}
		return "activation_failed"
	}
	return "unknown"
}

func (d *DeviceRun) ConfirmProductUSB(mac string) bool {
	if strings.EqualFold(mac, d.MAC) {
		d.ProductConfirmed = true
		if d.FinishedAt == nil {
			now := time.Now().UTC()
			d.FinishedAt = &now
		}
		return true
	}
	return false
}

func (d *DeviceRun) Overall() string {
	for _, v := range d.Results {
		if v == "fail" {
			return "fail"
		}
	}
	if d.InstallationOnly {
		if d.ProductConfirmed {
			return "installed_without_test"
		}
		return "product_pending"
	}
	if d.Passed && d.LauncherReady {
		if d.ProductConfirmed {
			return "pass"
		}
		return "product_pending"
	}
	if d.FinishedAt != nil && !d.LauncherReady {
		return "fail"
	}
	return "in_progress"
}

func (d *DeviceRun) TimelineSnapshot() eventlog.TimelineSnapshot {
	mic := d.Telemetry["microphone"]
	aud := d.Telemetry["audio_output"]
	bat := d.Telemetry["battery"]
	imu := d.Telemetry["imu"]
	wifi := d.Telemetry["wifi"]
	psram := d.Telemetry["psram"]
	midi := d.Telemetry["midi"]
	sd := d.Telemetry["sdcard"]
	resCopy := make(map[string]string, len(d.Results))
	for k, v := range d.Results {
		resCopy[k] = v
	}
	return eventlog.TimelineSnapshot{
		ButtonsDownMask: d.ButtonsDownMask,
		ButtonsDoneMask: d.ButtonsDoneMask,
		ButtonCount:     d.ButtonCount,
		Results:         resCopy,
		MicClicks:       intField(mic, "clicks"),
		MicLiveRMS:      intField(mic, "live_rms"),
		MicPeakRMS:      intField(mic, "peak_rms"),
		MicReason:       strField(mic, "reason"),
		AudioRoute:      strField(aud, "route"),
		HeadphoneIn:     boolField(aud, "headphone_inserted"),
		BatteryVoltage:  floatField(bat, "voltage_v"),
		BatteryCharge:   strField(bat, "charge"),
		ImuWhoAmI:       intField(imu, "who_am_i"),
		ImuAccelG:       floatField(imu, "accel_g"),
		ImuPeakGyroDps:  floatField(imu, "peak_gyro_dps"),
		WifiRSSI:        intField(wifi, "best_rssi"),
		WifiAPCount:     intField(wifi, "ap_count"),
		PsramSizeMB:     intField(psram, "size_mb"),
		PsramReason:     strField(psram, "reason"),
		MidiMatched:     intField(midi, "matched"),
		SdCapacityMB:    intField(sd, "capacity_mb"),
		SdReason:        strField(sd, "reason"),
		HoldKey:         d.HoldKey,
		HoldPercent:     d.HoldPercent,
	}
}

type ReportWriter struct {
	Dir string
	mu  sync.Mutex
}

func NewReportWriter(dir string) (*ReportWriter, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create report dir %s: %w", dir, err)
	}
	return &ReportWriter{Dir: dir}, nil
}

func (w *ReportWriter) SaveRun(run *DeviceRun, flashLogs []string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := time.Now().UTC()
	ts := now.Format("20060102-150405")
	overall := run.Overall()
	filename := fmt.Sprintf("nullperator-%s-%s-%s.json", ts, run.MAC, overall)
	reportPath := filepath.Join(w.Dir, filename)

	finished := now.Format(time.RFC3339)
	if run.FinishedAt != nil {
		finished = run.FinishedAt.Format(time.RFC3339)
	}

	payload := map[string]any{
		"board":                 run.Package.Manifest.Board,
		"product":               run.Package.Manifest.ProductRelease.Name,
		"factory_firmware":      run.Package.Manifest.Firmware,
		"launcher_version":      run.Package.Manifest.LauncherRelease.Version,
		"product_version":       run.Package.Manifest.ProductRelease.Version,
		"mac":                   run.MAC,
		"session":               run.Session,
		"started_at":            run.StartedAt.Format(time.RFC3339),
		"finished_at":           finished,
		"install_action":        run.InstallAction,
		"overall":               overall,
		"results":               run.Results,
		"button_count":          run.ButtonCount,
		"buttons_done_mask":     run.ButtonsDoneMask,
		"trigger_key":           run.TriggerKey,
		"installation_only":     run.InstallationOnly,
		"launcher_ready":        run.LauncherReady,
		"product_usb_confirmed": run.ProductConfirmed,
		"telemetry":             run.Telemetry,
		"flash_logs":            flashLogs,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(reportPath, raw, 0o644); err != nil {
		return "", err
	}

	csvPath := filepath.Join(w.Dir, "summary.csv")
	needHeader := false
	if _, err := os.Stat(csvPath); os.IsNotExist(err) {
		needHeader = true
	}
	f, err := os.OpenFile(csvPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		cw := csv.NewWriter(f)
		if needHeader {
			_ = cw.Write([]string{
				"timestamp", "mac", "overall", "install_action", "trigger_key",
				"buttons", "microphone", "midi", "sdcard", "battery", "imu", "wifi", "psram",
				"product_usb_confirmed", "report_file",
			})
		}
		_ = cw.Write([]string{
			finished, run.MAC, overall, run.InstallAction, run.TriggerKey,
			run.Results["buttons"], run.Results["microphone"], run.Results["midi"],
			run.Results["sdcard"], run.Results["battery"], run.Results["imu"], run.Results["wifi"], run.Results["psram"],
			fmt.Sprintf("%v", run.ProductConfirmed), filename,
		})
		cw.Flush()
		_ = f.Close()
	}
	return reportPath, nil
}

func strField(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	v, _ := m[k].(string)
	return v
}

func boolField(m map[string]any, k string) bool {
	if m == nil {
		return false
	}
	v, _ := m[k].(bool)
	return v
}

func intField(m map[string]any, k string) int {
	return int(intField64(m, k))
}

func intField64(m map[string]any, k string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[k].(type) {
	case float64:
		return int64(v)
	case int:
		return int64(v)
	case int64:
		return v
	}
	return 0
}

func floatField(m map[string]any, k string) float64 {
	if m == nil {
		return 0
	}
	v, _ := m[k].(float64)
	return v
}

func mapField(m map[string]any, k string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[k].(map[string]any)
	return v
}

func applyAutoStatus(results map[string]string, tid, status string) {
	switch status {
	case "passed":
		results[tid] = "pass"
	case "failed":
		results[tid] = "fail"
	}
}

func parseHexMask(s string) uint64 {
	s = strings.TrimSpace(s)
	var v uint64
	for _, r := range s {
		var nib uint64
		switch {
		case r >= '0' && r <= '9':
			nib = uint64(r - '0')
		case r >= 'a' && r <= 'f':
			nib = uint64(r-'a') + 10
		case r >= 'A' && r <= 'F':
			nib = uint64(r-'A') + 10
		default:
			return 0
		}
		v = (v << 4) | nib
	}
	return v
}
