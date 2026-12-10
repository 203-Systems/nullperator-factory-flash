//go:build windows

package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// OpenBrowser launches a dedicated standalone Edge/Chrome --app desktop window on Windows,
// falling back to the default system browser on older machines (such as Windows 7).
func OpenBrowser(url string) {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe"),
	}
	profileDir := filepath.Join(os.TempDir(), "203-nullperator-flasher-window")
	_ = os.MkdirAll(profileDir, 0o755)
	for _, exe := range candidates {
		if exe == "" {
			continue
		}
		if st, err := os.Stat(exe); err == nil && !st.IsDir() {
			cmd := exec.Command(exe,
				"--app="+url,
				"--window-size=1180,820",
				"--user-data-dir="+profileDir,
				"--no-first-run",
				"--no-default-browser-check",
			)
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			if err := cmd.Start(); err == nil {
				return
			}
		}
	}
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

func OpenPath(dir string) {
	cmd := exec.Command("explorer", dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}
