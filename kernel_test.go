package roomette

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/roomette/internal/kernel"
)

// The embedded kernel must route guest instructions to the host CPU.
func TestBundleUsesHostCPU(t *testing.T) {
	mod, err := kernel.Decode(Bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cpu_run", "cpu_x64_run"} {
		if !slices.ContainsFunc(mod.Imports, func(i kernel.Import) bool {
			return i.Module == "roomette" && i.Name == name && i.Kind == kernel.KindFunc
		}) {
			t.Fatalf("missing guest CPU import %s", name)
		}
	}
	if arches, err := Section(Bundle, "roomette.guest_arches"); err != nil || string(arches) != "arm64 amd64" {
		t.Fatalf("guest architectures %q: %v", arches, err)
	}
	if _, ok := mod.Exports["kw_debug_run_ref"]; ok {
		t.Fatal("the bundled kernel contains the upstream reference interpreter")
	}
}

//go:embed testdata/amd64.elf
var amd64Probe []byte

func TestAMD64Guest(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// The AMD64 probe exercises fork/COW, wait4, signal/XMM restore and uname. Its ARM64
	// parent then runs its own uname in the same kernel.
	script := "#!/bin/busybox sh\n/probe\necho \" exit=$?\"\n/bin/busybox uname -m\nexec /bin/busybox poweroff -f\n"
	var console bytes.Buffer
	err := Run(ctx, Config{Kernel: Bundle, Console: &console, InitFiles: map[string][]byte{
		"init": []byte(script), "probe": amd64Probe,
	}})
	out := strings.ReplaceAll(console.String(), "\r", "")
	if err != nil || !strings.Contains(out, "x86_64 exit=42\naarch64\n") {
		t.Fatalf("mixed architecture guest: %v\n%s", err, out)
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

// The guest has the memory that Config.Memory asks for, from the least to
// the most, and Run refuses a size that it cannot give.
func TestGuestMemory(t *testing.T) {
	for _, size := range []int64{-1, MinMemory - 64<<10, MaxMemory + 64<<10, 100<<20 + 4096} {
		if err := Run(t.Context(), Config{Kernel: Bundle, Memory: size}); err == nil {
			t.Errorf("memory of %d bytes: no error", size)
		}
	}
	if testing.Short() {
		t.Skip("guest boot")
	}
	const script = "#!/bin/busybox sh\n/bin/busybox mount -t proc proc /proc\n/bin/busybox grep MemTotal /proc/meminfo\nexec /bin/busybox poweroff -f\n"
	for _, size := range []int64{MinMemory, MaxMemory} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		var console bytes.Buffer
		err := Run(ctx, Config{Kernel: Bundle, Memory: size, Console: &console, InitFiles: map[string][]byte{"init": []byte(script)}})
		cancel()
		var kb int64
		if _, after, ok := strings.Cut(console.String(), "MemTotal:"); ok {
			fmt.Sscan(after, &kb)
		}
		// The kernel keeps its image and a page structure per page.
		if err != nil || kb<<10 > size || kb<<10 < size-size/16-16<<20 {
			t.Fatalf("memory of %d MiB: MemTotal %d kB: %v\n%s", size>>20, kb, err, console.String())
		}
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
