// Package serialport provides glitch-free USB-Serial/JTAG transport that never pulses DTR/RTS reset on ESP32-S3.
package serialport

import "time"

type Port interface {
	Read(buf []byte, timeout time.Duration) (int, error)
	Write(data []byte) error
	Close() error
}
