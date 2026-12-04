//go:build arm64 || amd64

package host

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                      = windows.NewLazySystemDLL("kernel32.dll")
	procFlushInstructionCache     = kernel32.NewProc("FlushInstructionCache")
	procIsProcessorFeaturePresent = kernel32.NewProc("IsProcessorFeaturePresent")
)

func MapCode(size int) ([]byte, error) {
	p, err := windows.VirtualAlloc(0, uintptr(size), windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_EXECUTE_READWRITE)
	if err != nil {
		return nil, err
	}
	// The address is not Go's memory, so it is converted without vet's
	// check for pointers kept in integers.
	return unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), size), nil
}

func UnmapCode(b []byte) {
	windows.VirtualFree(uintptr(unsafe.Pointer(&b[0])), 0, windows.MEM_RELEASE)
}

func BeginWrite() {}

func EndWrite(p unsafe.Pointer, n int) {
	procFlushInstructionCache.Call(uintptr(windows.CurrentProcess()), uintptr(p), uintptr(n))
}
