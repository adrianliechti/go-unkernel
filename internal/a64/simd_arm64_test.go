package a64

import (
	"runtime"

	"golang.org/x/sys/cpu"
)

// hostSHA512 says whether the processor has SHA-512 and SHA-3, which the
// guest's instructions for them run on. Every Apple one does.
var hostSHA512 = runtime.GOOS == "darwin" || cpu.ARM64.HasSHA512 && cpu.ARM64.HasSHA3
