//go:build !darwin && !linux

package x64

// Not known here: translated code does without the newer instructions.
func hostFeatures() (flagM, flagM2, afp bool) { return }
