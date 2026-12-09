//go:build windows

package serialport

import (
	"fmt"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	modKernel32            = syscall.NewLazyDLL("kernel32.dll")
	procGetCommState       = modKernel32.NewProc("GetCommState")
	procSetCommState       = modKernel32.NewProc("SetCommState")
	procSetCommTimeouts    = modKernel32.NewProc("SetCommTimeouts")
	procEscapeCommFunction = modKernel32.NewProc("EscapeCommFunction")
	procPurgeComm          = modKernel32.NewProc("PurgeComm")
)

const (
	clrdtr          = 6
	clrrts          = 4
	purgeRxClear    = 0x0008
	purgeTxClear    = 0x0004
	dcbBinaryBit    = 1 << 0
	dcbDtrMask      = 0x3 << 4
	dcbRtsMask      = 0x3 << 12
	dcbOutxCtsFlow  = 1 << 2
	dcbOutxDsrFlow  = 1 << 3
	dcbDsrSens      = 1 << 6
	dcbOutX         = 1 << 8
	dcbInX          = 1 << 9
)

type winDCB struct {
	DCBlength uint32
	BaudRate  uint32
	Flags     uint32
	WReserved uint16
	XonLim    uint16
	XoffLim   uint16
	ByteSize  byte
	Parity    byte
	StopBits  byte
	XonChar   byte
	XoffChar  byte
	ErrorChar byte
	EofChar   byte
	EvtChar   byte
	WReserved1 uint16
}

type winCommTimeouts struct {
	ReadIntervalTimeout         uint32
	ReadTotalTimeoutMultiplier  uint32
	ReadTotalTimeoutConstant    uint32
	WriteTotalTimeoutMultiplier uint32
	WriteTotalTimeoutConstant   uint32
}

type winPort struct {
	h             syscall.Handle
	lastTimeoutMs uint32
}

// Open opens a Windows COMx port with DTR=DISABLE and RTS=DISABLE so ESP32-S3 never resets.
func Open(portName string, baudrate int) (Port, error) {
	devPath := portName
	if !strings.HasPrefix(devPath, `\\.\`) {
		devPath = `\\.\` + devPath
	}
	p16, err := syscall.UTF16PtrFromString(devPath)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(
		p16,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("CreateFile %s: %w", portName, err)
	}

	var dcb winDCB
	dcb.DCBlength = uint32(unsafe.Sizeof(dcb))
	if r1, _, e1 := procGetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&dcb))); r1 == 0 {
		_ = syscall.CloseHandle(h)
		return nil, fmt.Errorf("GetCommState %s: %w", portName, e1)
	}

	if baudrate <= 0 {
		baudrate = 115200
	}
	dcb.BaudRate = uint32(baudrate)
	dcb.ByteSize = 8
	dcb.Parity = 0
	dcb.StopBits = 0
	dcb.Flags &^= (dcbDtrMask | dcbRtsMask | dcbOutxCtsFlow | dcbOutxDsrFlow | dcbDsrSens | dcbOutX | dcbInX)
	dcb.Flags |= dcbBinaryBit

	if r1, _, e1 := procSetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&dcb))); r1 == 0 {
		_ = syscall.CloseHandle(h)
		return nil, fmt.Errorf("SetCommState %s: %w", portName, e1)
	}
	_, _, _ = procEscapeCommFunction.Call(uintptr(h), clrdtr)
	_, _, _ = procEscapeCommFunction.Call(uintptr(h), clrrts)

	timeouts := winCommTimeouts{
		ReadIntervalTimeout:         20,
		ReadTotalTimeoutMultiplier:  0,
		ReadTotalTimeoutConstant:    80,
		WriteTotalTimeoutMultiplier: 0,
		WriteTotalTimeoutConstant:   500,
	}
	_, _, _ = procSetCommTimeouts.Call(uintptr(h), uintptr(unsafe.Pointer(&timeouts)))
	_, _, _ = procPurgeComm.Call(uintptr(h), purgeRxClear|purgeTxClear)

	return &winPort{h: h, lastTimeoutMs: 80}, nil
}

func (p *winPort) Write(data []byte) error {
	if p.h == syscall.InvalidHandle {
		return syscall.EBADF
	}
	for len(data) > 0 {
		var written uint32
		if err := syscall.WriteFile(p.h, data, &written, nil); err != nil {
			return err
		}
		if written == 0 {
			return syscall.ETIMEDOUT
		}
		data = data[written:]
	}
	return nil
}

func (p *winPort) Read(buf []byte, timeout time.Duration) (int, error) {
	if p.h == syscall.InvalidHandle {
		return 0, syscall.EBADF
	}
	if timeout > 0 {
		ms := uint32(timeout.Milliseconds())
		if ms < 10 {
			ms = 10
		}
		if ms != p.lastTimeoutMs {
			timeouts := winCommTimeouts{
				ReadIntervalTimeout:       20,
				ReadTotalTimeoutConstant:  ms,
				WriteTotalTimeoutConstant: 500,
			}
			_, _, _ = procSetCommTimeouts.Call(uintptr(p.h), uintptr(unsafe.Pointer(&timeouts)))
			p.lastTimeoutMs = ms
		}
	}
	var n uint32
	if err := syscall.ReadFile(p.h, buf, &n, nil); err != nil {
		return 0, err
	}
	return int(n), nil
}

func (p *winPort) Close() error {
	if p.h == syscall.InvalidHandle {
		return nil
	}
	h := p.h
	p.h = syscall.InvalidHandle
	return syscall.CloseHandle(h)
}
