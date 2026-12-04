//go:build amd64 || arm64

package roomette

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"os"
	"testing"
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
	m := machine{mem: make(ram, 1024), disks: disks, unsynced: make([]bool, len(disks))}
	for dev, flags := range []uint32{1, 2} {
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
	if status := submit(1, 1); status != 0 || !m.unsynced[1] {
		t.Fatalf("write returned %d", status)
	}
	if status := submit(1, 2); status != 0 || m.unsynced[1] {
		t.Fatalf("flush returned %d", status)
	}
	stored := make([]byte, 512)
	if _, err := file.ReadAt(stored, 512); err != nil || !bytes.Equal(stored, sector) {
		t.Fatalf("last sector on disk: %v", err)
	}
	m.mem.WriteUint64Le(8, 2)
	if status := submit(1, 1); status != -5 || m.unsynced[1] {
		t.Fatalf("out-of-range write returned %d", status)
	}
}

func TestDiskRequestBounds(t *testing.T) {
	for _, size := range []int64{-1, math.MaxInt64} {
		if _, err := prepareDisks([]Disk{{Size: size}}); err == nil {
			t.Fatalf("accepted disk size %d", size)
		}
	}
	m := machine{mem: make(ram, 48), disks: []Disk{{Size: 512}}}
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
