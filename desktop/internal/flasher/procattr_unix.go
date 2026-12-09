//go:build !windows

package flasher

import (
	"os/exec"
	"syscall"
	"time"
)

// configureCommand puts esptool in its own process group so context cancellation kills
// both the PyInstaller launcher and its child Python worker immediately, releasing the serial port.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Negative PID signals the entire process group created by Setpgid.
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}
