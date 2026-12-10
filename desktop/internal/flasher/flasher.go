// Package flasher wraps official standalone esptool v5.x/v4.x with strict MAC/16MB guards,
// per-port locking, concurrency limiting, USB-hub baud-rate fallback, and instant cancelation.
package flasher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"nullperator-factory-tool/internal/pkgbundle"
)

type FlashIdentityError struct{ Msg string }

func (e *FlashIdentityError) Error() string { return e.Msg }

type UsbTransportError struct{ Msg string }

func (e *UsbTransportError) Error() string { return e.Msg }

type DeviceDisconnectedError struct{ Msg string }

func (e *DeviceDisconnectedError) Error() string { return e.Msg }

type Runner struct {
	ExePath string
	V5Style bool
}

func DetectRunner(exePath string) (*Runner, error) {
	// PyInstaller onefile binaries + macOS XProtect / Windows Defender scans can take 8-20s on launch.
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exePath, "version")
	configureCommand(cmd)
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		ctx2, cancel2 := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel2()
		cmd2 := exec.CommandContext(ctx2, exePath, "--version")
		configureCommand(cmd2)
		out2, err2 := cmd2.CombinedOutput()
		if err2 != nil {
			return nil, fmt.Errorf("esptool probe failed (%s): %v (%s)", exePath, err, strings.TrimSpace(text))
		}
		text = string(out2)
	}
	v5 := regexp.MustCompile(`v?5\.`).MatchString(text)
	return &Runner{ExePath: exePath, V5Style: v5}, nil
}

func (r *Runner) cmdName(v4 string) string {
	if r.V5Style {
		return strings.ReplaceAll(v4, "_", "-")
	}
	return v4
}

func (r *Runner) optVal(v4 string) string {
	if r.V5Style {
		return strings.ReplaceAll(v4, "_", "-")
	}
	return v4
}

var (
	macLogRe    = regexp.MustCompile(`(?i)MAC:\s*([0-9a-f]{2}(?::[0-9a-f]{2}){5})`)
	flash16MbRe = regexp.MustCompile(`(?i)Detected flash size:\s*16MB`)
	jedec16MbRe = regexp.MustCompile(`(?i)Device:\s*4018\b`)
	verifyOkRe  = regexp.MustCompile(`(?im)^Hash of data verified\.\s*$`)
	pctRe       = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*%`)
)

func ParseMACFromLog(output string) string {
	m := macLogRe.FindStringSubmatch(output)
	if len(m) < 2 {
		return ""
	}
	return strings.ToLower(strings.ReplaceAll(m[1], ":", ""))
}

func Detects16MBFlash(output string) bool {
	return flash16MbRe.MatchString(output) || jedec16MbRe.MatchString(output)
}

func IsTransportFailure(output string, timedOut bool) bool {
	if timedOut {
		return true
	}
	lower := strings.ToLower(output)
	needles := []string{
		"could not open", "resource busy", "device not configured",
		"failed to connect", "no serial data received", "serial port",
		"write timeout", "permission denied", "broken pipe",
		"access is denied", "semaphore timeout", "the device does not recognize",
		"packet content transfer stopped", "invalid head of packet",
		"md5 of file does not match", "corrupt data", "serialexception",
		"device disconnected", "clearcommerror", "read failed",
	}
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

// BaudSchedule returns progressive USB-hub fallback baud rates starting from baseBaud.
func BaudSchedule(baseBaud int) []int {
	if baseBaud <= 0 {
		baseBaud = 921600
	}
	candidates := []int{baseBaud, 460800, 230400}
	out := make([]int, 0, len(candidates))
	seen := map[int]bool{}
	for _, b := range candidates {
		if b > baseBaud {
			continue
		}
		if !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out
}

type ProgressInfo struct {
	Message    string
	Percent    int
	RetryCount int
	Baud       int
}

type ProgressFunc func(info ProgressInfo)

type ProvisionResult struct {
	Action     string
	LastPort   string
	Retries    int
	BaudUsed   int
}

type GuardedFlasher struct {
	Runner *Runner
	Baud   int

	mu             sync.Mutex
	portLocks      map[string]*sync.Mutex
	maxConcurrent  int
	activeFlashes  int
	slotCond       *sync.Cond
}

func New(runner *Runner, baud int) *GuardedFlasher {
	if baud <= 0 {
		baud = 921600
	}
	f := &GuardedFlasher{
		Runner:        runner,
		Baud:          baud,
		portLocks:     map[string]*sync.Mutex{},
		maxConcurrent: 4,
	}
	f.slotCond = sync.NewCond(&f.mu)
	return f
}

func (f *GuardedFlasher) SetMaxConcurrent(n int) {
	if n < 1 {
		n = 1
	}
	if n > 16 {
		n = 16
	}
	f.mu.Lock()
	f.maxConcurrent = n
	f.slotCond.Broadcast()
	f.mu.Unlock()
}

func (f *GuardedFlasher) MaxConcurrent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxConcurrent
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (f *GuardedFlasher) acquireFlashSlot(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	// Wake waiter immediately if context is canceled while queued (Go 1.20 compatible).
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			f.mu.Lock()
			f.slotCond.Broadcast()
			f.mu.Unlock()
		case <-done:
		}
	}()

	for f.activeFlashes >= f.maxConcurrent {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		f.slotCond.Wait()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.activeFlashes++
	return nil
}

func (f *GuardedFlasher) releaseFlashSlot() {
	f.mu.Lock()
	if f.activeFlashes > 0 {
		f.activeFlashes--
	}
	f.slotCond.Signal()
	f.mu.Unlock()
}

func (f *GuardedFlasher) lockPort(port string) func() {
	key := strings.ToLower(strings.TrimSpace(port))
	f.mu.Lock()
	pm := f.portLocks[key]
	if pm == nil {
		pm = &sync.Mutex{}
		f.portLocks[key] = pm
	}
	f.mu.Unlock()
	pm.Lock()
	return pm.Unlock
}

// scanCRorLF splits esptool output on both \r and \n so v5.x rich progress bars stream live 1%..100%.
func scanCRorLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (f *GuardedFlasher) run(parent context.Context, args []string, timeout time.Duration, onLine func(string)) (int, string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, f.Runner.ExePath, args...)
	configureCommand(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return -1, "", &UsbTransportError{Msg: err.Error()}
	}
	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		return -1, "", &UsbTransportError{Msg: err.Error()}
	}

	var sb strings.Builder
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
	sc.Split(scanCRorLF)
	for sc.Scan() {
		line := sc.Text()
		if line != "" {
			sb.WriteString(line)
			sb.WriteByte('\n')
			if onLine != nil {
				onLine(line)
			}
		}
	}
	if serr := sc.Err(); serr != nil && !errors.Is(serr, io.EOF) {
		sb.WriteString(serr.Error())
	}

	waitErr := cmd.Wait()
	out := sb.String()
	if parent.Err() != nil {
		return -1, out, parent.Err()
	}
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	rc := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			rc = exitErr.ExitCode()
		} else {
			rc = -1
		}
	}
	if rc != 0 && IsTransportFailure(out, timedOut) {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = "esptool transport error"
		}
		return rc, out, &UsbTransportError{Msg: msg}
	}
	return rc, out, nil
}

func waitForPort(ctx context.Context, findPort func() string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if p := findPort(); p != "" {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
	return "", &DeviceDisconnectedError{Msg: "设备已断开或未找到对应 USB 串口，已自动停止烧录"}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (f *GuardedFlasher) ProbeAndVerify(ctx context.Context, expectedMAC string, findPort func() string, logs *[]string) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		port, err := waitForPort(ctx, findPort, 4500*time.Millisecond)
		if err != nil {
			return "", err
		}
		unlock := f.lockPort(port)
		rc, out, runErr := f.run(ctx, []string{
			"--chip", "esp32s3",
			"--port", port,
			"--before", f.Runner.optVal("default_reset"),
			"--after", f.Runner.optVal("no_reset"),
			f.Runner.cmdName("flash_id"),
		}, 35*time.Second, nil)
		unlock()
		*logs = append(*logs, fmt.Sprintf("[probe #%d port=%s rc=%d]\n%s\n", attempt+1, port, rc, out))
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if runErr != nil {
			lastErr = runErr
			if err := sleepCtx(ctx, time.Duration(350+attempt*250)*time.Millisecond); err != nil {
				return "", err
			}
			continue
		}
		if rc != 0 {
			return "", fmt.Errorf("flash_id failed (rc=%d)", rc)
		}
		actualMAC := ParseMACFromLog(out)
		if actualMAC != expectedMAC {
			return "", &FlashIdentityError{
				Msg: fmt.Sprintf("芯片 MAC (%s) 与接入 USB 设备 (%s) 不一致，已中止烧录", actualMAC, expectedMAC),
			}
		}
		if !Detects16MBFlash(out) {
			return "", &FlashIdentityError{Msg: "未检测到 16 MiB Flash，已中止烧录"}
		}
		return port, nil
	}
	if findPort() == "" {
		return "", &DeviceDisconnectedError{Msg: "探测阶段设备已拔出，已自动停止"}
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", &UsbTransportError{Msg: "无法连接 ESP32-S3 芯片"}
}

func (f *GuardedFlasher) MatchesInstalled(ctx context.Context, port, expectedMAC string, baud int, pkg *pkgbundle.FactoryPackage, logs *[]string) bool {
	args := []string{
		"--chip", "esp32s3",
		"--port", port,
		"--baud", strconv.Itoa(baud),
		"--before", f.Runner.optVal("no_reset"),
		"--after", f.Runner.optVal("no_reset"),
		f.Runner.cmdName("verify_flash"),
	}
	for _, img := range pkg.Images {
		args = append(args, fmt.Sprintf("0x%x", img.Offset), img.Path)
	}
	unlock := f.lockPort(port)
	rc, out, err := f.run(ctx, args, 60*time.Second, nil)
	unlock()
	*logs = append(*logs, fmt.Sprintf("[verify_flash port=%s baud=%d rc=%d]\n%s\n", port, baud, rc, out))
	if err != nil || rc != 0 {
		return false
	}
	if mac := ParseMACFromLog(out); mac != "" && mac != expectedMAC {
		return false
	}
	return strings.Contains(strings.ToLower(out), "verify complete")
}

func (f *GuardedFlasher) WriteAllImages(ctx context.Context, port, expectedMAC string, baud int, retryCount int, pkg *pkgbundle.FactoryPackage, findPort func() string, logs *[]string, progress ProgressFunc) error {
	args := []string{
		"--chip", "esp32s3",
		"--port", port,
		"--baud", strconv.Itoa(baud),
		"--before", f.Runner.optVal("no_reset"),
		"--after", f.Runner.optVal("no_reset"),
		f.Runner.cmdName("write_flash"),
		"--flash_mode", "dio",
		"--flash_freq", "80m",
		"--flash_size", "16MB",
	}
	if f.Runner.V5Style {
		args = []string{
			"--chip", "esp32s3",
			"--port", port,
			"--baud", strconv.Itoa(baud),
			"--before", "no-reset",
			"--after", "no-reset",
			"write-flash",
			"--flash-mode", "dio",
			"--flash-freq", "80m",
			"--flash-size", "16MB",
		}
	}
	var totalBytes int64
	for _, img := range pkg.Images {
		args = append(args, fmt.Sprintf("0x%x", img.Offset), img.Path)
		totalBytes += img.Size
	}

	writtenFiles := 0
	currentPct := 0
	onLine := func(line string) {
		if strings.Contains(line, "Hash of data verified.") {
			writtenFiles++
		}
		if m := pctRe.FindStringSubmatch(line); len(m) >= 2 && progress != nil {
			filePct, _ := strconv.ParseFloat(m[1], 64)
			overall := int((float64(writtenFiles) + filePct/100.0) / float64(maxInt(1, len(pkg.Images))) * 100.0)
			if overall > 99 {
				overall = 99
			}
			if overall > currentPct {
				currentPct = overall
				prefix := ""
				if retryCount > 0 {
					prefix = fmt.Sprintf("Hub重试#%d · ", retryCount)
				}
				progress(ProgressInfo{
					Message:    fmt.Sprintf("%s正在烧录 (%d/%d) %d%% @ %d", prefix, minInt(writtenFiles+1, len(pkg.Images)), len(pkg.Images), overall, baud),
					Percent:    overall,
					RetryCount: retryCount,
					Baud:       baud,
				})
			}
		}
	}

	if progress != nil {
		progress(ProgressInfo{
			Message:    fmt.Sprintf("开始写入 %d 个镜像 (%d KiB @ %d bps)", len(pkg.Images), totalBytes/1024, baud),
			Percent:    1,
			RetryCount: retryCount,
			Baud:       baud,
		})
	}
	// Watch for physical USB unplug while esptool is streaming so hung Windows/macOS CDC drivers
	// are terminated cleanly in ~2.5s instead of waiting for the 180s timeout.
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	unplugged := false
	var unplugMu sync.Mutex
	var stopWatch chan struct{}
	if findPort != nil {
		stopWatch = make(chan struct{})
		go func() {
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			missingTicks := 0
			for {
				select {
				case <-stopWatch:
					return
				case <-runCtx.Done():
					return
				case <-ticker.C:
					if findPort() == "" {
						missingTicks++
						if missingTicks >= 10 { // >= 2.5s continuous physical absence
							unplugMu.Lock()
							unplugged = true
							unplugMu.Unlock()
							runCancel()
							return
						}
					} else {
						missingTicks = 0
					}
				}
			}
		}()
	}

	unlock := f.lockPort(port)
	rc, out, runErr := f.run(runCtx, args, 180*time.Second, onLine)
	unlock()
	if stopWatch != nil {
		close(stopWatch)
	}
	*logs = append(*logs, fmt.Sprintf("[write_flash port=%s baud=%d rc=%d]\n%s\n", port, baud, rc, out))
	unplugMu.Lock()
	wasUnplugged := unplugged
	unplugMu.Unlock()
	if wasUnplugged && ctx.Err() == nil {
		return &DeviceDisconnectedError{Msg: "烧录过程中设备已拔出，已自动停止（重插将自动续刷）"}
	}
	if runErr != nil {
		return runErr
	}
	if rc != 0 {
		return fmt.Errorf("write_flash failed (rc=%d)", rc)
	}
	if mac := ParseMACFromLog(out); mac != "" && mac != expectedMAC {
		return &FlashIdentityError{Msg: "烧录回执中的芯片 MAC 与目标不一致"}
	}
	verified := len(verifyOkRe.FindAllStringIndex(out, -1))
	if verified != len(pkg.Images) {
		return &UsbTransportError{Msg: fmt.Sprintf("镜像校验回执不完整 (%d/%d)", verified, len(pkg.Images))}
	}
	if progress != nil {
		progress(ProgressInfo{
			Message:    fmt.Sprintf("%d 个镜像烧录并校验完成", len(pkg.Images)),
			Percent:    100,
			RetryCount: retryCount,
			Baud:       baud,
		})
	}
	return nil
}

func (f *GuardedFlasher) WatchdogReset(ctx context.Context, port, expectedMAC string, logs *[]string) error {
	unlock := f.lockPort(port)
	rc, out, runErr := f.run(ctx, []string{
		"--chip", "esp32s3",
		"--port", port,
		"--no-stub",
		"--before", f.Runner.optVal("no_reset"),
		"--after", f.Runner.optVal("watchdog_reset"),
		f.Runner.cmdName("read_mac"),
	}, 35*time.Second, nil)
	unlock()
	*logs = append(*logs, fmt.Sprintf("[watchdog_reset port=%s rc=%d]\n%s\n", port, rc, out))
	if runErr != nil {
		return runErr
	}
	if rc != 0 {
		return fmt.Errorf("watchdog_reset failed (rc=%d)", rc)
	}
	if actual := ParseMACFromLog(out); actual != "" && actual != expectedMAC {
		return &FlashIdentityError{Msg: fmt.Sprintf("重启阶段芯片 MAC 不一致 (%s != %s)", actual, expectedMAC)}
	}
	return nil
}

// Provision executes full guarded provisioning with concurrency limiting, USB-hub baud step-down,
// instant cancelation, and fast disconnect detection.
func (f *GuardedFlasher) Provision(
	ctx context.Context,
	expectedMAC string,
	pkg *pkgbundle.FactoryPackage,
	inspectExisting bool,
	findPort func() string,
	logs *[]string,
	progress ProgressFunc,
) (ProvisionResult, error) {
	if progress != nil {
		progress(ProgressInfo{Message: "排队等待并行烧录槽位…", Percent: 0, Baud: f.Baud})
	}
	if err := f.acquireFlashSlot(ctx); err != nil {
		return ProvisionResult{}, err
	}
	defer f.releaseFlashSlot()

	bauds := BaudSchedule(f.Baud)
	var lastErr error
	for retry := 0; retry < len(bauds); retry++ {
		baud := bauds[retry]
		if ctx.Err() != nil {
			return ProvisionResult{}, ctx.Err()
		}
		if progress != nil {
			msg := "正在探测设备芯片与 16 MiB Flash…"
			if retry > 0 {
				msg = fmt.Sprintf("USB Hub 自动降速重试 #%d (%d bps)…", retry, baud)
			}
			progress(ProgressInfo{Message: msg, Percent: 0, RetryCount: retry, Baud: baud})
		}

		port, err := f.ProbeAndVerify(ctx, expectedMAC, findPort, logs)
		if err != nil {
			var te *UsbTransportError
			if errors.As(err, &te) && retry+1 < len(bauds) {
				lastErr = err
				if findPort() == "" {
					return ProvisionResult{}, &DeviceDisconnectedError{Msg: "烧录探测阶段设备已拔出，自动停止"}
				}
				if serr := sleepCtx(ctx, time.Duration(retry+1)*900*time.Millisecond); serr != nil {
					return ProvisionResult{}, serr
				}
				continue
			}
			return ProvisionResult{}, err
		}

		action := "reflashed"
		if inspectExisting {
			action = "installed"
		}
		skipWrite := false
		if inspectExisting {
			if progress != nil {
				progress(ProgressInfo{Message: "校验设备是否已是当前出厂包…", Percent: 5, RetryCount: retry, Baud: baud})
			}
			if f.MatchesInstalled(ctx, port, expectedMAC, baud, pkg, logs) {
				action = "verified"
				skipWrite = true
			}
		}

		if !skipWrite {
			if err := f.WriteAllImages(ctx, port, expectedMAC, baud, retry, pkg, findPort, logs, progress); err != nil {
				var te *UsbTransportError
				if errors.As(err, &te) && retry+1 < len(bauds) {
					lastErr = err
					// Fast auto-stop if physically unplugged instead of looping blindly.
					if serr := sleepCtx(ctx, 1200*time.Millisecond); serr != nil {
						return ProvisionResult{}, serr
					}
					if findPort() == "" {
						return ProvisionResult{}, &DeviceDisconnectedError{Msg: "烧录过程中设备被拔出，已自动停止（重插将自动续刷）"}
					}
					continue
				}
				return ProvisionResult{}, err
			}
		}

		if progress != nil {
			progress(ProgressInfo{Message: "触发看门狗重启进入工测…", Percent: 100, RetryCount: retry, Baud: baud})
		}
		if err := f.WatchdogReset(ctx, port, expectedMAC, logs); err != nil {
			var te *UsbTransportError
			if errors.As(err, &te) && retry+1 < len(bauds) {
				lastErr = err
				if serr := sleepCtx(ctx, 800*time.Millisecond); serr != nil {
					return ProvisionResult{}, serr
				}
				continue
			}
			return ProvisionResult{}, err
		}
		return ProvisionResult{
			Action:   action,
			LastPort: port,
			Retries:  retry,
			BaudUsed: baud,
		}, nil
	}
	return ProvisionResult{}, &UsbTransportError{Msg: fmt.Sprintf("烧录失败（已自动重试 %d 次）: %v", len(bauds), lastErr)}
}
