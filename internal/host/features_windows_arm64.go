package host

// arm64Features asks Windows, which tells of the atomics:
// PF_ARM_V81_ATOMIC_INSTRUCTIONS_AVAILABLE. Translated code does without
// the rest.
func arm64Features() ARM64Features {
	r, _, _ := procIsProcessorFeaturePresent.Call(34)
	return ARM64Features{LSE: r != 0}
}
