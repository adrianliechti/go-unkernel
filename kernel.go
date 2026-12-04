// Package roomette runs a Linux guest inside a Go process.
package roomette

import (
	"context"
	_ "embed"
	"encoding/binary"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"time"
)

//go:embed bundle/roomette.wasm
var Bundle []byte

type Config struct {
	Kernel    []byte
	InitFiles map[string][]byte
	Disks     []Disk
	Console   io.Writer
	Network   *Network
	// Memory is the guest's memory in bytes: a multiple of 64 KiB, from
	// MinMemory to MaxMemory. 0 means DefaultMemory. Only the pages the
	// guest touches take the host's memory.
	Memory int64
}

// The guest's memory: what Config.Memory may be, and what it is if 0.
// The kernel addresses its memory with 32 bits, so it reaches 4 GiB.
const (
	MinMemory     = 64 << 20
	MaxMemory     = 4 << 30
	DefaultMemory = 3 << 30
)

const (
	wasiBadFile = 8
	wasiFault   = 21
	wasiInvalid = 28
	wasiIO      = 29
	wasiNoEntry = 44
)

// ram is the guest's memory. A read or write outside it reports false.
type ram []byte

func (r ram) in(offset, n uint32) bool { return uint64(offset)+uint64(n) <= uint64(len(r)) }

func (r ram) Read(offset, n uint32) ([]byte, bool) {
	return r.records(offset, n, 1)
}

func (r ram) records(offset, count, stride uint32) ([]byte, bool) {
	end := uint64(offset) + uint64(count)*uint64(stride)
	if end > uint64(len(r)) {
		return nil, false
	}
	return r[offset:end:end], true
}

func (r ram) ReadUint32Le(offset uint32) (uint32, bool) {
	if !r.in(offset, 4) {
		return 0, false
	}
	return binary.LittleEndian.Uint32(r[offset:]), true
}

func (r ram) Write(offset uint32, v []byte) bool {
	if !r.in(offset, uint32(len(v))) {
		return false
	}
	copy(r[offset:], v)
	return true
}

func (r ram) WriteUint8(offset uint32, v byte) bool {
	if !r.in(offset, 1) {
		return false
	}
	r[offset] = v
	return true
}

func (r ram) WriteUint32Le(offset, v uint32) bool {
	if !r.in(offset, 4) {
		return false
	}
	binary.LittleEndian.PutUint32(r[offset:], v)
	return true
}

func (r ram) WriteUint64Le(offset uint32, v uint64) bool {
	if !r.in(offset, 8) {
		return false
	}
	binary.LittleEndian.PutUint64(r[offset:], v)
	return true
}

// hostTime is how often the kernel called one function of the host and how
// long that took in all.
type hostTime struct {
	calls int
	bytes uint64
	d     time.Duration
}

type machine struct {
	mem      ram
	disks    []Disk
	unsynced []bool        // per disk: written since its last flush
	diskTime [][3]hostTime // with ROOMETTE_NATIVE_STATS, per disk: reads, writes, flushes
	net      *Network
	irq      uint32
	boot     time.Time
	finished chan error
}

func knownDevice(n string) bool {
	switch n {
	case "wasm_switch_to", "wasm_snapshot_point", "wasm_dump_stacktrace":
		return true
	}
	for _, d := range []string{"block_", "console_", "net_", "fb_", "input_", "sound_", "virtio_", "vsock_", "shm_"} {
		if strings.HasPrefix(n, "wasm_driver_"+d) {
			return true
		}
	}
	return false
}
func (m *machine) device(name string, s []uint64) {
	switch name {
	case "wasm_driver_block_info":
		m.blockInfo(s)
	case "wasm_driver_block_submit":
		m.submit(s)
	case "wasm_driver_net_init", "wasm_driver_net_send", "wasm_driver_net_rx_len", "wasm_driver_net_recv":
		m.network(name, s)
	case "wasm_dump_stacktrace":
		m.mem.WriteUint8(uint32(s[0]), 0)
	case "wasm_driver_console_size":
		s[0] = 80 | 24<<16
	case "wasm_driver_fb_init", "wasm_driver_input_init", "wasm_driver_sound_init", "wasm_driver_vsock_init", "wasm_driver_shm_init", "wasm_driver_virtio_init":
		s[0] = ^uint64(18) // -ENODEV
	default:
		// Remaining imports query inactive devices or reap synchronous I/O.
		if len(s) > 0 {
			s[0] = 0
		}
	}
}

// poll_oneoff is the kernel idle loop. A device interrupt wakes it even
// when the requested clock timeout has not expired.
func (m *machine) poll(ctx context.Context, subs, events, n, count uint32) uint32 {
	if n == 0 {
		return wasiInvalid
	}
	subscriptions, ok := m.mem.records(subs, n, 48)
	event, valid := m.mem.Read(events, 32)
	if !ok || !valid || !m.mem.WriteUint32Le(count, 0) {
		return wasiFault
	}
	var clock []byte
	shortest := time.Duration(math.MaxInt64)
	for len(subscriptions) > 0 {
		sub := subscriptions[:48]
		subscriptions = subscriptions[48:]
		if sub[8] != 0 {
			continue
		}
		ns := binary.LittleEndian.Uint64(sub[24:])
		if binary.LittleEndian.Uint16(sub[40:])&1 != 0 {
			now := uint64(time.Since(m.boot))
			if binary.LittleEndian.Uint32(sub[16:]) == 0 {
				now = uint64(time.Now().UnixNano())
			}
			ns -= min(ns, now)
		}
		delay := time.Duration(min(ns, math.MaxInt64))
		if delay <= shortest {
			shortest, clock = delay, sub
		}
	}
	var notify <-chan struct{}
	if m.net != nil {
		if len(m.net.peek()) > 0 {
			m.raiseNetworkIRQ()
			return 0
		}
		notify = m.net.wake
	}
	if shortest > 0 {
		t := time.NewTimer(shortest)
		defer t.Stop()
		select {
		case <-ctx.Done():
			runtime.Goexit()
		case <-notify:
			m.raiseNetworkIRQ()
			return 0
		case <-t.C:
		}
	}
	if clock != nil {
		copy(event, clock[:8]) // userdata
		clear(event[8:])
		m.mem.WriteUint32Le(count, 1)
	}
	return 0
}

// KernelBytes uses the release embedded in the executable by default.
func KernelBytes(path string) ([]byte, error) {
	if path == "" {
		return Bundle, nil
	}
	return os.ReadFile(path)
}
