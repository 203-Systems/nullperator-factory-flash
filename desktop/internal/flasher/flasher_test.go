package flasher

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nullperator-factory-tool/internal/pkgbundle"
)

func TestEsptoolLogParsers(t *testing.T) {
	sample := `
esptool v5.4.0
Serial port COM7
Chip is ESP32-S3 (QFN56) (revision v0.2)
MAC: 1c:29:04:51:4a:6c
Manufacturer: ef
Device: 4018
Detected flash size: 16MB
`
	if got := ParseMACFromLog(sample); got != "1c2904514a6c" {
		t.Fatalf("expected MAC 1c2904514a6c, got %q", got)
	}
	if !Detects16MBFlash(sample) {
		t.Fatalf("expected 16MB detection")
	}
	if !IsTransportFailure("Could not open COM7: Access is denied.", false) {
		t.Fatalf("expected transport failure detection")
	}
	if !IsTransportFailure("MD5 of file does not match data in flash!", false) {
		t.Fatalf("expected MD5 mismatch to trigger USB hub retry")
	}
	if IsTransportFailure("Hash of data verified.", false) {
		t.Fatalf("unexpected transport failure")
	}
}

func TestBaudScheduleHubFallback(t *testing.T) {
	got := BaudSchedule(921600)
	if len(got) != 3 || got[0] != 921600 || got[1] != 460800 || got[2] != 230400 {
		t.Fatalf("unexpected baud schedule: %v", got)
	}
	got2 := BaudSchedule(460800)
	if len(got2) != 2 || got2[0] != 460800 || got2[1] != 230400 {
		t.Fatalf("unexpected lower baud schedule: %v", got2)
	}
}

func TestConcurrencyLimitAndCancelation(t *testing.T) {
	f := New(&Runner{ExePath: "esptool", V5Style: true}, 921600)
	f.SetMaxConcurrent(2)

	var active atomic.Int32
	var peak atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.acquireFlashSlot(context.Background()); err != nil {
				t.Errorf("acquireFlashSlot: %v", err)
				return
			}
			cur := active.Add(1)
			for {
				p := peak.Load()
				if cur <= p || peak.CompareAndSwap(p, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			active.Add(-1)
			f.releaseFlashSlot()
		}()
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("concurrency limit breached: peak=%d > 2", peak.Load())
	}

	// Verify canceled context wakes queued waiter immediately instead of deadlocking.
	if err := f.acquireFlashSlot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.acquireFlashSlot(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := f.acquireFlashSlot(ctx); err == nil {
		t.Fatalf("expected timeout/cancel error while all slots busy")
	}
	f.releaseFlashSlot()
	f.releaseFlashSlot()
}

func makeFakePkg(t *testing.T, dir string) *pkgbundle.FactoryPackage {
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
		Firmware:        "1.2.0",
		FlashSize:       16 * 1024 * 1024,
		FinishKeys:      []string{"start"},
		Tests:           []string{"buttons"},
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

func TestProvisionHubBaudFallbackAndMidFlashUnplugStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock esptool runs on Unix hosts")
	}
	dir := t.TempDir()
	pkg := makeFakePkg(t, dir)
	defer pkg.Close()

	// 1. Mock esptool that fails MD5 at 921600 and succeeds at 460800 (USB Hub auto baud step-down).
	script := filepath.Join(dir, "fake-esptool.sh")
	body := `#!/bin/sh
ALL="$*"
case "$ALL" in
  *flash-id*)
    echo "Chip is ESP32-S3"
    echo "MAC: 1c:29:04:51:4a:6c"
    echo "Detected flash size: 16MB"
    exit 0
    ;;
  *--baud\ 921600*write-flash*)
    printf "Writing at 0x00700000... (33 %%)\r"
    echo "MD5 of file does not match data in flash!"
    exit 2
    ;;
  *--baud\ 460800*write-flash*)
    printf "Writing at 0x00700000... (50 %%)\rWriting at 0x00700000... (100 %%)\n"
    echo "Hash of data verified."
    exit 0
    ;;
  *read-mac*)
    echo "MAC: 1c:29:04:51:4a:6c"
    exit 0
    ;;
esac
exit 1
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	fl := New(&Runner{ExePath: script, V5Style: true}, 921600)
	var logs []string
	var maxPct int
	res, err := fl.Provision(
		context.Background(),
		"1c2904514a6c",
		pkg,
		false,
		func() string { return "/dev/cu.mock_hub_1" },
		&logs,
		func(info ProgressInfo) {
			if info.Percent > maxPct {
				maxPct = info.Percent
			}
		},
	)
	if err != nil {
		t.Fatalf("expected Hub baud fallback to succeed, got err: %v", err)
	}
	if res.BaudUsed != 460800 || res.Retries != 1 {
		t.Fatalf("expected BaudUsed=460800 Retries=1, got %+v", res)
	}
	if maxPct != 100 {
		t.Fatalf("expected progress 100%%, got %d", maxPct)
	}

	// 2. Mock hung CDC driver during write-flash + physical unplug -> must auto-stop in ~2.5s!
	hangScript := filepath.Join(dir, "hang-esptool.sh")
	hangBody := `#!/bin/sh
case "$*" in
  *flash-id*)
    echo "MAC: 1c:29:04:51:4a:6c"
    echo "Detected flash size: 16MB"
    exit 0
    ;;
  *write-flash*)
    # Spawn a child sleep to verify process-group teardown kills children cleanly too!
    sleep 60 &
    wait
    exit 0
    ;;
esac
exit 1
`
	if err := os.WriteFile(hangScript, []byte(hangBody), 0o755); err != nil {
		t.Fatal(err)
	}

	fl2 := New(&Runner{ExePath: hangScript, V5Style: true}, 921600)
	var online atomic.Bool
	online.Store(true)
	go func() {
		time.Sleep(200 * time.Millisecond)
		online.Store(false) // simulate physical cable unplug mid-flash!
	}()
	start := time.Now()
	_, err = fl2.Provision(
		context.Background(),
		"1c2904514a6c",
		pkg,
		false,
		func() string {
			if online.Load() {
				return "/dev/cu.mock_hub_2"
			}
			return ""
		},
		&logs,
		nil,
	)
	elapsed := time.Since(start)
	var discErr *DeviceDisconnectedError
	if !errors.As(err, &discErr) {
		t.Fatalf("expected DeviceDisconnectedError on mid-flash unplug, got: %v", err)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("unplug watchdog too slow: %v", elapsed)
	}
}
