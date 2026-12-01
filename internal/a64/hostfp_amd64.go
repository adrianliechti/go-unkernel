package a64

// hostRunsFPCR: translated floating point on x86-64 checks FPCR itself, and
// leaves the instruction to the reference unless it is 0.
func hostRunsFPCR(uint32) bool { return true }
