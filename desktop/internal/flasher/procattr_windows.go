//go:build windows

package flasher

import (
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

const createNoWindow = 0x08000000

// configureCommand hides any console window and tears down the entire esptool.exe
// process tree (PyInstaller bootloader + child Python process) on cancel/timeout so COMx releases immediately.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		kill := exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		kill.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindow,
		}
		_ = kill.Run()
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 2 * time.Second
}
