// AMD64 runs a static Linux x86-64 executable in the bundled initramfs.
//
//	go run ./examples/amd64 ./hello-amd64 arg1 arg2
//	go run ./examples/amd64 -memory 512 ./hello-amd64
package main

import (
	"bytes"
	"context"
	"debug/elf"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"

	"github.com/adrianliechti/roomette"
)

func main() {
	memory := flag.Int64("memory", 0, fmt.Sprintf("guest memory in MiB, from %d to %d (0: %d)", roomette.MinMemory>>20, roomette.MaxMemory>>20, roomette.DefaultMemory>>20))
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: amd64 [-memory MiB] <static-linux-amd64-elf> [args...]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, flag.Arg(0), flag.Args()[1:], *memory<<20); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, path string, args []string, memory int64) error {
	program, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	image, err := elf.NewFile(bytes.NewReader(program))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if image.Class != elf.ELFCLASS64 || image.Machine != elf.EM_X86_64 || (image.Type != elf.ET_EXEC && image.Type != elf.ET_DYN) {
		return fmt.Errorf("%s: expected an x86-64 ELF executable", path)
	}
	for _, segment := range image.Progs {
		if segment.Type == elf.PT_INTERP {
			return fmt.Errorf("%s: this initramfs requires a statically linked guest", path)
		}
	}

	var init strings.Builder
	init.WriteString("#!/bin/busybox sh\n/guest")
	for _, arg := range args {
		// Pass each host argument as one literal word to the guest shell.
		init.WriteString(" '")
		init.WriteString(strings.ReplaceAll(arg, "'", "'\\''"))
		init.WriteByte('\'')
	}
	init.WriteString(`
status=$?
if [ "$status" -ne 0 ]; then
	echo "guest exited with status $status" >&2
	exec /bin/busybox halt -f
fi
exec /bin/busybox poweroff -f
`)
	return roomette.Run(ctx, roomette.Config{
		Kernel:  roomette.Bundle,
		Console: os.Stdout,
		Memory:  memory,
		InitFiles: map[string][]byte{
			"init":  []byte(init.String()),
			"guest": program,
		},
	})
}
