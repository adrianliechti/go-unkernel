package roomette

import (
	"os"

	"golang.org/x/sys/unix"
)

// os.File.Sync is F_FULLFSYNC on macOS. F_BARRIERFSYNC writes the file out
// and orders it before later writes without waiting for the drive to empty
// its cache.
func syncFile(f *os.File, mode SyncMode) error {
	switch mode {
	case SyncNone:
		return nil
	case SyncOrdered:
		conn, err := f.SyscallConn()
		if err != nil {
			return err
		}
		var barrier error
		err = conn.Control(func(fd uintptr) {
			_, barrier = unix.FcntlInt(fd, unix.F_BARRIERFSYNC, 0)
		})
		if err == nil && barrier == nil {
			return nil
		}
		// Not every file system has barriers.
	}
	return f.Sync()
}
