//go:build !windows

package webui

import (
	"os/exec"
	"runtime"
)

func OpenBrowser(url string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", url).Start()
		return
	}
	_ = exec.Command("xdg-open", url).Start()
}

func OpenPath(dir string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", dir).Start()
		return
	}
	_ = exec.Command("xdg-open", dir).Start()
}
