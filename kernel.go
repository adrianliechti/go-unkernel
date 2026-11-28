// Package unkernel hosts the headless unkernel Linux guest inside the Go process.
package unkernel

import (
	"context"
	_ "embed"
	"encoding/binary"
	"io"
	"os"
	"runtime"
	"strings"
	"time"
)

//go:embed bundle/unkernel.wasm
var Bundle []byte

type Config struct {
	Kernel    []byte
	InitFiles map[string][]byte
	Disks     []Disk
	Console   io.Writer
	Network   *Network
}

// ram is the guest's memory. A read or write outside it reports false.
type ram []byte

func (r ram) in(offset, n uint32) bool { return uint64(offset)+uint64(n) <= uint64(len(r)) }

func (r ram) Read(offset, n uint32) ([]byte, bool) {
	if !r.in(offset, n) {
		return nil, false
	}
	return r[offset : offset+n : offset+n], true
}

func (r ram) ReadUint8(offset uint32) (byte, bool) {
	if !r.in(offset, 1) {
		return 0, false
	}
	return r[offset], true
}

func (r ram) ReadUint16Le(offset uint32) (uint16, bool) {
	if !r.in(offset, 2) {
		return 0, false
	}
	return binary.LittleEndian.Uint16(r[offset:]), true
}

func (r ram) ReadUint32Le(offset uint32) (uint32, bool) {
	if !r.in(offset, 4) {
		return 0, false
	}
	return binary.LittleEndian.Uint32(r[offset:]), true
}

func (r ram) ReadUint64Le(offset uint32) (uint64, bool) {
	if !r.in(offset, 8) {
		return 0, false
	}
	return binary.LittleEndian.Uint64(r[offset:]), true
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

type machine struct {
	native   *native
	mem      ram
	disks    []Disk
	unsynced []bool        // per disk: written since its last flush
	diskTime [][3]hostTime // with UNKERNEL_NATIVE_STATS, per disk: reads, writes, flushes
	net      *Network
	irq      uint32
	boot     time.Time
	finished chan error
}

func knownDevice(n string) bool {
	switch n {
	case "wasm_switch_to", "wasm_snapshot_point", "wasm_dump_stacktrace", "kw_host_jit_caps", "kw_host_jit_free", "kw_host_jit_compile":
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
	case "kw_host_jit_caps":
		// kwemu would compile hot code to Wasm modules for the host to
		// compile again. This host translates guest code itself
		// (native.go) and has kwemu only interpret what is left.
		s[0] = 0
	case "kw_host_jit_free":
	case "kw_host_jit_compile":
		s[0] = ^uint64(0)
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
	var clock uint32
	var shortest time.Duration = 1<<63 - 1
	for i := range n {
		p := subs + i*48
		tag, _ := m.mem.ReadUint8(p + 8)
		if tag != 0 {
			continue
		}
		t, _ := m.mem.ReadUint64Le(p + 24)
		flags, _ := m.mem.ReadUint16Le(p + 40)
		delay := time.Duration(t)
		if flags&1 != 0 {
			id, _ := m.mem.ReadUint32Le(p + 16)
			if id == 0 {
				delay -= time.Duration(time.Now().UnixNano())
			} else {
				delay -= time.Since(m.boot)
			}
		}
		if delay <= shortest {
			shortest = delay
			clock = p
		}
	}
	m.mem.WriteUint32Le(count, 0)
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
	if clock != 0 {
		data, _ := m.mem.ReadUint64Le(clock)
		m.mem.Write(events, make([]byte, 32))
		m.mem.WriteUint64Le(events, data)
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
