// Hello boots the embedded kernel, runs one script as PID 1 and powers off.
package main

import (
	"context"
	"log"
	"os"

	"github.com/adrianliechti/roomette"
)

// A file named "init" replaces the kernel's own /init, so this script is the
// whole guest. The initramfs provides a static busybox and nothing else.
const script = `#!/bin/busybox sh
echo "hello from $(/bin/busybox uname -srm)"
exec /bin/busybox poweroff -f
`

func main() {
	err := roomette.Run(context.Background(), roomette.Config{
		Kernel:    roomette.Bundle,
		Console:   os.Stdout,
		InitFiles: map[string][]byte{"init": []byte(script)},
	})
	if err != nil {
		log.Fatal(err)
	}
}
