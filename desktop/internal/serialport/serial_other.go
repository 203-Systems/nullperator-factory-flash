//go:build !darwin && !windows

package serialport

import "errors"

func Open(path string, baudrate int) (Port, error) {
	return nil, errors.New("serial transport not implemented on this OS")
}
