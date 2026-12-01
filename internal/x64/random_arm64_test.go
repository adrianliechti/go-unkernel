package x64

import "testing"

// The translator has two ways to do what newer processors have instructions
// for: the flags one at a time, the flags of a comparison of floating-point
// numbers, and floating point with the NaNs of x86-64. A host that has the
// instructions runs the other way here.
func TestRandomProgramsBaseline(t *testing.T) {
	if !hostFlagM && !hostFlagM2 && !hostAFP {
		t.Skip("the host is the baseline")
	}
	defer func(m, m2, afp bool) { hostFlagM, hostFlagM2, hostAFP = m, m2, afp }(hostFlagM, hostFlagM2, hostAFP)
	hostFlagM, hostFlagM2, hostAFP = false, false, false
	randomPrograms(t, 3000)
}
