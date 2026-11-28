//go:build !arm64 && !amd64

package unkernel

// There is no translator for this host, and no compiler for the kernel
// either (run_other.go).
func nativeAvailable() bool { return false }

func newNativeEngine(*native) nativeEngine { return nil }
