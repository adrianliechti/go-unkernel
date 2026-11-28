package jitmem

import (
	"unsafe"

	"golang.org/x/sys/cpu"
	"golang.org/x/sys/unix"
)

// Linux maps memory writable and executable at once, unless a security
// policy forbids it; mapCode then fails and the engine is not used.

var HostLSE = cpu.ARM64.HasATOMICS

func Map(size int) ([]byte, error) {
	return unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANON)
}

func Unmap(b []byte) { unix.Munmap(b) }

func BeginWrite() {}

func EndWrite(p unsafe.Pointer, n int) { flushICache(uintptr(p), uintptr(n)) }

// flushICache makes the processor fetch [start, start+n) again.
func flushICache(start, n uintptr)

const reserveFlags = unix.MAP_PRIVATE | unix.MAP_ANON | unix.MAP_NORESERVE

// Reserve takes size bytes of address space that nothing can read or write
// yet, Commit makes a whole number of pages of it usable, and Release gives
// a reservation back. A page that is only reserved costs no memory, and an
// access to it faults.
func Reserve(size uint64) ([]byte, error) {
	return unix.Mmap(-1, 0, int(size), unix.PROT_NONE, reserveFlags)
}

func Commit(b []byte) error { return unix.Mprotect(b, unix.PROT_READ|unix.PROT_WRITE) }

func Release(b []byte) { unix.Munmap(b) }
