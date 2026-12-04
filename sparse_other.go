//go:build !windows

package roomette

import "os"

// markSparse has nothing to do: on these hosts what a file does not have
// written takes no space without being asked.
func markSparse(*os.File) {}
