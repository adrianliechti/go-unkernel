//go:build !linux && !darwin && !windows

package roomette

import "os"

const canPunch = false

func punchHole(*os.File, int64, int64) error { return errNoPunch }
