//go:build amd64 || arm64

package roomette

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDiskFinalSector(t *testing.T) {
	data := bytes.Repeat([]byte{0xaa}, 513)
	file, err := os.CreateTemp(t.TempDir(), "disk")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	configured := []Disk{{Image: bytes.NewReader(data), Size: 513}, {File: file, Size: 513, Sync: SyncNone}}
	disks, err := prepareDisks(configured)
	if err != nil || configured[0].Size != 513 {
		t.Fatalf("prepareDisks changed the configuration or returned %v", err)
	}
	m := machine{mem: make(ram, 1024), disks: disks}
	writable := uint32(blkVolatile | blkWritesZeroes | blkAnyCPU)
	if canPunch {
		writable |= blkDiscards
	}
	for dev, flags := range []uint32{blkReadOnly | blkAnyCPU, writable} {
		s := []uint64{uint64(dev), 64}
		m.blockInfo(s)
		info := m.mem[64:80]
		if s[0] != 0 || binary.LittleEndian.Uint64(info) != 1024 || binary.LittleEndian.Uint32(info[8:]) != flags || binary.LittleEndian.Uint32(info[12:]) != 512 {
			t.Fatalf("disk %d info %x, status %d", dev, info, int64(s[0]))
		}
	}
	// One 512-byte segment, beginning at the last sector of disk 0.
	m.mem.WriteUint64Le(8, 1)
	m.mem.WriteUint64Le(16, 512)
	m.mem.WriteUint32Le(24, 1)
	m.mem.WriteUint64Le(32, 512)
	m.mem.WriteUint64Le(40, 512)
	sector := m.mem[512:]
	copy(sector, data)
	submit := func(dev, op uint32) int64 {
		m.mem.WriteUint32Le(0, dev)
		m.mem.WriteUint32Le(4, op)
		s := []uint64{0}
		m.submit(s)
		return int64(s[0])
	}
	if status := submit(0, 0); status != 0 || sector[0] != 0xaa || !bytes.Equal(sector[1:], make([]byte, 511)) {
		t.Fatalf("last sector read returned %d, data starts %x", status, sector[:8])
	}
	if status := submit(0, 1); status != -30 {
		t.Fatalf("read-only write returned %d", status)
	}
	if status := submit(1, 1); status != 0 || !m.disks[1].unsynced.Load() {
		t.Fatalf("write returned %d", status)
	}
	if status := submit(1, 2); status != 0 || m.disks[1].unsynced.Load() {
		t.Fatalf("flush returned %d", status)
	}
	stored := make([]byte, 512)
	if _, err := file.ReadAt(stored, 512); err != nil || !bytes.Equal(stored, sector) {
		t.Fatalf("last sector on disk: %v", err)
	}
	m.mem.WriteUint64Le(8, 2)
	if status := submit(1, 1); status != -5 || m.disks[1].unsynced.Load() {
		t.Fatalf("out-of-range write returned %d", status)
	}
}

func TestDiskRequestBounds(t *testing.T) {
	for _, size := range []int64{-1, math.MaxInt64} {
		if _, err := prepareDisks([]Disk{{Size: size}}); err == nil {
			t.Fatalf("accepted disk size %d", size)
		}
	}
	m := machine{mem: make(ram, 48), disks: []*disk{{Disk: Disk{Size: 512}}}}
	s := []uint64{0, 36}
	m.blockInfo(s)
	if int64(s[0]) != -14 || !bytes.Equal(m.mem, make([]byte, 48)) {
		t.Fatal("partial block info write")
	}
	for _, p := range []uint64{48, math.MaxUint32} {
		s[0] = p
		m.submit(s)
		if int64(s[0]) != -5 {
			t.Fatalf("invalid request at %#x returned %d", p, int64(s[0]))
		}
	}
	m.mem.WriteUint32Le(24, 2) // the second segment descriptor is outside RAM
	s[0] = 0
	m.submit(s)
	if int64(s[0]) != -5 {
		t.Fatalf("truncated segment list returned %d", int64(s[0]))
	}
}

// putRequest writes a request of the kernel's (struct kwblk_req) at p: with
// one segment of n bytes at buf for a read or a write.
func putRequest(mem ram, p uint64, dev, op uint32, sector, n, buf uint64) {
	segs := uint32(0)
	if op == blkRead || op == blkWrite {
		segs = 1
		mem.WriteUint64Le(p+32, buf)
		mem.WriteUint64Le(p+40, n)
	}
	mem.WriteUint32Le(p, dev)
	mem.WriteUint32Le(p+4, op)
	mem.WriteUint64Le(p+8, sector)
	mem.WriteUint64Le(p+16, n)
	mem.WriteUint32Le(p+24, segs)
	mem.WriteUint32Le(p+28, 0x7fffffff) // the status, which the host writes
}

func tempDisk(t *testing.T, data []byte) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "disk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err := f.WriteAt(data, 0); err != nil {
		t.Fatal(err)
	}
	return f
}

// gate is an image whose reads wait until it is opened.
type gate struct {
	open chan struct{}
	io.ReaderAt
}

func (g gate) ReadAt(b []byte, off int64) (int, error) {
	<-g.open
	return g.ReaderAt.ReadAt(b, off)
}

// reapAll reaps n requests as the kernel's first CPU does: it raises the
// block interrupt when a worker finished one, and reaps to the end.
func reapAll(t *testing.T, m *machine, irq uint64, n int) []uint64 {
	t.Helper()
	var reaped []uint64
	for len(reaped) < n {
		select {
		case <-m.blk.wake:
		case <-time.After(10 * time.Second):
			t.Fatalf("reaped %v of %d requests", reaped, n)
		}
		if m.raiseBlockIRQ() {
			if word, _ := m.mem.ReadUint32Le(irq); word != blockIRQ {
				t.Fatalf("interrupt word %#x", word)
			}
			m.mem.WriteUint32Le(irq, 0)
		}
		for at := m.reap(); at != 0; at = m.reap() {
			if status, _ := m.mem.ReadUint32Le(at + 28); status != 0 {
				t.Fatalf("request at %d ended with %d", at, int32(status))
			}
			reaped = append(reaped, at)
		}
		// Reaped to the end: the next request that finishes raises the
		// interrupt again, and nothing else does.
		if m.raiseBlockIRQ() || m.blk.told.Load() {
			t.Fatal("raised the interrupt with nothing to reap")
		}
	}
	return reaped
}

// A disk's workers serve the requests that move more than inlineMax while
// the kernel goes on; the kernel's first CPU raises the block interrupt for
// them and reaps them. A smaller request ends where it is submitted.
func TestDiskWorker(t *testing.T) {
	const size, n = 1 << 20, 2 * inlineMax
	disks, err := prepareDisks([]Disk{{File: tempDisk(t, make([]byte, size)), Size: size, Sync: SyncNone}})
	if err != nil {
		t.Fatal(err)
	}
	const irq, write, read, flush, small = 8, 64, 192, 320, 448
	m := &machine{mem: make(ram, 4096+2*n), disks: disks, irq: irq}
	m.startDisks(1, nil)
	defer m.stopDisks()
	data := m.mem[4096 : 4096+n]
	for i := range data {
		data[i] = byte(i * 7)
	}
	putRequest(m.mem, write, 0, blkWrite, 8, n, 4096)
	putRequest(m.mem, read, 0, blkRead, 8, n, 4096+n)
	for _, p := range []uint64{write, read} {
		s := []uint64{p}
		if m.submit(s); s[0] != 1 {
			t.Fatalf("request at %d ended at once with %d", p, int64(s[0]))
		}
		if reaped := reapAll(t, m, irq, 1); reaped[0] != p {
			t.Fatalf("reaped %v", reaped)
		}
	}
	if !bytes.Equal(m.mem[4096+n:], data) {
		t.Fatal("the read did not return the write")
	}
	putRequest(m.mem, flush, 0, blkFlush, 0, 0, 0)
	putRequest(m.mem, small, 0, blkRead, 8, 4096, 4096+n)
	for _, p := range []uint64{flush, small} {
		s := []uint64{p}
		if m.submit(s); s[0] != 0 {
			t.Fatalf("request at %d returned %d", p, int64(s[0]))
		}
	}
	if m.disks[0].unsynced.Load() {
		t.Fatal("the flush did not take")
	}
}

// A small request does not wait for one that a worker has.
func TestDiskInlineBesideWorker(t *testing.T) {
	g := gate{make(chan struct{}), bytes.NewReader(bytes.Repeat([]byte{1}, 1<<20))}
	disks, err := prepareDisks([]Disk{{Image: g, Size: 1 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	const irq, big, small = 8, 64, 192
	m := &machine{mem: make(ram, 4096+2*inlineMax+512), disks: disks, irq: irq}
	m.startDisks(1, nil)
	defer m.stopDisks()
	putRequest(m.mem, big, 0, blkRead, 0, 2*inlineMax, 4096)
	s := []uint64{big}
	if m.submit(s); s[0] != 1 {
		t.Fatalf("a large read ended at once with %d", int64(s[0]))
	}
	// The gate holds the large read; the small one is served here, past it.
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(g.open)
	}()
	putRequest(m.mem, small, 0, blkRead, 0, 512, 4096+2*inlineMax)
	s[0] = small
	if m.submit(s); s[0] != 0 {
		t.Fatalf("a small read returned %d", int64(s[0]))
	}
	if reaped := reapAll(t, m, irq, 1); reaped[0] != big {
		t.Fatalf("reaped %v", reaped)
	}
}

// A read from a file that ends inside the disk reads zeros past its end,
// across segments.
func TestDiskReadPastFileEnd(t *testing.T) {
	disks, err := prepareDisks([]Disk{{File: tempDisk(t, bytes.Repeat([]byte{9}, 1000)), Size: 8192}})
	if err != nil {
		t.Fatal(err)
	}
	m := machine{mem: make(ram, 3*4096), disks: disks}
	for i := range m.mem[4096:] {
		m.mem[4096+i] = 0xee
	}
	// Two segments, 4096 and 2048 bytes, not next to each other.
	putRequest(m.mem, 0, 0, blkRead, 0, 6144, 0)
	m.mem.WriteUint32Le(24, 2)
	m.mem.WriteUint64Le(32, 4096)
	m.mem.WriteUint64Le(40, 4096)
	m.mem.WriteUint64Le(48, 10240)
	m.mem.WriteUint64Le(56, 2048)
	s := []uint64{0}
	if m.submit(s); s[0] != 0 {
		t.Fatalf("read returned %d", int64(s[0]))
	}
	want := append(bytes.Repeat([]byte{9}, 1000), make([]byte, 3096)...)
	if !bytes.Equal(m.mem[4096:8192], want) || !bytes.Equal(m.mem[10240:], make([]byte, 2048)) || m.mem[8192] != 0xee {
		t.Fatal("wrong data past the end of the file")
	}
}

// A discard frees what the host's file system can of its range, and
// write-zeroes leaves its range reading as zeros, to the byte.
func TestDiskDiscardAndWriteZeroes(t *testing.T) {
	const size = 4 << 20
	file := tempDisk(t, bytes.Repeat([]byte{0x5a}, size))
	disks, err := prepareDisks([]Disk{{File: file, Size: size, Sync: SyncNone}, {Image: bytes.NewReader(nil), Size: size}})
	if err != nil {
		t.Fatal(err)
	}
	m := machine{mem: make(ram, 64), disks: disks}
	submit := func(dev, op uint32, off, n uint64) int64 {
		putRequest(m.mem, 0, dev, op, off/512, n, 0)
		s := []uint64{0}
		m.submit(s)
		return int64(s[0])
	}
	stored := func(off, n int64) []byte {
		b := make([]byte, n)
		if _, err := file.ReadAt(b, off); err != nil {
			t.Fatal(err)
		}
		return b
	}
	if status := submit(0, blkDiscard, 1<<20, 1<<20); status != 0 {
		t.Fatalf("discard returned %d", status)
	}
	if punched := !m.disks[0].noPunch.Load(); m.disks[0].unsynced.Load() != punched {
		t.Fatalf("a discard that freed space (%t) left the disk to flush (%t)", punched, m.disks[0].unsynced.Load())
	}
	if got := stored(1<<20, 1<<20); canPunch && !m.disks[0].noPunch.Load() && !bytes.Equal(got, make([]byte, 1<<20)) {
		t.Fatal("a discard that the file system took left data")
	}
	// Sectors that do not fill the host's blocks, on either side.
	const at, n = 3<<20 + 512, 3*4096 + 1024
	if status := submit(0, blkWriteZeroes, at, n); status != 0 {
		t.Fatalf("write-zeroes returned %d", status)
	}
	if !bytes.Equal(stored(at, n), make([]byte, n)) {
		t.Fatal("write-zeroes left data")
	}
	if !bytes.Equal(stored(at-512, 512), bytes.Repeat([]byte{0x5a}, 512)) || !bytes.Equal(stored(at+n, 512), bytes.Repeat([]byte{0x5a}, 512)) {
		t.Fatal("write-zeroes cleared data beside its range")
	}
	for _, op := range []uint32{blkDiscard, blkWriteZeroes, blkWrite} {
		if status := submit(1, op, 0, 4096); status != eROFS {
			t.Fatalf("operation %d on a read-only disk returned %d", op, status)
		}
	}
	if status := submit(0, blkDiscard, size-512, 1024); status != eIO {
		t.Fatalf("a discard past the end returned %d", status)
	}
	if status := submit(0, 9, 0, 0); status != eOpNotSupp {
		t.Fatalf("an unknown operation returned %d", status)
	}
}

type limitedConsole struct{ n int }

func (w limitedConsole) Write(b []byte) (int, error) { return min(len(b), w.n), io.ErrClosedPipe }

func TestWASIConsoleWrites(t *testing.T) {
	w := wasi{mem: make(ram, 64), console: limitedConsole{2}}
	w.mem.WriteUint32Le(0, 32)
	w.mem.WriteUint32Le(4, 5)
	w.mem.WriteUint32Le(8, 32)
	w.mem.WriteUint32Le(12, 5)
	args := []uint64{1, 0, 2, 24}
	if status := w.call("fd_write", args); status != 0 || binary.LittleEndian.Uint32(w.mem[24:]) != 2 {
		t.Fatalf("short write: status %d, count %d", status, binary.LittleEndian.Uint32(w.mem[24:]))
	}
	w.console = limitedConsole{}
	if status := w.call("fd_write", args); status != wasiIO {
		t.Fatalf("failed write returned %d", status)
	}
	args[0], args[2] = 99, 0
	if status := w.call("fd_write", args); status != wasiBadFile {
		t.Fatalf("empty write with bad descriptor returned %d", status)
	}
}

func TestPollClockAtAddressZero(t *testing.T) {
	m := machine{mem: make(ram, 136)}
	m.mem.WriteUint64Le(0, 1234)
	m.mem.WriteUint64Le(24, math.MaxUint64)
	m.mem.WriteUint64Le(48, 5678)
	const event, count = 96, 128
	for _, tc := range []struct {
		n    uint64
		want uint64
	}{{2, 5678}, {1, 1234}} {
		if tc.n == 1 {
			m.mem.WriteUint64Le(24, 0)
		}
		if status := m.poll(t.Context(), nil, 0, event, tc.n, count); status != 0 || binary.LittleEndian.Uint32(m.mem[count:]) != 1 || binary.LittleEndian.Uint64(m.mem[event:]) != tc.want {
			t.Fatalf("%d subscriptions: status %d, event %x", tc.n, status, m.mem[event:count+4])
		}
	}
}

// With several CPUs each submits its own disk requests: small ones end on
// the CPU, larger ones through the block interrupt on the first CPU. What
// programs write at once in both, they read back at once, and the host's
// file holds it.
func TestGuestDiskOnEveryCPU(t *testing.T) {
	if testing.Short() {
		t.Skip("boots the guest")
	}
	f := tempDisk(t, nil)
	if err := f.Truncate(32 << 20); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/busybox sh
B=/bin/busybox
$B mount -t devtmpfs dev /dev
$B mount -t proc proc /proc
$B mount -t tmpfs tmp /tmp
$B dmesg | $B grep 'kwblk: wda'
$B dd if=/dev/urandom of=/tmp/p bs=1M count=8 status=none
# Two programs at once, on both CPUs: one in small requests, one in large.
$B dd if=/tmp/p of=/dev/wda bs=4k oflag=direct status=none &
$B dd if=/tmp/p of=/dev/wda bs=1M seek=8 oflag=direct status=none &
wait
$B sync
$B dd if=/dev/wda of=/tmp/q bs=1M count=8 iflag=direct status=none &
$B dd if=/dev/wda of=/tmp/r bs=4k skip=2048 count=2048 iflag=direct status=none &
wait
$B cmp /tmp/p /tmp/q && $B cmp /tmp/p /tmp/r && echo "the same, read back"
echo "sha256 $($B sha256sum /tmp/p | $B cut -d' ' -f1)"
exec $B poweroff -f
`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var console bytes.Buffer
	if err := Run(ctx, Config{Kernel: Bundle, CPUs: 2, Memory: 512 << 20, Console: &console, Disks: []Disk{{File: f, Size: 32 << 20}},
		InitFiles: map[string][]byte{"init": []byte(script)}}); err != nil {
		t.Fatalf("%v\n%s", err, console.String())
	}
	out := console.String()
	if !strings.Contains(out, "any CPU") || !strings.Contains(out, "the same, read back") {
		t.Fatalf("guest output:\n%s", out)
	}
	stored := make([]byte, 16<<20)
	if _, err := f.ReadAt(stored, 0); err != nil {
		t.Fatal(err)
	}
	for _, half := range [][]byte{stored[:8<<20], stored[8<<20:]} {
		if sum := fmt.Sprintf("sha256 %x", sha256.Sum256(half)); !strings.Contains(out, sum) {
			t.Fatalf("the host's file has %s, the guest wrote:\n%s", sum, out)
		}
	}
}

// Seed makes a file the template's disk whatever the file held, and keeps
// a file that was longer as long.
func TestSeedReplacesFile(t *testing.T) {
	template, err := DataDiskTemplate(Bundle)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(old []byte, size int64) *os.File {
		f := tempDisk(t, old)
		if size > 0 {
			if err := f.Truncate(size); err != nil {
				t.Fatal(err)
			}
		}
		if err := Seed(f, template); err != nil {
			t.Fatal(err)
		}
		return f
	}
	head := func(f *os.File) []byte {
		b := make([]byte, 8<<20)
		if _, err := f.ReadAt(b, 0); err != nil {
			t.Fatal(err)
		}
		return b
	}
	size := func(f *os.File) int64 {
		st, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		return st.Size()
	}
	empty, junk := seed(nil, 0), seed(bytes.Repeat([]byte{0xa5}, 8<<20), 0)
	if size(empty) != 4<<30 || size(junk) != 4<<30 {
		t.Fatalf("seeded disks of %d and %d bytes", size(empty), size(junk))
	}
	if !bytes.Equal(head(empty), head(junk)) {
		t.Fatal("Seed left some of what the file held")
	}
	if long := seed(nil, 6<<30); size(long) != 6<<30 {
		t.Fatalf("a file of 6 GiB is %d bytes after Seed", size(long))
	}
}
