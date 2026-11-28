package jitmem

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

const HostLSE = false // an AArch64 matter

// On Intel a MAP_JIT mapping is writable and executable at once.
func Map(size int) ([]byte, error) {
	return unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANON|unix.MAP_JIT)
}

func Unmap(b []byte) { unix.Munmap(b) }

func BeginWrite()                  {}
func EndWrite(unsafe.Pointer, int) {}

const reserveFlags = unix.MAP_PRIVATE | unix.MAP_ANON

// Reserve takes size bytes of address space that nothing can read or write
// yet, Commit makes a whole number of pages of it usable, and Release gives
// a reservation back. A page that is only reserved costs no memory, and an
// access to it faults.
func Reserve(size uint64) ([]byte, error) {
	return unix.Mmap(-1, 0, int(size), unix.PROT_NONE, reserveFlags)
}

func Commit(b []byte) error { return unix.Mprotect(b, unix.PROT_READ|unix.PROT_WRITE) }

func Release(b []byte) { unix.Munmap(b) }
