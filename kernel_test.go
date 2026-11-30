package roomette

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/roomette/internal/wasm"
)

// The embedded kernel must route guest instructions to the host CPU.
func TestBundleUsesHostCPU(t *testing.T) {
	mod, err := wasm.Decode(Bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(mod.Imports, func(i wasm.Import) bool {
		return i.Module == "unkernel" && i.Name == "cpu_run" && i.Kind == wasm.KindFunc
	}) {
		t.Fatal("the bundled kernel must import the host CPU")
	}
	if _, ok := mod.Exports["kw_debug_run_ref"]; ok {
		t.Fatal("the bundled kernel contains the upstream reference interpreter")
	}
}

func TestKernelPoweroff(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	var console bytes.Buffer
	// Timmy supplies its distro init in the boot layer. The kernel's initramfs
	// unpacker needs the parent directory to exist when it installs that file.
	files := map[string][]byte{
		"init":                            []byte("#!/bin/busybox sh\n/kw/layer/usr/local/sbin/kw-init\nexec /bin/busybox poweroff -f\n"),
		"kw/layer/usr/local/sbin/kw-init": []byte("#!/bin/busybox sh\necho GO-GUEST-READY\n"),
	}
	err := Run(ctx, Config{Kernel: Bundle, Console: &console, InitFiles: files})
	if err != nil || !strings.Contains(console.String(), "GO-GUEST-READY") {
		t.Fatalf("boot: %v\n%s", err, console.String())
	}
}

// Cancel with several Linux tasks parked inside the same Wasm instance.
func TestCancelGuest(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	r, w := io.Pipe()
	defer r.Close()
	done := make(chan error, 1)
	go func() {
		script := []byte("#!/bin/busybox sh\n/bin/busybox sleep 300 &\n/bin/busybox sleep 300 &\necho READY-TO-CANCEL\nwhile :; do :; done\n")
		err := Run(ctx, Config{Kernel: Bundle, Console: w, InitFiles: map[string][]byte{"init": script}})
		w.Close()
		done <- err
	}()
	scanner := bufio.NewScanner(r)
	ready := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "READY-TO-CANCEL") {
			ready = true
			cancel()
		}
	}
	if err := <-done; !ready || !errors.Is(err, context.Canceled) {
		t.Fatalf("guest cancellation: ready=%t, error=%v", ready, err)
	}
}
