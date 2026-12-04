//go:build (darwin || linux) && (arm64 || amd64)

package host

import (
	"runtime"

	"golang.org/x/sys/unix"
)

// Reserve takes size bytes of address space that nothing can read or write
// yet, Commit makes a whole number of pages of it usable, and Release gives
// a reservation back. A page that is only reserved costs no memory, and an
// access to it faults.
func Reserve(size uint64) ([]byte, error) {
	flags := unix.MAP_PRIVATE | unix.MAP_ANON
	if runtime.GOOS == "linux" {
		flags |= unix.MAP_NORESERVE
	}
	return unix.Mmap(-1, 0, int(size), unix.PROT_NONE, flags)
}

func Commit(b []byte) error { return unix.Mprotect(b, unix.PROT_READ|unix.PROT_WRITE) }

func Release(b []byte) { unix.Munmap(b) }
