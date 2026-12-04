//go:build (arm64 || amd64) && !darwin && !linux && !windows

package host

import (
	"errors"
	"unsafe"
)

func MapCode(int) ([]byte, error) {
	return nil, errors.New("host: no executable memory on this system")
}
func UnmapCode([]byte)             {}
func BeginWrite()                  {}
func EndWrite(unsafe.Pointer, int) {}
