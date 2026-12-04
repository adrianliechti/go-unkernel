package roomette

import (
	"os"

	"golang.org/x/sys/unix"
)

// A flush is fdatasync: what the guest wrote, and what it takes to find it
// again, reaches the drive, but not the file's times.
func syncFile(f *os.File, mode SyncMode) error {
	if mode == SyncNone {
		return nil
	}
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var synced error
	if err := c.Control(func(fd uintptr) {
		for {
			if synced = unix.Fdatasync(int(fd)); synced != unix.EINTR {
				return
			}
		}
	}); err != nil {
		return err
	}
	return synced
}
