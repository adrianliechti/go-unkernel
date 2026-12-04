package host

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// On Intel a MAP_JIT mapping is writable and executable at once.
func MapCode(size int) ([]byte, error) {
	return unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANON|unix.MAP_JIT)
}

func UnmapCode(b []byte) { unix.Munmap(b) }

func BeginWrite()                  {}
func EndWrite(unsafe.Pointer, int) {}
