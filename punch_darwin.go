package roomette

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const canPunch = true

// fpunchhole is fpunchhole_t of <sys/fcntl.h>, the argument of F_PUNCHHOLE.
type fpunchhole struct {
	flags, reserved uint32
	offset, length  int64
}

// punchHole frees the blocks of f from off to off+n, which read as zeros
// after. F_PUNCHHOLE frees whole blocks of the file system; the parts of
// blocks at either end are written with zeros.
func punchHole(f *os.File, off, n int64) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	block := int64(4096)
	c.Control(func(fd uintptr) {
		var st unix.Statfs_t
		if unix.Fstatfs(int(fd), &st) == nil && st.Bsize > 0 && st.Bsize&(st.Bsize-1) == 0 {
			block = int64(st.Bsize)
		}
	})
	end := off + n
	a, b := (off+block-1)&^(block-1), end&^(block-1)
	if b <= a {
		return writeZeros(f, off, n)
	}
	if err := writeZeros(f, off, a-off); err != nil {
		return err
	}
	if err := writeZeros(f, b, end-b); err != nil {
		return err
	}
	hole := fpunchhole{offset: a, length: b - a}
	var punched error
	if err := c.Control(func(fd uintptr) {
		// F_PUNCHHOLE takes a pointer, as F_SETLK does; x/sys/unix has no
		// call of its own for it.
		punched = unix.FcntlFlock(fd, unix.F_PUNCHHOLE, (*unix.Flock_t)(unsafe.Pointer(&hole)))
	}); err != nil {
		return err
	}
	if errors.Is(punched, unix.ENOTSUP) || errors.Is(punched, unix.EOPNOTSUPP) || errors.Is(punched, unix.EINVAL) {
		return errNoPunch
	}
	return punched
}
