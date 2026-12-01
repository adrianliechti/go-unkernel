//go:build !arm64

package x64

import "testing"

// fpBaseline is for an ARM64 host: other hosts have nothing to do without.
func fpBaseline(t *testing.T) {}
