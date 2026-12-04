//go:build !darwin && !linux && !windows

package roomette

import "os"

// A sync on these hosts already reaches the drive, and they have nothing
// cheaper that keeps writes ordered.
func syncFile(f *os.File, mode SyncMode) error {
	if mode == SyncNone {
		return nil
	}
	return f.Sync()
}
