// Hello boots the embedded kernel, runs one script as PID 1 and powers off.
package main

import (
	"context"
	"log"
	"os"

	"github.com/adrianliechti/go-unkernel"
)

// A file named "init" replaces the kernel's own /init, so this script is the
// whole guest. The initramfs provides a static busybox and nothing else.
const script = `#!/bin/busybox sh
echo "hello from $(/bin/busybox uname -srm)"
exec /bin/busybox poweroff -f
`

func main() {
	err := unkernel.Run(context.Background(), unkernel.Config{
		Kernel:    unkernel.Bundle,
		Console:   os.Stdout,
		InitFiles: map[string][]byte{"init": []byte(script)},
	})
	if err != nil {
		log.Fatal(err)
	}
}
