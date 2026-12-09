package protocol

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"nullperator-factory-tool/internal/eventlog"
	"nullperator-factory-tool/internal/pkgbundle"
)

func makeDummyPackage(t *testing.T, dir string) *pkgbundle.FactoryPackage {
	t.Helper()
	zipPath := filepath.Join(dir, "dummy-pkg.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	imgBytes := []byte("dummy-firmware-bytes")
	sum := sha256.Sum256(imgBytes)
	iw, _ := zw.Create("factory.bin")
	_, _ = iw.Write(imgBytes)

	manifest := pkgbundle.Manifest{
		Chip:            "esp32s3",
		Protocol:        "1",
		SerialPrefix:    "NPFT ",
		Product:         "NullPeratorFactoryTest",
		Board:           "nullperator",
		Firmware:        "1.2.1",
		FlashSize:       16 * 1024 * 1024,
		FinishKeys:      []string{"start"},
		Tests:           []string{"buttons", "microphone", "midi", "sdcard", "battery", "imu", "wifi", "psram"},
		LauncherRelease: pkgbundle.ReleaseInfo{Name: "203 Launcher", Version: "0.3.3"},
		ProductRelease:  pkgbundle.ReleaseInfo{Name: "NullPerator", Version: "0.2.0", USBVid: 0x0203, USBPid: 0x2040},
		Images: []pkgbundle.ManifestImage{
			{Offset: "0x700000", File: "factory.bin", Size: int64(len(imgBytes)), SHA256: hex.EncodeToString(sum[:])},
		},
	}
	mBytes, _ := json.Marshal(manifest)
	mw, _ := zw.Create("manifest.json")
	_, _ = mw.Write(mBytes)
	_ = zw.Close()
	_ = f.Close()

	pkg, err := pkgbundle.LoadFromFile(zipPath)
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return pkg
}

func TestFullRunTimelineAndReports(t *testing.T) {
	dir := t.TempDir()
	pkg := makeDummyPackage(t, dir)
	defer pkg.Close()

	logStore, err := eventlog.New(filepath.Join(dir, "logs"), 100)
	if err != nil {
		t.Fatal(err)
	}
	run := NewDeviceRun("1c2904514a6c", pkg)
	tracker := eventlog.NewDeviceTimelineTracker(run.MAC, logStore)

	hello := map[string]any{
		"type":                   "hello",
		"product":                "NullPeratorFactoryTest",
		"protocol":               "1",
		"board":                  "nullperator",
		"firmware":               "1.2.1",
		"device":                 "1c2904514a6c",
		"flash_configured_bytes": float64(16 * 1024 * 1024),
		"flash_physical_bytes":   float64(16 * 1024 * 1024),
		"on_device_install":      true,
	}
	if err := run.ValidateHello(hello); err != nil {
		t.Fatalf("ValidateHello: %v", err)
	}
	if ev := run.ApplyPacket(map[string]any{"type": "started", "session": run.Session}); ev != "started" {
		t.Fatalf("expected started, got %s", ev)
	}

	// Simulate back button LB (bit 8 = 0x100) press & all 8 auto tests passing.
	state := map[string]any{
		"type":            "state",
		"session":         run.Session,
		"buttons_down":    "100",
		"buttons_done":    "7ff",
		"button_count":    float64(11),
		"buttons_passed":  true,
		"microphone_auto": map[string]any{"status": "passed", "clicks": float64(3), "live_rms": float64(120), "peak_rms": float64(900), "reason": "clicks_detected"},
		"midi_auto":       map[string]any{"status": "passed", "matched": float64(2)},
		"sd_auto":         map[string]any{"status": "passed", "capacity_mb": float64(30436), "reason": "rw_verified"},
		"battery_auto":    map[string]any{"status": "passed", "voltage_v": 4.21, "charge": "full", "reason": "full_ok"},
		"imu_auto":        map[string]any{"status": "passed", "who_am_i": float64(0x6A), "accel_g": 0.99, "peak_gyro_dps": 48.5, "motion_ok": true},
		"wifi_auto":       map[string]any{"status": "passed", "best_rssi": float64(-52), "ap_count": float64(18)},
		"psram_auto":      map[string]any{"status": "passed", "initialized": true, "size_mb": float64(8), "tested_kb": float64(512), "reason": "rw_verified"},
		"audio_output":    map[string]any{"route": "speaker", "channel": "B", "headphone_inserted": false},
		"hold_key":        "start",
		"hold_percent":    float64(50),
	}
	if ev := run.ApplyPacket(state); ev != "state" {
		t.Fatalf("expected state, got %s", ev)
	}
	tracker.Observe(run.TimelineSnapshot())
	if !run.Passed || !run.Complete {
		t.Fatalf("expected all 8 tests passed, results=%v", run.Results)
	}

	if ev := run.ApplyPacket(map[string]any{
		"type": "finished", "session": run.Session, "on_device_install": true,
		"physical": true, "trigger_key": "start", "installation_only": false, "launcher_ready": true,
	}); ev != "activated" {
		t.Fatalf("expected activated, got %s", ev)
	}
	if run.Overall() != "product_pending" {
		t.Fatalf("expected product_pending before NullTracker USB, got %s", run.Overall())
	}
	run.ConfirmProductUSB("1c2904514a6c")
	if run.Overall() != "pass" {
		t.Fatalf("expected pass, got %s", run.Overall())
	}

	rep, err := NewReportWriter(filepath.Join(dir, "reports"))
	if err != nil {
		t.Fatal(err)
	}
	rp, err := rep.SaveRun(run, []string{"ok"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rp); err != nil {
		t.Fatal(err)
	}
	cf, err := os.Open(filepath.Join(dir, "reports", "summary.csv"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(cf).ReadAll()
	_ = cf.Close()
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected 2 csv rows, got %d err=%v", len(rows), err)
	}
	if len(logStore.Recent(50, "1c2904514a6c")) < 8 {
		t.Fatalf("expected timeline events recorded in StationLog")
	}
}

func TestBatchRosterDedupAndRetry(t *testing.T) {
	r := NewBatchRoster()
	r.Start(false)
	s1 := r.Observe([]struct{ MAC, Port string }{{"1c2904514a6c", "COM7"}})
	if len(s1) != 1 || s1[0].Number != 1 {
		t.Fatalf("unexpected first observe: %+v", s1)
	}
	// Re-observing same MAC does not respawn.
	if s2 := r.Observe([]struct{ MAC, Port string }{{"1c2904514a6c", "COM7"}}); len(s2) != 0 {
		t.Fatalf("expected dedup, got %+v", s2)
	}
	// Retry allows same slot number to respawn.
	r.AllowRetry("1c2904514a6c")
	s3 := r.Observe([]struct{ MAC, Port string }{{"1c2904514a6c", "COM8"}})
	if len(s3) != 1 || s3[0].Number != 1 || s3[0].Port != "COM8" {
		t.Fatalf("unexpected retry slot: %+v", s3)
	}
}
