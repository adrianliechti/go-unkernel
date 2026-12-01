package x64

import "testing"

// fpBaseline has the translator do without the host's FlagM, FlagM2 and
// alternate floating point for the rest of the test.
func fpBaseline(t *testing.T) {
	m, m2, afp := hostFlagM, hostFlagM2, hostAFP
	hostFlagM, hostFlagM2, hostAFP = false, false, false
	t.Cleanup(func() { hostFlagM, hostFlagM2, hostAFP = m, m2, afp })
}
