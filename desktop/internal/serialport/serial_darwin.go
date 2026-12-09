//go:build darwin

package serialport

import (
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

type darwinPort struct {
	fd int
}

// Open opens a macOS /dev/cu.usbmodem* port with raw 115200 8N1, HUPCL cleared,
// and clears DTR|RTS atomically in a single TIOCMBIC ioctl so ESP32-S3 never sees DTR=0, RTS=1.
func Open(path string, baudrate int) (Port, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}

	var t syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCGETA, uintptr(unsafe.Pointer(&t))); errno != 0 {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("TIOCGETA %s: %w", path, errno)
	}

	t.Iflag = 0
	t.Oflag = 0
	const darwinCRTSCTS = 0x30000 // CCTS_OFLOW | CRTS_IFLOW
	t.Cflag = (t.Cflag &^ (syscall.CSIZE | syscall.PARENB | syscall.CSTOPB | syscall.HUPCL | darwinCRTSCTS)) |
		syscall.CS8 | syscall.CLOCAL | syscall.CREAD
	t.Lflag = 0
	speed := uint64(baudrate)
	if speed == 0 {
		speed = syscall.B115200
	}
	t.Ispeed = speed
	t.Ospeed = speed
	t.Cc[syscall.VMIN] = 0
	t.Cc[syscall.VTIME] = 0

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCSETA, uintptr(unsafe.Pointer(&t))); errno != 0 {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("TIOCSETA %s: %w", path, errno)
	}

	// Atomically clear DTR and RTS together so ESP32-S3 USB-Serial/JTAG never triggers USB_UART_CHIP_RESET.
	var bits uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCMGET, uintptr(unsafe.Pointer(&bits))); errno == 0 {
		both := bits & (syscall.TIOCM_DTR | syscall.TIOCM_RTS)
		if both != 0 {
			_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCMBIC, uintptr(unsafe.Pointer(&both)))
		}
	}

	return &darwinPort{fd: fd}, nil
}

func (p *darwinPort) Write(data []byte) error {
	if p.fd < 0 {
		return syscall.EBADF
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	written := 0
	for written < len(data) {
		n, err := syscall.Write(p.fd, data[written:])
		if n > 0 {
			written += n
			continue
		}
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
			if time.Now().After(deadline) {
				return errors.New("serial write timeout")
			}
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *darwinPort) Read(buf []byte, timeout time.Duration) (int, error) {
	if p.fd < 0 {
		return 0, syscall.EBADF
	}
	deadline := time.Now().Add(timeout)
	for {
		n, err := syscall.Read(p.fd, buf)
		if n > 0 {
			return n, nil
		}
		if n == 0 && err == nil {
			return 0, syscall.ENXIO
		}
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
			if time.Now().After(deadline) {
				return 0, nil
			}
			time.Sleep(8 * time.Millisecond)
			continue
		}
		return 0, err
	}
}

func (p *darwinPort) Close() error {
	if p.fd < 0 {
		return nil
	}
	fd := p.fd
	p.fd = -1
	return syscall.Close(fd)
}
