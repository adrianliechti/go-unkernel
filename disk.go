package roomette

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Disk is a guest block device. Size is the capacity in bytes, rounded up
// to a full sector. Reads beyond the backing data are zero-filled. A
// writable File gives back to the host the space that the guest discards,
// where the host's file system can free part of a file.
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

// The kernel's block device (kwblk.c): the operations of a request, what
// the host says a disk takes, and the interrupt of finished requests.
const (
	blkRead        = 0
	blkWrite       = 1
	blkFlush       = 2
	blkDiscard     = 3
	blkWriteZeroes = 4

	blkReadOnly     = 1 << 0
	blkVolatile     = 1 << 1 // writes are cached until a flush
	blkDiscards     = 1 << 2
	blkWritesZeroes = 1 << 3
	blkAnyCPU       = 1 << 4 // every CPU of the kernel may submit

	blockIRQ = 1 << 3 // WASM_IRQ_BLOCK
)

// What a request ends with: 0, or the kernel's negative errno.
const (
	eIO        = -5
	eROFS      = -30
	eOpNotSupp = -95
)

// A disk is a Disk as the kernel's block device has it while the guest
// runs. Its worker and the kernel's CPUs that submit requests serve them at
// the same time, as a disk with a queue of many may: the kernel sends no
// request that depends on one that has not ended, and a flush is for the
// writes that ended before it.
type disk struct {
	Disk
	unsynced atomic.Bool   // written since the last flush began
	noPunch  atomic.Bool   // the host's file system frees no part of File
	queue    chan *request // to the worker, once there is one (startDisks)
	timing   sync.Mutex
	stats    *[4]hostTime // with ROOMETTE_NATIVE_STATS: reads, writes, flushes, discards and write-zeroes
}

func prepareDisks(configured []Disk) ([]*disk, error) {
	disks := make([]*disk, len(configured))
	for i, d := range configured {
		if d.Size < 0 || d.Size > math.MaxInt64-511 {
			return nil, fmt.Errorf("disk %d: invalid capacity %d", i, d.Size)
		}
		d.Size = (d.Size + 511) &^ 511
		disks[i] = &disk{Disk: d}
	}
	return disks, nil
}

// A request is one of the kernel's (struct kwblk_req) as the host serves
// it.
type request struct {
	disk   *disk
	at     uint64 // where the kernel has it, for its status
	op     uint32
	off    int64
	length int64
	bufs   [][]byte // a read's or a write's segments, in the guest's memory
}

// blockIO is the requests that the disks' workers finished, for the kernel
// to reap on its first CPU.
type blockIO struct {
	mu   sync.Mutex
	done []finished
	next int // done[next:] are not reaped yet
	// pending is how many are not reaped, for a look without the lock;
	// told, that the kernel has the interrupt for them and has not reaped
	// them all since.
	pending atomic.Int32
	told    atomic.Bool
	// inflight is how many the workers have and did not finish.
	inflight atomic.Int32
	wake     chan struct{} // a request finished
	// With direct, a worker raises the interrupt itself, and has the
	// kernel's first CPU look at it with notify: the kernel's atomic
	// accesses are atomic, as they are with several CPUs. Without, the
	// kernel's first CPU raises it, where it idles or reads the clock: with
	// one CPU the kernel takes its word of interrupts with a plain load and
	// store, and a worker's interrupt between the two would be lost.
	direct  bool
	notify  func()
	spin    bool
	workers sync.WaitGroup
}

type finished struct {
	at     uint64
	status int32
}

func (m *machine) blockInfo(s []uint64) {
	i, p := s[0], s[1]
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
	flags := uint32(blkReadOnly)
	if !d.readOnly() {
		flags = blkVolatile | blkWritesZeroes
		if canPunch {
			flags |= blkDiscards
		}
	}
	binary.LittleEndian.PutUint64(info, uint64(d.Size))
	binary.LittleEndian.PutUint32(info[8:], flags|blkAnyCPU)
	binary.LittleEndian.PutUint32(info[12:], 512)
	s[0] = 0
}

// inlineMax is the most that a read or a write served where it is submitted
// moves (submit).
const inlineMax = 64 << 10

// submit is wasm_driver_block_submit, on whichever of the kernel's CPUs
// submits (blkAnyCPU). It ends at once a request that is wrong or has
// nothing to do, with its status. It serves there a read or a write of at
// most inlineMax, or a flush: the CPU usually waits on such a request, and
// it costs less served there than the wakeups of a worker and of the kernel
// would add. Else it hands the request to the disk's worker and says 1,
// and the kernel goes on: it has the request's end from reap, after the
// block interrupt. Read-ahead and write-back, which move more at once and
// several requests at a time, then overlap with the guest's work. A disk
// without a worker serves everything where it is submitted.
func (m *machine) submit(s []uint64) {
	r, status := m.request(s[0])
	switch {
	case r == nil:
		s[0] = uint64(int64(status))
	case r.disk.queue == nil || r.op <= blkFlush && r.length <= inlineMax:
		s[0] = uint64(int64(r.disk.serve(r)))
	default:
		m.blk.inflight.Add(1)
		r.disk.queue <- r
		s[0] = 1
	}
}

// request reads the kernel's request at p, or says how it ends at once.
func (m *machine) request(p uint64) (*request, int32) {
	h, ok := m.mem.Read(p, 32)
	if !ok {
		return nil, eIO
	}
	i, op := binary.LittleEndian.Uint32(h), binary.LittleEndian.Uint32(h[4:])
	sector, length := binary.LittleEndian.Uint64(h[8:]), binary.LittleEndian.Uint64(h[16:])
	n := binary.LittleEndian.Uint32(h[24:])
	if uint64(i) >= uint64(len(m.disks)) {
		return nil, eIO
	}
	d := m.disks[i]
	switch op {
	case blkRead:
	case blkFlush:
		if d.readOnly() {
			return nil, 0
		}
		return &request{disk: d, at: p, op: op}, 0
	case blkWrite, blkDiscard, blkWriteZeroes:
		if d.readOnly() {
			return nil, eROFS
		}
	default:
		return nil, eOpNotSupp
	}
	if sector > uint64(d.Size)/512 {
		return nil, eIO
	}
	off := int64(sector) * 512
	if length > uint64(d.Size-off) {
		return nil, eIO
	}
	r := &request{disk: d, at: p, op: op, off: off, length: int64(length)}
	if op == blkDiscard || op == blkWriteZeroes {
		return r, 0
	}
	segs, ok := m.mem.records(p+32, uint64(n), 16)
	if !ok {
		return nil, eIO
	}
	r.bufs = make([][]byte, 0, n)
	for ; len(segs) > 0; segs = segs[16:] {
		a, l := binary.LittleEndian.Uint64(segs), binary.LittleEndian.Uint64(segs[8:])
		if l > length {
			return nil, eIO
		}
		b, ok := m.mem.Read(a, l)
		if !ok {
			return nil, eIO
		}
		r.bufs = append(r.bufs, b)
		length -= l
	}
	if length != 0 {
		return nil, eIO
	}
	return r, 0
}

// serve does what a request asks of its disk, and says how it ended.
func (d *disk) serve(r *request) int32 {
	if d.stats != nil {
		defer func(start time.Time) {
			d.timing.Lock()
			t := &d.stats[min(r.op, 3)]
			t.calls, t.bytes, t.d = t.calls+1, t.bytes+uint64(r.length), t.d+time.Since(start)
			d.timing.Unlock()
		}(time.Now())
	}
	switch r.op {
	case blkRead:
		if d.Image != nil {
			return status(readAll(d.Image, r.bufs, r.off))
		}
		return status(readv(d.File, r.bufs, r.off))
	case blkWrite:
		err := writev(d.File, r.bufs, r.off)
		d.unsynced.Store(true)
		return status(err)
	case blkFlush:
		// Writes that end from here on are the next flush's. A flush with
		// nothing written since the last one has nothing to do.
		if d.unsynced.Swap(false) && syncFile(d.File, d.Sync) != nil {
			d.unsynced.Store(true)
			return eIO
		}
	case blkDiscard:
		// What a discarded range reads as is the kernel's to forget: a
		// file system that cannot free it keeps it as it was.
		if d.punch(r.off, r.length) == nil {
			d.unsynced.Store(true)
		}
	case blkWriteZeroes:
		d.unsynced.Store(true)
		if d.punch(r.off, r.length) != nil && writeZeros(d.File, r.off, r.length) != nil {
			return eIO
		}
	}
	return 0
}

func status(err error) int32 {
	if err != nil {
		return eIO
	}
	return 0
}

// readAll reads bufs from an image at off, one after the other, and zeroes
// what lies past its end.
func readAll(image io.ReaderAt, bufs [][]byte, off int64) error {
	for _, b := range bufs {
		n, err := image.ReadAt(b, off)
		if err != nil && err != io.EOF {
			return err
		}
		clear(b[n:])
		off += int64(len(b))
	}
	return nil
}

// advance drops the first n bytes of bufs.
func advance(bufs [][]byte, n int) [][]byte {
	for len(bufs) > 0 && n >= len(bufs[0]) {
		n -= len(bufs[0])
		bufs = bufs[1:]
	}
	if n > 0 {
		bufs = append([][]byte{bufs[0][n:]}, bufs[1:]...)
	}
	return bufs
}

// errNoPunch is what punchHole says on a host or file system that does not
// free part of a file.
var errNoPunch = errors.New("the file system does not free part of a file")

// punch frees the range of the disk's file, which then reads as zeros, or
// says why not.
func (d *disk) punch(off, n int64) error {
	if d.noPunch.Load() {
		return errNoPunch
	}
	err := punchHole(d.File, off, n)
	if errors.Is(err, errNoPunch) {
		d.noPunch.Store(true)
	}
	return err
}

var zeros [256 << 10]byte

func writeZeros(f *os.File, off, n int64) error {
	for n > 0 {
		k := min(n, int64(len(zeros)))
		if _, err := f.WriteAt(zeros[:k], off); err != nil {
			return err
		}
		off, n = off+k, n-k
	}
	return nil
}

// startDisks gives each disk a worker, which serves the requests that the
// kernel hands it while the kernel goes on, for a guest of cpus CPUs.
// notify is blockIO's. One worker a disk reads ahead faster than two, which
// can serve a file's requests out of their order.
func (m *machine) startDisks(cpus int, notify func()) {
	b := &m.blk
	b.wake, b.notify = make(chan struct{}, 1), notify
	b.direct = cpus > 1
	b.spin = runtime.GOMAXPROCS(0) > cpus+1
	for _, d := range m.disks {
		// The kernel has at most 32 requests of a disk in flight
		// (KWBLK_QUEUE_DEPTH), and so the queue never makes it wait.
		d.queue = make(chan *request, 64)
		b.workers.Add(1)
		go func() {
			defer b.workers.Done()
			for {
				r, ok := d.next(b.spin)
				if !ok {
					return
				}
				m.finish(r.at, d.serve(r))
				b.inflight.Add(-1)
			}
		}()
	}
}

// spin is how long a disk's worker looks for its next request, and the
// kernel's first CPU, where it would idle, for one that it waits on to
// finish, before they sleep: waking a thread takes longer than reading from
// the host's cache, and a guest that reads or writes a block at a time
// waits on each. They spin only where the host has processors to spare
// besides the guest's CPUs (blockIO.spin).
const spin = 50 * time.Microsecond

// next is the worker's next request, or false once there are none.
func (d *disk) next(spinning bool) (*request, bool) {
	for start := time.Now(); spinning && time.Since(start) < spin; {
		select {
		case r, ok := <-d.queue:
			return r, ok
		default:
		}
	}
	r, ok := <-d.queue
	return r, ok
}

// awaitBlock looks for a request to finish, for at most spin while one is
// in flight, and raises the interrupt for it; it says whether it did.
func (m *machine) awaitBlock() bool {
	b := &m.blk
	for start := time.Now(); b.spin && b.inflight.Load() > 0 && time.Since(start) < spin; {
		if b.pending.Load() > 0 || m.pending() {
			break
		}
	}
	return m.raiseBlockIRQ()
}

// stopDisks ends the workers once they have served what they were given.
// The kernel must not submit any more.
func (m *machine) stopDisks() {
	for _, d := range m.disks {
		if d.queue != nil {
			close(d.queue)
		}
	}
	m.blk.workers.Wait()
}

// finish keeps a worker's request for reap and has the kernel hear of it.
func (m *machine) finish(at uint64, status int32) {
	b := &m.blk
	b.mu.Lock()
	b.done = append(b.done, finished{at, status})
	b.pending.Add(1)
	b.mu.Unlock()
	if b.direct && m.raiseBlockIRQ() && b.notify != nil {
		b.notify()
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// raiseBlockIRQ interrupts the kernel for finished requests, once until it
// has reaped them all, and says whether it did. Without blockIO.direct,
// only the kernel's first CPU calls it.
func (m *machine) raiseBlockIRQ() bool {
	b := &m.blk
	if b.pending.Load() == 0 || !b.told.CompareAndSwap(false, true) {
		return false
	}
	m.raise(blockIRQ)
	return true
}

// reap is wasm_driver_block_reap: the next request that a worker finished,
// with its status written into it, or 0 when none is left.
func (m *machine) reap() uint64 {
	b := &m.blk
	b.mu.Lock()
	if b.next == len(b.done) {
		b.done, b.next = b.done[:0], 0
		b.told.Store(false)
		b.mu.Unlock()
		return 0
	}
	f := b.done[b.next]
	b.next++
	b.pending.Add(-1)
	b.mu.Unlock()
	m.mem.WriteUint32Le(f.at+28, uint32(f.status))
	return f.at
}

// Seed makes f the data disk of the kernel's compressed KWSPARS1 template:
// what f held is gone, f is as long as the template's disk, or as it was if
// that is longer, and only the template's nonzero blocks are written. f is
// then a sparse file, which takes no space but for those blocks and what
// the guest writes later, and gives back what the guest discards. On
// Windows, where a file is sparse only once it is marked so, Seed marks it
// where the file system has sparse files.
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
	if size > math.MaxInt64 {
		return fmt.Errorf("invalid data disk size %d", size)
	}
	indices := make([]uint64, n)
	if err = binary.Read(z, binary.LittleEndian, indices); err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err = f.Truncate(0); err != nil {
		return err
	}
	markSparse(f)
	if err = f.Truncate(max(st.Size(), int64(size))); err != nil {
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
	return Section(kernel, "roomette.datadisk")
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
