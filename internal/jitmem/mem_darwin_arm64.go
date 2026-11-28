package jitmem

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// macOS on Apple silicon maps memory writable or executable, never both. A
// MAP_JIT mapping is one or the other for each thread, switched by
// pthread_jit_write_protect_np, which costs no system call.

//go:cgo_import_dynamic libc_pthread_jit_write_protect_np pthread_jit_write_protect_np "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_sys_icache_invalidate sys_icache_invalidate "/usr/lib/libSystem.B.dylib"

var (
	jitWriteProtectAddr  uintptr
	icacheInvalidateAddr uintptr
)

//go:linkname syscall_rawSyscall syscall.rawSyscall
func syscall_rawSyscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err unix.Errno)

func Map(size int) ([]byte, error) {
	return unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANON|unix.MAP_JIT)
}

func Unmap(b []byte) { unix.Munmap(b) }

// BeginWrite makes the code writable for this thread, which then cannot run
// it; EndWrite makes [p, p+n) runnable again. The goroutine stays on its
// thread in between.
func BeginWrite() {
	runtime.LockOSThread()
	syscall_rawSyscall(jitWriteProtectAddr, 0, 0, 0)
}

func EndWrite(p unsafe.Pointer, n int) {
	syscall_rawSyscall(jitWriteProtectAddr, 1, 0, 0)
	syscall_rawSyscall(icacheInvalidateAddr, uintptr(p), uintptr(n), 0)
	runtime.UnlockOSThread()
}

// Every Apple silicon processor has the atomic instructions of ARMv8.1.
const HostLSE = true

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
