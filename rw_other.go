//go:build !linux && !darwin && !windows

package roomette

import "os"

// readv reads bufs from f at off, and zeroes what lies past the end of f.
func readv(f *os.File, bufs [][]byte, off int64) error { return readAll(f, bufs, off) }

// writev writes bufs to f at off.
func writev(f *os.File, bufs [][]byte, off int64) error {
	for _, b := range bufs {
		if _, err := f.WriteAt(b, off); err != nil {
			return err
		}
		off += int64(len(b))
	}
	return nil
}
