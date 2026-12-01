//go:build !darwin && !linux

package a64

// hostV86: not known here, so translated code copies none of them.
func hostV86() (h hostExt) { return }
