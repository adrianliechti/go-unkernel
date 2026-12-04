package a64

// withoutLSE has the translator use the host's exclusives where it would
// use its compare and swap, and returns what puts that back.
func withoutLSE() func() {
	was := exclusiveLSE
	exclusiveLSE = false
	return func() { exclusiveLSE = was }
}
