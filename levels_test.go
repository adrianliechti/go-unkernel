package roomette

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"io"
	"strings"
	"testing"
	"time"
)

// Two static programs built for the levels the guest CPUs offer, an
// x86-64-v3 one and an AArch64 one with what Docker's Linux VM has on Apple
// silicon, print a hash of each feature area. Their outputs (*.out) are what
// real hardware printed: an AMD EPYC for v3, an Apple M4 for AArch64.
// testdata/levels/README.md says how they were built and recorded.
var (
	//go:embed testdata/levels/v3.elf.gz
	levelsV3 []byte
	//go:embed testdata/levels/v3.out
	levelsV3Out string
	//go:embed testdata/levels/arm.elf.gz
	levelsARM []byte
	//go:embed testdata/levels/arm.out
	levelsARMOut string
)

func TestCPULevels(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	unzip := func(b []byte) []byte {
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	files := map[string][]byte{
		"init": []byte("#!/bin/busybox sh\n/v3\necho \"@@ $?\"\n/arm\necho \"@@ $?\"\nexec /bin/busybox poweroff -f\n"),
		"v3":   unzip(levelsV3),
		"arm":  unzip(levelsARM),
	}
	want := levelsV3Out + "@@ 0\n" + levelsARMOut + "@@ 0\n"
	for _, mode := range []string{"translated", "interpreted"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "interpreted" {
				t.Setenv("ROOMETTE_NATIVE", "0")
				t.Setenv("ROOMETTE_X64_NATIVE", "0")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			var console bytes.Buffer
			err := Run(ctx, Config{Kernel: Bundle, Console: &console, InitFiles: files})
			var got strings.Builder
			for line := range strings.SplitSeq(strings.ReplaceAll(console.String(), "\r", ""), "\n") {
				// The programs' lines, without the kernel's log.
				if line != "" && !strings.HasPrefix(line, "[") {
					got.WriteString(line + "\n")
				}
			}
			if err != nil || got.String() != want {
				t.Fatalf("%v\ngot:\n%s\nwant (real hardware):\n%s", err, got.String(), want)
			}
		})
	}
}
