package worker

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"nullperator-factory-tool/internal/eventlog"
	"nullperator-factory-tool/internal/flasher"
	"nullperator-factory-tool/internal/pkgbundle"
	"nullperator-factory-tool/internal/protocol"
	"nullperator-factory-tool/internal/usb"
)

func makeTestPkg(t *testing.T, dir string) *pkgbundle.FactoryPackage {
	t.Helper()
	zipPath := filepath.Join(dir, "pkg.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	img := []byte("factory-bin")
	sum := sha256.Sum256(img)
	iw, _ := zw.Create("factory.bin")
	_, _ = iw.Write(img)
	m := pkgbundle.Manifest{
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
		Images:          []pkgbundle.ManifestImage{{Offset: "0x700000", File: "factory.bin", Size: int64(len(img)), SHA256: hex.EncodeToString(sum[:])}},
	}
	mb, _ := json.Marshal(m)
	mw, _ := zw.Create("manifest.json")
	_, _ = mw.Write(mb)
	_ = zw.Close()
	_ = f.Close()
	pkg, err := pkgbundle.LoadFromFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

func TestAlreadyActivatedNullTrackerVisibilityAndPendingReflash(t *testing.T) {
	dir := t.TempDir()
	pkg := makeTestPkg(t, dir)
	defer pkg.Close()
	logStore, _ := eventlog.New(filepath.Join(dir, "logs"), 100)
	rep, _ := protocol.NewReportWriter(filepath.Join(dir, "reports"))
	fl := flasher.New(&flasher.Runner{ExePath: "/nonexistent", V5Style: true}, 921600)

	ctrl := NewBatchController(pkg, fl, rep, logStore)
	snap := usb.Snapshot{
		EspSerial:   nil,
		ProductMACs: map[string]bool{"1c2904514a6c": true},
	}
	ctrl.ScanFunc = func(_, _ int) usb.Snapshot { return snap }
	ctrl.Roster.Start(false)
	ctrl.PollOnce()

	views := ctrl.Views()
	if len(views) != 1 {
		t.Fatalf("expected 1 NullTracker view, got %d", len(views))
	}
	if views[0].FlashStatus != FlashStatusFlashed || views[0].Overall != "already_activated" || views[0].USBMode != "nulltracker" {
		t.Fatalf("unexpected NullTracker status: %+v", views[0])
	}

	// Operator clicks "整机重新烧录" even while in global "auto" mode -> enters waiting_replug & forces reflash!
	ctrl.ReflashDevice("1c2904514a6c")
	views = ctrl.Views()
	if len(views) != 1 || !views[0].ReflashPending || views[0].FlashStatus != FlashStatusUnflashed || views[0].Phase != "waiting_replug" {
		t.Fatalf("expected pending reflash view, got %+v", views[0])
	}

	// Cancel cleanly via StopDevice -> no hanging goroutines.
	ctrl.StopDevice("1c2904514a6c")
	views = ctrl.Views()
	if views[0].ReflashPending || views[0].Phase != "stopped" {
		t.Fatalf("expected stopped after StopDevice, got %+v", views[0])
	}
	ctrl.Shutdown()
}

func TestStopAllFlashingAndAutoUnplugStop(t *testing.T) {
	dir := t.TempDir()
	pkg := makeTestPkg(t, dir)
	defer pkg.Close()
	logStore, _ := eventlog.New(filepath.Join(dir, "logs"), 100)
	rep, _ := protocol.NewReportWriter(filepath.Join(dir, "reports"))
	fl := flasher.New(&flasher.Runner{ExePath: "/nonexistent", V5Style: true}, 921600)

	ctrl := NewBatchController(pkg, fl, rep, logStore)
	// Simulate 2 devices appearing then immediately unplugging before probe succeeds.
	present := true
	ctrl.ScanFunc = func(_, _ int) usb.Snapshot {
		if !present {
			return usb.Snapshot{ProductMACs: map[string]bool{}}
		}
		return usb.Snapshot{
			EspSerial: []usb.SerialDevice{
				{MAC: "aaaaaaaaaaaa", Port: "/dev/cu.fake1", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
				{MAC: "bbbbbbbbbbbb", Port: "/dev/cu.fake2", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
			},
			ProductMACs: map[string]bool{},
		}
	}
	ctrl.Roster.Start(false)
	ctrl.PollOnce()

	if len(ctrl.Views()) != 2 {
		t.Fatalf("expected 2 parallel slots, got %d", len(ctrl.Views()))
	}
	present = false
	ctrl.PollOnce()

	// StopAllFlashing must cleanly stop both without hanging.
	stopped := ctrl.StopAllFlashing()
	_ = stopped
	time.Sleep(50 * time.Millisecond)
	ctrl.Shutdown()
}

func TestMultiDeviceHubNumberingScanFailureAndPausedReflash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock esptool runs on Unix hosts")
	}
	dir := t.TempDir()
	pkg := makeTestPkg(t, dir)
	defer pkg.Close()
	logStore, _ := eventlog.New(filepath.Join(dir, "logs"), 200)
	rep, _ := protocol.NewReportWriter(filepath.Join(dir, "reports"))

	// Fake esptool maps each mock port to its own unique MAC so 4 hub boards flash concurrently without conflict.
	script := filepath.Join(dir, "hub-esptool.sh")
	body := `#!/bin/sh
PORT=""
PREV=""
for arg in "$@"; do
  if [ "$PREV" = "--port" ]; then PORT="$arg"; fi
  PREV="$arg"
done
case "$PORT" in
  *hub1) MAC="aa:aa:aa:aa:aa:01" ;;
  *hub2) MAC="aa:aa:aa:aa:aa:02" ;;
  *hub3) MAC="aa:aa:aa:aa:aa:03" ;;
  *hub4) MAC="aa:aa:aa:aa:aa:04" ;;
  *) MAC="00:00:00:00:00:00" ;;
esac
case "$*" in
  *flash-id*)
    echo "MAC: $MAC"
    echo "Detected flash size: 16MB"
    exit 0
    ;;
  *verify-flash*)
    exit 1
    ;;
  *write-flash*)
    printf "Writing... (50 %%)\rWriting... (100 %%)\n"
    echo "Hash of data verified."
    exit 0
    ;;
  *read-mac*)
    echo "MAC: $MAC"
    exit 0
    ;;
esac
exit 1
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	fl := flasher.New(&flasher.Runner{ExePath: script, V5Style: true}, 921600)
	fl.SetMaxConcurrent(2)
	ctrl := NewBatchController(pkg, fl, rep, logStore)
	defer ctrl.Shutdown()

	var snapMu sync.Mutex
	curSnap := usb.Snapshot{
		EspSerial: []usb.SerialDevice{
			{MAC: "aaaaaaaaaa02", Port: "/dev/cu.hub2", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
			{MAC: "aaaaaaaaaa03", Port: "/dev/cu.hub3", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
		},
		ProductMACs: map[string]bool{
			"aaaaaaaaaa01": true, // Already-activated NullTracker plugged into same Hub!
		},
	}
	ctrl.ScanFunc = func(_, _ int) usb.Snapshot {
		snapMu.Lock()
		defer snapMu.Unlock()
		return curSnap
	}
	ctrl.Roster.Start(false)
	ctrl.PollOnce()

	// 1. Verify permanent unique numbering (#01, #02, #03) across mixed NullTracker + ESP-Serial!
	views := ctrl.Views()
	if len(views) != 3 {
		t.Fatalf("expected 3 slots, got %d", len(views))
	}
	seenNums := map[int]bool{}
	for _, v := range views {
		if seenNums[v.Number] {
			t.Fatalf("duplicate slot number #%d across %+v", v.Number, views)
		}
		seenNums[v.Number] = true
	}

	// 2. Wait for both ESP-Serial boards to finish flashing cleanly.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		flashedCount := 0
		for _, v := range ctrl.Views() {
			if (v.MAC == "aaaaaaaaaa02" || v.MAC == "aaaaaaaaaa03") && v.FlashStatus == FlashStatusFlashed {
				flashedCount++
			}
		}
		if flashedCount == 2 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	for _, v := range ctrl.Views() {
		if (v.MAC == "aaaaaaaaaa02" || v.MAC == "aaaaaaaaaa03") && v.FlashStatus != FlashStatusFlashed {
			t.Fatalf("expected board %s to reach flashed, got %+v", v.MAC, v)
		}
	}

	// 3. Transient OS ScanFailed must preserve online status without false disconnect!
	snapMu.Lock()
	curSnap = usb.Snapshot{ProductMACs: map[string]bool{}, ScanFailed: true}
	snapMu.Unlock()
	ctrl.PollOnce()
	for _, v := range ctrl.Views() {
		if !v.Online {
			t.Fatalf("ScanFailed must not mark device %s offline", v.MAC)
		}
	}

	// 4. Pause accepting new devices, then explicitly click "整机重新烧录" on NullTracker aaaaaaaaaa01!
	ctrl.StopAccepting()
	ctrl.ReflashDevice("aaaaaaaaaa01")
	snapMu.Lock()
	curSnap = usb.Snapshot{
		EspSerial: []usb.SerialDevice{
			{MAC: "aaaaaaaaaa01", Port: "/dev/cu.hub1", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
			{MAC: "aaaaaaaaaa04", Port: "/dev/cu.hub4", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID}, // unsolicited while paused
		},
		ProductMACs: map[string]bool{},
	}
	snapMu.Unlock()
	ctrl.PollOnce()

	// Unsolicited aaaaaaaaaa04 must NOT be spawned while paused, but explicit reflash aaaaaaaaaa01 MUST flash with action="reflashed"!
	deadline = time.Now().Add(8 * time.Second)
	var v1 SlotView
	for time.Now().Before(deadline) {
		for _, v := range ctrl.Views() {
			if v.MAC == "aaaaaaaaaa04" {
				t.Fatalf("unsolicited device should not spawn while accepting=false")
			}
			if v.MAC == "aaaaaaaaaa01" {
				v1 = v
			}
		}
		if v1.FlashStatus == FlashStatusFlashed && v1.InstallAction == "reflashed" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if v1.FlashStatus != FlashStatusFlashed || v1.InstallAction != "reflashed" {
		t.Fatalf("expected explicit ReflashDevice on paused station to finish full reflash, got %+v", v1)
	}
}

func TestAutoReplugRecoveryOnDifferentHubPort(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock esptool runs on Unix hosts")
	}
	dir := t.TempDir()
	pkg := makeTestPkg(t, dir)
	defer pkg.Close()
	logStore, _ := eventlog.New(filepath.Join(dir, "logs"), 100)
	rep, _ := protocol.NewReportWriter(filepath.Join(dir, "reports"))

	// Fails on hub_bad, succeeds on hub_good (simulating operator moving a bad Hub port to a good Hub port!).
	script := filepath.Join(dir, "replug-esptool.sh")
	body := `#!/bin/sh
PORT=""
PREV=""
for arg in "$@"; do
  if [ "$PREV" = "--port" ]; then PORT="$arg"; fi
  PREV="$arg"
done
case "$PORT" in
  *hub_bad)
    echo "A fatal error occurred: Failed to connect to ESP32-S3: No serial data received."
    exit 2
    ;;
  *hub_good)
    case "$*" in
      *flash-id*)
        echo "MAC: cc:cc:cc:cc:cc:01"
        echo "Detected flash size: 16MB"
        exit 0
        ;;
      *write-flash*)
        echo "Hash of data verified."
        exit 0
        ;;
      *read-mac*)
        echo "MAC: cc:cc:cc:cc:cc:01"
        exit 0
        ;;
    esac
    ;;
esac
exit 1
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	fl := flasher.New(&flasher.Runner{ExePath: script, V5Style: true}, 230400) // single baud step for fast failure test
	ctrl := NewBatchController(pkg, fl, rep, logStore)
	defer ctrl.Shutdown()

	var snapMu sync.Mutex
	curSnap := usb.Snapshot{
		EspSerial: []usb.SerialDevice{
			{MAC: "cccccccccc01", Port: "/dev/cu.hub_bad", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
		},
		ProductMACs: map[string]bool{},
	}
	ctrl.ScanFunc = func(_, _ int) usb.Snapshot {
		snapMu.Lock()
		defer snapMu.Unlock()
		return curSnap
	}
	ctrl.Roster.Start(false)
	ctrl.PollOnce()

	// Wait for flash_failed on the bad hub port.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		vs := ctrl.Views()
		if len(vs) == 1 && vs[0].FlashStatus == FlashStatusFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if vs := ctrl.Views(); len(vs) != 1 || vs[0].FlashStatus != FlashStatusFailed {
		t.Fatalf("expected flash_failed on bad hub port, got %+v", vs)
	}

	// Simulate unplugging for >= 750ms, then replugging into a DIFFERENT Hub port!
	snapMu.Lock()
	curSnap = usb.Snapshot{ProductMACs: map[string]bool{}}
	snapMu.Unlock()
	ctrl.PollOnce()
	time.Sleep(760 * time.Millisecond)

	snapMu.Lock()
	curSnap = usb.Snapshot{
		EspSerial: []usb.SerialDevice{
			{MAC: "cccccccccc01", Port: "/dev/cu.hub_good", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
		},
		ProductMACs: map[string]bool{},
	}
	snapMu.Unlock()
	ctrl.PollOnce() // detects replug -> ReflashDevice -> AllowRetry
	ctrl.PollOnce() // spawns clean reflash on hub_good

	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		vs := ctrl.Views()
		if len(vs) == 1 && vs[0].FlashStatus == FlashStatusFlashed && vs[0].Port == "/dev/cu.hub_good" {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("expected auto-replug recovery to flash cleanly on /dev/cu.hub_good, got %+v", ctrl.Views())
}

func TestStopAcceptingImmediateRestartWithoutUnplug(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock esptool runs on Unix hosts")
	}
	dir := t.TempDir()
	pkg := makeTestPkg(t, dir)
	defer pkg.Close()
	logStore, _ := eventlog.New(filepath.Join(dir, "logs"), 100)
	rep, _ := protocol.NewReportWriter(filepath.Join(dir, "reports"))

	script := filepath.Join(dir, "stop-restart-esptool.sh")
	body := `#!/bin/sh
case "$*" in
  *flash-id*)
    echo "MAC: dd:dd:dd:dd:dd:01"
    echo "Detected flash size: 16MB"
    exit 0
    ;;
  *verify-flash*)
    exit 1
    ;;
  *write-flash*)
    echo "Hash of data verified."
    exit 0
    ;;
  *read-mac*)
    echo "MAC: dd:dd:dd:dd:dd:01"
    exit 0
    ;;
esac
exit 1
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	fl := flasher.New(&flasher.Runner{ExePath: script, V5Style: true}, 921600)
	ctrl := NewBatchController(pkg, fl, rep, logStore)
	defer ctrl.Shutdown()

	// Board stays continuously plugged into the exact same USB port throughout!
	ctrl.ScanFunc = func(_, _ int) usb.Snapshot {
		return usb.Snapshot{
			EspSerial: []usb.SerialDevice{
				{MAC: "dddddddddd01", Port: "/dev/cu.hub_fixed", VID: usb.EspressifVID, PID: usb.Esp32S3JtagPID},
			},
			ProductMACs: map[string]bool{},
		}
	}
	ctrl.Roster.Start(false)
	ctrl.PollOnce()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		vs := ctrl.Views()
		if len(vs) == 1 && vs[0].FlashStatus == FlashStatusFlashed {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if vs := ctrl.Views(); len(vs) != 1 || vs[0].FlashStatus != FlashStatusFlashed {
		t.Fatalf("expected initial flash to complete, got %+v", vs)
	}

	// Operator clicks StopAccepting WITHOUT unplugging USB -> non-flashing slot immediately releases!
	ctrl.StopAccepting()
	if ctrl.Roster.IsAccepting() {
		t.Fatalf("expected accepting=false immediately after StopAccepting")
	}
	if vs := ctrl.Views(); len(vs) != 0 {
		t.Fatalf("expected non-flashing worker to release immediately without USB unplug, got %+v", vs)
	}

	// Operator switches to reflash and clicks Start WITHOUT unplugging USB -> immediately re-flashes!
	ctrl.Roster.Start(true)
	ctrl.SetMode("reflash")
	ctrl.PollOnce()

	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		vs := ctrl.Views()
		if len(vs) == 1 && vs[0].FlashStatus == FlashStatusFlashed && vs[0].InstallAction == "reflashed" {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("expected immediate reflash after StopAccepting without USB unplug, got %+v", ctrl.Views())
}
