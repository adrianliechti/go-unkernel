//go:build !arm64 || (!darwin && !linux && !windows)

package host

// arm64Features: not an ARM64 processor, or not known here, so translated
// code does without the newer instructions.
func arm64Features() ARM64Features { return ARM64Features{} }
