//go:build !darwin && !windows

package usb

func Scan(productVid, productPid int) Snapshot {
	return Snapshot{ProductMACs: map[string]bool{}}
}
