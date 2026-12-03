//go:build js && wasm

// Command cpu is the guest CPU of the browser example: the AArch64 and
// x86-64 interpreters, compiled to WebAssembly. The page's worker runs the
// kernel and calls these for its cpu_* imports (see ../web/worker.js).
//
// The kernel's memory is a WebAssembly.Memory that this module cannot
// address, so the interpreters work on a copy (a64.Mirror): each call
// fetches the pages it touches and writes back the ones it changed.
package main

import (
	"strconv"
	"syscall/js"

	"github.com/adrianliechti/roomette/internal/a64"
	"github.com/adrianliechti/roomette/internal/guest"
)

type host struct {
	memory js.Value // the kernel's WebAssembly.Memory
	view   js.Value // a Uint8Array of its buffer
	ram    []byte
	mirror *a64.Mirror
	cpu    *guest.CPU
}

func (h *host) bytes() js.Value {
	if h.view.Get("byteLength").Int() == 0 {
		h.view = js.Global().Get("Uint8Array").New(h.memory.Get("buffer"))
	}
	return h.view
}

func (h *host) page(p uint64) js.Value {
	return h.bytes().Call("subarray", p<<12, (p+1)<<12)
}

// call runs f on a copy of the kernel's memory that is current, and writes
// back the pages that it changed.
func (h *host) call(f func() any) any {
	h.mirror.Begin()
	v := f()
	for _, p := range h.mirror.Written {
		js.CopyBytesToJS(h.page(p), h.ram[p<<12:][:1<<12])
	}
	return v
}

func u64(v js.Value) uint64 {
	if v.Type() == js.TypeString {
		n, _ := strconv.ParseUint(v.String(), 10, 64)
		return n
	}
	return uint64(v.Float())
}

func str(v uint64) string { return strconv.FormatUint(v, 10) }

func main() {
	h := &host{}
	fn := func(f func(args []js.Value) any) js.Func {
		return js.FuncOf(func(_ js.Value, args []js.Value) any { return h.call(func() any { return f(args) }) })
	}
	api := map[string]any{
		// attach(memory) gives this the kernel's memory, before it runs.
		"attach": js.FuncOf(func(_ js.Value, args []js.Value) any {
			h.memory = args[0]
			h.view = js.Global().Get("Uint8Array").New(h.memory.Get("buffer"))
			size := uint64(h.view.Get("byteLength").Int())
			h.ram = make([]byte, size)
			h.mirror = a64.NewMirror(size>>12, func(p uint64) {
				js.CopyBytesToGo(h.ram[p<<12:][:1<<12], h.page(p))
			})
			h.cpu = guest.New(h.ram, h.mirror)
			return nil
		}),
		"run":       fn(func(a []js.Value) any { return h.cpu.Run(uint32(u64(a[0])), uint32(u64(a[1]))) }),
		"runX64":    fn(func(a []js.Value) any { return h.cpu.RunX64(uint32(u64(a[0])), uint32(u64(a[1]))) }),
		"flush":     fn(func(a []js.Value) any { h.cpu.Flush(u64(a[0]), u64(a[1])); return nil }),
		"clear":     fn(func(a []js.Value) any { h.cpu.Clear(); return nil }),
		"setISA":    fn(func(a []js.Value) any { return str(h.cpu.SetISA(u64(a[0]))) }),
		"x64ISA":    fn(func(a []js.Value) any { return str(h.cpu.X64ISA()) }),
		"setX64ISA": fn(func(a []js.Value) any { return str(h.cpu.SetX64ISA(u64(a[0]))) }),
		"loadSegment": fn(func(a []js.Value) any {
			return str(h.cpu.LoadSegment(uint32(u64(a[0])), uint32(u64(a[1])), uint32(u64(a[2]))))
		}),
	}
	js.Global().Set("roometteCPU", js.ValueOf(api))
	select {}
}
