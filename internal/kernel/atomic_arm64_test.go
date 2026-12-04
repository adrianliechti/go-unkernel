package kernel

import "github.com/adrianliechti/roomette/internal/host"

// The tests compile the atomic accesses both ways on a host that has the
// instructions of ARMv8.1.
func hostAtomicLSE() bool  { return host.ARM64.LSE }
func setAtomicLSE(on bool) { atomicLSE = on }
