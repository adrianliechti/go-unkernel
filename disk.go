package roomette

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

// Disk is a guest block device. Size is the capacity in bytes, rounded up
// to a full sector. Reads beyond the backing data are zero-filled.
type Disk struct {
	File     *os.File
	Size     int64
	ReadOnly bool
	// Image supplies an immutable backing store in place of File. An image
	// is always presented to the guest as a read-only device.
	Image io.ReaderAt
	// Sync is what a guest flush, such as an fsync, does to File.
	Sync SyncMode
}

// SyncMode trades the durability of a disk's data for the cost of a flush.
// Whatever the mode, data that the guest wrote survives the guest and this
// process, because it is in the host's file.
type SyncMode int

const (
	// SyncFull makes flushed data survive a power failure. It is the
	// default. On macOS each flush then takes milliseconds, because the
	// drive has to empty its cache.
	SyncFull SyncMode = iota
	// SyncOrdered makes writes reach the drive in the order of the flushes
	// between them. After a power failure the file system is consistent, but
	// what the guest flushed last may be missing. macOS does this far
	// faster than a full flush; other hosts treat it as SyncFull.
	SyncOrdered
	// SyncNone leaves the data in the host's cache, to be written when the
	// host chooses. A power failure or host crash can then corrupt the
	// guest's file system.
	SyncNone
)

func (d Disk) readOnly() bool { return d.ReadOnly || d.Image != nil }

func prepareDisks(configured []Disk) ([]Disk, error) {
	disks := slices.Clone(configured)
	for i, d := range disks {
		if d.Size < 0 || d.Size > math.MaxInt64-511 {
			return nil, fmt.Errorf("disk %d: invalid capacity %d", i, d.Size)
		}
		disks[i].Size = (d.Size + 511) &^ 511
	}
	return disks, nil
}

func (m *machine) blockInfo(s []uint64) {
	i, p := s[0], uint32(s[1])
	if i >= uint64(len(m.disks)) {
		s[0] = ^uint64(18)
		return
	}
	info, ok := m.mem.Read(p, 16)
	if !ok {
		s[0] = ^uint64(13) // EFAULT
		return
	}
	d := m.disks[i]
	flags := uint32(2)
	if d.readOnly() {
		flags = 1
	}
	binary.LittleEndian.PutUint64(info, uint64(d.Size))
	binary.LittleEndian.PutUint32(info[8:], flags)
	binary.LittleEndian.PutUint32(info[12:], 512)
	s[0] = 0
}
func (m *machine) submit(s []uint64) {
	p := uint32(s[0])
	s[0] = ^uint64(4) // EIO
	req, ok := m.mem.Read(p, 32)
	if !ok {
		return
	}
	i, op := binary.LittleEndian.Uint32(req), binary.LittleEndian.Uint32(req[4:])
	sector, length := binary.LittleEndian.Uint64(req[8:]), binary.LittleEndian.Uint64(req[16:])
	n := binary.LittleEndian.Uint32(req[24:])
	if m.diskTime != nil && op < 3 && uint64(i) < uint64(len(m.disks)) {
		t := &m.diskTime[i][op]
		t.calls, t.bytes = t.calls+1, t.bytes+length
		defer func(start time.Time) { t.d += time.Since(start) }(time.Now())
	}
	if uint64(i) >= uint64(len(m.disks)) {
		return
	}
	d := m.disks[i]
	switch op {
	case 2:
		// A flush with nothing written since the last one has nothing to do.
		if d.readOnly() || !m.unsynced[i] {
			s[0] = 0
		} else if syncFile(d.File, d.Sync) == nil {
			m.unsynced[i] = false
			s[0] = 0
		}
		return
	case 1:
		if d.readOnly() {
			s[0] = ^uint64(29)
			return
		}
	case 0:
	default:
		s[0] = ^uint64(94)
		return
	}
	if sector > uint64(d.Size)/512 {
		return
	}
	off := int64(sector) * 512
	if length > uint64(d.Size-off) {
		return
	}
	segs, ok := m.mem.records(p+32, n, 16)
	if !ok {
		return
	}
	reader := d.Image
	if reader == nil {
		reader = d.File
	}
	for len(segs) > 0 {
		a, l := binary.LittleEndian.Uint64(segs), binary.LittleEndian.Uint64(segs[8:])
		segs = segs[16:]
		if a > 0xffffffff || l > 0xffffffff || l > length {
			return
		}
		b, ok := m.mem.Read(uint32(a), uint32(l))
		if !ok {
			return
		}
		if op == 0 {
			n, err := reader.ReadAt(b, off)
			if err != nil && err != io.EOF {
				return
			}
			clear(b[n:])
		} else {
			written, err := d.File.WriteAt(b, off)
			if written > 0 {
				m.unsynced[i] = true
			}
			if err != nil {
				return
			}
		}
		off += int64(l)
		length -= l
	}
	if length == 0 {
		s[0] = 0
	}
}

// Seed writes the nonzero blocks in the kernel's compressed KWSPARS1 template.
func Seed(f *os.File, template []byte) error {
	z, err := gzip.NewReader(bytes.NewReader(template))
	if err != nil {
		return err
	}
	defer z.Close()
	var head [24]byte
	if _, err = io.ReadFull(z, head[:]); err != nil {
		return err
	}
	if string(head[:8]) != "KWSPARS1" {
		return fmt.Errorf("invalid data disk template")
	}
	size := binary.LittleEndian.Uint64(head[8:])
	block, n := binary.LittleEndian.Uint32(head[16:]), binary.LittleEndian.Uint32(head[20:])
	if block < 512 || block > 1<<20 || block&(block-1) != 0 || n > 1<<20 {
		return fmt.Errorf("invalid data disk geometry")
	}
	indices := make([]uint64, n)
	if err = binary.Read(z, binary.LittleEndian, indices); err != nil {
		return err
	}
	b := make([]byte, block)
	for i, idx := range indices {
		if idx >= size/uint64(block) || (i > 0 && idx <= indices[i-1]) {
			return fmt.Errorf("invalid data disk block %d", idx)
		}
		if _, err = io.ReadFull(z, b); err != nil {
			return err
		}
		if _, err = f.WriteAt(b, int64(idx*uint64(block))); err != nil {
			return err
		}
	}
	if _, err = z.Read(b[:1]); err != io.EOF {
		return fmt.Errorf("invalid data disk trailer: %v", err)
	}
	return f.Sync()
}

// DataDiskTemplate returns the sparse ext4 template that Seed writes to a data disk.
func DataDiskTemplate(kernel []byte) ([]byte, error) {
	return Section(kernel, "unkernel.datadisk")
}

// Append a newc archive containing the builder init. Linux accepts
// concatenated initramfs archives, leaving upstream files intact.
func initArchive(files map[string][]byte) []byte {
	var out bytes.Buffer
	add := func(name string, data []byte, mode uint32) {
		fmt.Fprintf(&out, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x", 0, mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name)+1, 0)
		out.WriteString(name)
		out.WriteByte(0)
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
		out.Write(data)
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(name, "/") {
			add(strings.TrimSuffix(name, "/"), nil, 0040755)
		} else {
			add(name, files[name], 0100755)
		}
	}
	add("TRAILER!!!", nil, 0)
	return out.Bytes()
}

// Section locates a custom section without allocating or compiling the kernel.
func Section(wasm []byte, name string) ([]byte, error) {
	if len(wasm) < 8 || string(wasm[:4]) != "\x00asm" {
		return nil, fmt.Errorf("invalid WebAssembly bundle")
	}
	for p := 8; p < len(wasm); {
		id := wasm[p]
		p++
		l, n := binary.Uvarint(wasm[p:])
		if n <= 0 || l > uint64(len(wasm)-p-n) {
			break
		}
		p += n
		section := wasm[p : p+int(l)]
		p += int(l)
		if id != 0 {
			continue
		}
		size, n := binary.Uvarint(section)
		if n > 0 && size <= uint64(len(section)-n) && string(section[n:n+int(size)]) == name {
			return section[n+int(size):], nil
		}
	}
	return nil, fmt.Errorf("missing kernel section %q", name)
}
