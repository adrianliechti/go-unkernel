// Hello boots the embedded kernel, runs one script as PID 1 and powers off.
//
//	go run ./examples/hello
//	go run ./examples/hello -memory 512
package main

import (
	"context"
	"flag"
	"fmt"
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
	memory := flag.Int64("memory", 0, fmt.Sprintf("guest memory in MiB, from %d to %d (0: %d)", roomette.MinMemory>>20, roomette.MaxMemory>>20, roomette.DefaultMemory>>20))
	flag.Parse()
	err := roomette.Run(context.Background(), roomette.Config{
		Kernel:    roomette.Bundle,
		Console:   os.Stdout,
		InitFiles: map[string][]byte{"init": []byte(script)},
		Memory:    *memory << 20,
	})
	if err != nil {
		log.Fatal(err)
	}
}
