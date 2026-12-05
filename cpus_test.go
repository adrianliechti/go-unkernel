package roomette

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The guest has as many CPUs as Config.CPUs asks for, if its kernel is for
// several, and its programs run on all of them: of both architectures, and
// with the right results.
func TestGuestCPUs(t *testing.T) {
	for _, cpus := range []int{-1, MaxCPUs + 1} {
		if err := Run(t.Context(), Config{Kernel: Bundle, CPUs: cpus}); err == nil {
			t.Errorf("%d CPUs: no error", cpus)
		}
	}
	if err := Run(t.Context(), Config{Kernel: Bundle32, CPUs: 2}); err == nil {
		t.Error("two CPUs for a kernel for one: no error")
	}
	if testing.Short() {
		t.Skip("guest boot")
	}
	// Eight jobs at a time, each a pipe between two programs, and the
	// x86-64 probe beside them: more than the CPUs, so that tasks wait for
	// one and move between them. The digest is that of 3 MiB of zeros.
	const digest = "1e5f8def40bb0cb0f7156b9c2bab9efb49cfb699"
	script := `#!/bin/busybox sh
B=/bin/busybox
$B mount -t proc proc /proc
$B mount -t devtmpfs dev /dev
echo CPUS=$($B nproc)
for i in 1 2 3 4 5 6 7 8; do
	($B head -c 3145728 /dev/zero | $B sha1sum | $B cut -c1-40 > /tmp.$i; /probe > /probe.$i; echo " exit=$?" >> /probe.$i) &
done
wait
$B cat /tmp.* | $B sort | $B uniq -c
$B cat /probe.* | $B sort | $B uniq -c
echo CPUS-DONE
exec $B poweroff -f
`
	for _, cpus := range []int{1, 2, 4, MaxCPUs} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		var console bytes.Buffer
		err := Run(ctx, Config{Kernel: Bundle, CPUs: cpus, Console: &console, InitFiles: map[string][]byte{
			"init": []byte(script), "probe": amd64Probe,
		}})
		cancel()
		out := strings.ReplaceAll(console.String(), "\r", "")
		for _, want := range []string{fmt.Sprintf("CPUS=%d\n", cpus), "8 " + digest + "\n", "8 x86_64 exit=42\n", "CPUS-DONE"} {
			if err != nil || !strings.Contains(out, want) {
				t.Fatalf("%d CPUs: no %q: %v\n%s", cpus, want, err, out)
			}
		}
	}
}

// Programs of several threads (testdata/threads.c) on a guest's CPUs: what
// they do with atomic instructions, with locks and with code that one
// thread writes while the others run it comes out as on one CPU.
func TestGuestThreads(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	// How often the code that changes runs: less under the race detector,
	// where the CPUs take turns and nothing of this is at once.
	rounds := 30
	if raceEnabled {
		rounds = 3
	}
	files := map[string][]byte{"init": []byte(`#!/bin/busybox sh
for i in 1 2 3; do
	for p in arm64 arm64-lse amd64; do /threads-$p || echo "FAILED $p: $?"; done
done
/threads-arm64 9 || echo "FAILED 9 threads: $?"
/threads-amd64 9 || echo "FAILED 9 threads: $?"
# Code that changes while other CPUs run it, many times over.
i=0
while [ $i -lt ` + strconv.Itoa(rounds) + ` ]; do
	for p in arm64 amd64; do /threads-$p 4 8 > /out || echo "FAILED code, $p: $(/bin/busybox cat /out)"; done
	i=$((i+1))
done
echo THREADS-DONE
exec /bin/busybox poweroff -f
`)}
	for _, name := range []string{"arm64", "arm64-lse", "amd64"} {
		elf, err := os.ReadFile("testdata/threads-" + name + ".elf")
		if err != nil {
			t.Fatal(err)
		}
		files["threads-"+name] = elf
	}
	for _, cpus := range []int{1, 2, 4, MaxCPUs} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		var console bytes.Buffer
		err := Run(ctx, Config{Kernel: Bundle, CPUs: cpus, Console: &console, InitFiles: files})
		cancel()
		out := strings.ReplaceAll(console.String(), "\r", "")
		if err != nil || strings.Count(out, "threads ok\n") != 11 || strings.Contains(out, "FAIL") || !strings.Contains(out, "THREADS-DONE") {
			t.Fatalf("%d CPUs: %v\n%s", cpus, err, out)
		}
	}
}

// Programs whose mappings change while their threads run on other CPUs,
// four at once on the guest's CPUs (testdata/spaces.c): no CPU goes on with
// what it knew of an address space that changed, also not one that left
// the address space for another and took it up again (kw_switch_pgd).
func TestGuestAddressSpaces(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	args := "4 20000 200" // threads, moves of a page, forks
	if raceEnabled {
		args = "4 2000 20"
	}
	files := map[string][]byte{"init": []byte(`#!/bin/busybox sh
for p in arm64 amd64 arm64 amd64; do (/spaces-$p ` + args + ` || echo "FAILED $p: $?") & done
wait
echo SPACES-DONE
exec /bin/busybox poweroff -f
`)}
	for _, name := range []string{"arm64", "amd64"} {
		elf, err := os.ReadFile("testdata/spaces-" + name + ".elf")
		if err != nil {
			t.Fatal(err)
		}
		files["spaces-"+name] = elf
	}
	// One CPU runs the address space that a page moves in, and finds
	// nothing that it kept of it changed; more than four take long on a
	// host with four, and catch less.
	for _, cpus := range []int{2, 4} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		var console bytes.Buffer
		err := Run(ctx, Config{Kernel: Bundle, CPUs: cpus, Console: &console, InitFiles: files})
		cancel()
		out := strings.ReplaceAll(console.String(), "\r", "")
		if err != nil || strings.Count(out, "spaces ok\n") != 4 || strings.Contains(out, "FAIL") || !strings.Contains(out, "SPACES-DONE") {
			t.Fatalf("%d CPUs: %v\n%s", cpus, err, out)
		}
	}
}

// Cancel while every CPU of the guest is busy: with programs that never
// call the kernel, with ones that do nothing else, and with ones that
// sleep.
func TestCancelGuestCPUs(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	script := []byte(`#!/bin/busybox sh
B=/bin/busybox
$B mount -t devtmpfs dev /dev
$B sleep 300 &
while :; do :; done &
while :; do :; done &
while :; do $B true; done &
while :; do $B head -c 65536 /dev/zero | $B cat > /dev/null; done &
echo READY-TO-CANCEL
while :; do :; done
`)
	for i := range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		r, w := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := Run(ctx, Config{Kernel: Bundle, CPUs: 4, Console: w, InitFiles: map[string][]byte{"init": script}})
			w.Close()
			done <- err
		}()
		scanner := bufio.NewScanner(r)
		ready := false
		for scanner.Scan() {
			if strings.Contains(scanner.Text(), "READY-TO-CANCEL") {
				ready = true
				// Each time at another moment of what the CPUs do.
				time.Sleep(time.Duration(i) * 37 * time.Millisecond)
				cancel()
			}
		}
		err := <-done
		r.Close()
		cancel()
		if !ready || !errors.Is(err, context.Canceled) {
			t.Fatalf("guest cancellation: ready=%t, error=%v", ready, err)
		}
	}
}
