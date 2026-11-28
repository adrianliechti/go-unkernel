//go:build arm64 || amd64

package jitmem

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                      = windows.NewLazySystemDLL("kernel32.dll")
	procFlushInstructionCache     = kernel32.NewProc("FlushInstructionCache")
	procIsProcessorFeaturePresent = kernel32.NewProc("IsProcessorFeaturePresent")
)

// PF_ARM_V81_ATOMIC_INSTRUCTIONS_AVAILABLE
var HostLSE = func() bool {
	r, _, _ := procIsProcessorFeaturePresent.Call(34)
	return r != 0
}()

func Map(size int) ([]byte, error) {
	p, err := windows.VirtualAlloc(0, uintptr(size), windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_EXECUTE_READWRITE)
	if err != nil {
		return nil, err
	}
	// The address is not Go's memory, so it is converted without vet's
	// check for pointers kept in integers.
	return unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), size), nil
}

func Unmap(b []byte) {
	windows.VirtualFree(uintptr(unsafe.Pointer(&b[0])), 0, windows.MEM_RELEASE)
}

func BeginWrite() {}

func EndWrite(p unsafe.Pointer, n int) {
	procFlushInstructionCache.Call(uintptr(windows.CurrentProcess()), uintptr(p), uintptr(n))
}

// Reserve takes size bytes of address space that nothing can read or write
// yet, Commit makes a whole number of pages of it usable, and Release gives
// a reservation back. A page that is only reserved costs no memory, and an
// access to it faults.
func Reserve(size uint64) ([]byte, error) {
	p, err := windows.VirtualAlloc(0, uintptr(size), windows.MEM_RESERVE, windows.PAGE_NOACCESS)
	if err != nil {
		return nil, err
	}
	return unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), size), nil
}

func Commit(b []byte) error {
	_, err := windows.VirtualAlloc(uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), windows.MEM_COMMIT, windows.PAGE_READWRITE)
	return err
}

func Release(b []byte) {
	windows.VirtualFree(uintptr(unsafe.Pointer(&b[0])), 0, windows.MEM_RELEASE)
}
