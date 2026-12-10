package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"nullperator-factory-tool/internal/assets"
	"nullperator-factory-tool/internal/eventlog"
	"nullperator-factory-tool/internal/flasher"
	"nullperator-factory-tool/internal/protocol"
	"nullperator-factory-tool/internal/webui"
	"nullperator-factory-tool/internal/worker"
)

var appVersion = "1.3.0"

func defaultDataRoot() string {
	if runtime.GOOS == "windows" {
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "NullPeratorFactoryTool")
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if runtime.GOOS == "darwin" {
			return filepath.Join(home, "Library", "Application Support", "NullPeratorFactoryTool")
		}
		return filepath.Join(home, ".local", "share", "NullPeratorFactoryTool")
	}
	return "."
}

func pingExistingInstance(host string, port int) (string, bool) {
	url := fmt.Sprintf("http://%s:%d/", host, port)
	client := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := client.Get(url + "api/ping")
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var body struct {
		OK  bool   `json:"ok"`
		App string `json:"app"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) == nil && body.OK && body.App == "nullperator-factory-tool" {
		return url, true
	}
	return "", false
}

func runSelfTest(outPath string, resolved *assets.Resolved, runner *flasher.Runner) error {
	pkg := resolved.Package
	report := map[string]any{
		"ok":               true,
		"platform":         fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		"firmware":         pkg.Manifest.Firmware,
		"board":            pkg.Manifest.Board,
		"launcher_version": pkg.Manifest.LauncherRelease.Version,
		"product_version":  pkg.Manifest.ProductRelease.Version,
		"image_count":      len(pkg.Images),
		"tests":            pkg.Manifest.Tests,
		"finish_keys":      pkg.Manifest.FinishKeys,
		"esptool_path":     runner.ExePath,
		"esptool_v5":       runner.V5Style,
		"package_sha256":   pkg.PackageHash,
	}
	raw, _ := json.MarshalIndent(report, "", "  ")
	if outPath != "" {
		if err := os.WriteFile(outPath, append(raw, '\n'), 0o644); err != nil {
			return err
		}
	}
	fmt.Println(string(raw))
	return nil
}

func main() {
	pkgFlag := flag.String("package", "", "覆盖内置出厂镜像包 ZIP 路径")
	esptoolFlag := flag.String("esptool", "", "覆盖内置 esptool 可执行文件路径")
	modeFlag := flag.String("mode", "auto", "启动模式: auto / reflash / connect")
	hostFlag := flag.String("host", "127.0.0.1", "监听地址")
	portFlag := flag.Int("port", 18765, "监听端口")
	baudFlag := flag.Int("baud", 921600, "esptool 起始烧录波特率（Hub异常时自动降速 460800 -> 230400）")
	maxConcFlag := flag.Int("max-concurrent", 4, "USB Hub 最大并发烧录台数 (1..16)")
	dataFlag := flag.String("data-dir", "", "日志与报告持久化根目录")
	noBrowser := flag.Bool("no-browser", false, "不自动打开浏览器")
	noAutoStart := flag.Bool("no-auto-start", false, "启动后不立即自动监听 USB")
	selfTest := flag.String("self-test", "", "执行离线自检并将结果写入指定文件（或 '-' 输出到控制台）")
	flag.Parse()

	if *selfTest == "" {
		if existingURL, ok := pingExistingInstance(*hostFlag, *portFlag); ok {
			if !*noBrowser {
				webui.OpenBrowser(existingURL)
			}
			return
		}
	}

	resolved, err := assets.Resolve(*pkgFlag, *esptoolFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "启动失败: %v\n", err)
		os.Exit(1)
	}
	defer resolved.Close()

	runner, err := flasher.DetectRunner(resolved.EsptoolPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "esptool 初始化失败: %v\n", err)
		os.Exit(1)
	}

	if *selfTest != "" {
		out := *selfTest
		if out == "-" {
			out = ""
		}
		if err := runSelfTest(out, resolved, runner); err != nil {
			fmt.Fprintf(os.Stderr, "自检失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	dataRoot := *dataFlag
	if dataRoot == "" {
		dataRoot = defaultDataRoot()
	}
	logStore, err := eventlog.New(filepath.Join(dataRoot, "Logs"), 600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "日志目录初始化失败: %v\n", err)
		os.Exit(1)
	}
	reports, err := protocol.NewReportWriter(filepath.Join(dataRoot, "Reports"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "报告目录初始化失败: %v\n", err)
		os.Exit(1)
	}

	fl := flasher.New(runner, *baudFlag)
	fl.SetMaxConcurrent(*maxConcFlag)
	ctrl := worker.NewBatchController(resolved.Package, fl, reports, logStore)

	quitCh := make(chan struct{}, 1)
	srv := webui.New(ctrl, func() {
		select {
		case quitCh <- struct{}{}:
		default:
		}
	}, dataRoot, appVersion)
	url, err := srv.Start(*hostFlag, *portFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Web 工位启动失败: %v\n", err)
		os.Exit(1)
	}
	defer srv.Close()

	logStore.Record("STATION", "", fmt.Sprintf("NullPerator 工厂工具已启动 (%s/%s) %s · 工测 v%s",
		runtime.GOOS, runtime.GOARCH, url, resolved.Package.Manifest.Firmware), nil)
	fmt.Printf("NullPerator 工厂烧录工具已启动: %s\n日志目录: %s\n报告目录: %s\n", url, logStore.Dir, reports.Dir)

	if !*noAutoStart {
		ctrl.StartBatch(*modeFlag)
	}
	if !*noBrowser {
		go func() {
			time.Sleep(250 * time.Millisecond)
			webui.OpenBrowser(url)
		}()
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sigCh:
	case <-quitCh:
	}

	logStore.Record("STATION", "", "NullPerator 工厂工具正常退出", nil)
	ctrl.Shutdown()
}
