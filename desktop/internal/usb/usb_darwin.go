//go:build darwin

package usb

import (
	"context"
	"os"
	"os/exec"
	"time"
)

func Scan(productVid, productPid int) Snapshot {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ioreg", "-r", "-c", "IOUSBHostDevice", "-l", "-w", "0").Output()
	if err != nil {
		return Snapshot{ProductMACs: map[string]bool{}, ScanFailed: true}
	}
	snap := ParseDarwinIOReg(string(out), productVid, productPid)
	if len(snap.EspSerial) > 0 {
		live := snap.EspSerial[:0]
		for _, d := range snap.EspSerial {
			if _, statErr := os.Stat(d.Port); statErr == nil {
				live = append(live, d)
			}
		}
		snap.EspSerial = live
	}
	return snap
}
