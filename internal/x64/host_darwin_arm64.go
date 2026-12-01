package x64

import "golang.org/x/sys/unix"

// hostFeatures says what the processor has beyond ARMv8.0 of what
// translated code uses. Every Apple silicon Mac has the flag instructions
// of ARMv8.4 and ARMv8.5; the floating point that behaves as x86-64's does
// came with the M2.
func hostFeatures() (flagM, flagM2, afp bool) {
	v, err := unix.SysctlUint32("hw.optional.arm.FEAT_AFP")
	return true, true, err == nil && v != 0
}
