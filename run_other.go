//go:build !arm64 && !amd64

package roomette

import (
	"context"
	"errors"
	"runtime"
)

// Run needs a compiler for the host's processor (internal/kernel), and there
// is one for ARM64 and for x86-64 only.
func Run(context.Context, Config) error {
	return errors.New("roomette: no compiler for " + runtime.GOARCH)
}
