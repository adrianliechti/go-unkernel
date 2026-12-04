//go:build js && wasm

// Command cpu is the guest CPU of the browser example: the AArch64 and
// x86-64 interpreters, compiled to WebAssembly. The page's worker runs the
// kernel and calls these for its cpu_* imports (see ../web/worker.js).
//
// The kernel's memory is a WebAssembly.Memory that this module cannot
// address, so the interpreters work on a copy (a64.Mirror): each call
// fetches the pages it touches and writes back the ones it changed.
//
// AArch64 and x86-64 code is translated to WebAssembly besides (wasmjit):
// the translated blocks use the kernel's memory itself, and cpu_run and
// cpu_x64_run call the translators' runtimes first and this module (miss,
// missX64) only for what those leave.
package main

import (
	"encoding/json"
	"strconv"
	"syscall/js"

	"github.com/adrianliechti/roomette/internal/a64"
	"github.com/adrianliechti/roomette/internal/guest"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	"github.com/adrianliechti/roomette/internal/x64"
)

type host struct {
	memory js.Value // the kernel's WebAssembly.Memory
	view   js.Value // a Uint8Array of its buffer
	ram    []byte
	mirror *a64.Mirror
	cpu    *guest.CPU
	jit    *wasmjit.JS // AArch64
	x86    *wasmjit.JS
	isa    uint64 // the features the AArch64 blocks were made for, once set
}

// jits are the translators there are.
func (h *host) jits() []*wasmjit.JS {
	var j []*wasmjit.JS
	for _, t := range []*wasmjit.JS{h.jit, h.x86} {
		if t != nil {
			j = append(j, t)
		}
	}
	return j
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
		// attach(memory, jit) gives this the kernel's memory, before it
		// runs. With jit, it returns the translators' {run, runX64,
		// clear}, or null if the browser cannot run them: run(cpu, regs)
		// and runX64 for cpu_run and cpu_x64_run to call first, and clear
		// for cpu_clear. A jit of "timed" has the translators measure
		// their times for jitStats.
		"attach": js.FuncOf(func(_ js.Value, args []js.Value) any {
			h.memory = args[0]
			h.view = js.Global().Get("Uint8Array").New(h.memory.Get("buffer"))
			size := uint64(h.view.Get("byteLength").Int())
			h.ram = make([]byte, size)
			h.mirror = a64.NewMirror(size>>12, func(p uint64) {
				js.CopyBytesToGo(h.ram[p<<12:][:1<<12], h.page(p))
			})
			h.cpu = guest.New(h.ram, h.mirror)
			if len(args) < 2 || !args[1].Truthy() {
				return nil
			}
			written := func(page []byte) {
				for _, j := range h.jits() {
					j.Written(page)
				}
			}
			ref := h.cpu.Interpreter()
			var err error
			if h.jit, err = wasmjit.NewJS(h.memory, h.ram, h.mirror.Touch, a64.NewWasmISA(ref, written)); err == nil {
				h.x86, err = wasmjit.NewJS(h.memory, h.ram, h.mirror.Touch, x64.NewWasmISA(h.cpu.X86(), h.mirror.Touch))
			}
			if err != nil {
				js.Global().Get("console").Call("warn", err.Error())
				h.jit, h.x86 = nil, nil
				return nil
			}
			for _, j := range h.jits() {
				j.Timed = args[1].String() == "timed"
			}
			return js.ValueOf(map[string]any{"run": h.jit.Run, "runX64": h.x86.Run, "clear": h.jit.Clear})
		}),
		// miss(cpu, regs, why) and missX64 are what the translators' run
		// left: why is what it returned.
		"miss":    fn(func(a []js.Value) any { return h.jit.Miss(uint32(a[0].Int()), uint32(a[1].Int()), a[2].Int()) }),
		"missX64": fn(func(a []js.Value) any { return h.x86.Miss(uint32(a[0].Int()), uint32(a[1].Int()), a[2].Int()) }),
		"jitStats": js.FuncOf(func(js.Value, []js.Value) any {
			if h.jit == nil {
				return nil
			}
			b, _ := json.Marshal(map[string]any{"a64": h.jit.Stats, "x64": h.x86.Stats})
			return string(b)
		}),
		"run":    fn(func(a []js.Value) any { return h.cpu.Run(uint32(u64(a[0])), uint32(u64(a[1]))) }),
		"runX64": fn(func(a []js.Value) any { return h.cpu.RunX64(uint32(u64(a[0])), uint32(u64(a[1]))) }),
		"flush": fn(func(a []js.Value) any {
			h.cpu.Flush(u64(a[0]), u64(a[1]))
			for _, j := range h.jits() {
				j.Flush(u64(a[0]), u64(a[1]))
			}
			return nil
		}),
		"clear": fn(func(a []js.Value) any { h.cpu.Clear(); return nil }),
		"setISA": fn(func(a []js.Value) any {
			mask := h.cpu.SetISA(u64(a[0]))
			if h.jit != nil && mask != h.isa {
				h.isa = mask
				h.jit.Reset()
			}
			return str(mask)
		}),
		"x64ISA": fn(func(a []js.Value) any { return str(h.cpu.X64ISA()) }),
		"setX64ISA": fn(func(a []js.Value) any {
			mask := h.cpu.SetX64ISA(u64(a[0]))
			if h.x86 != nil {
				h.x86.Reset()
			}
			return str(mask)
		}),
		"loadSegment": fn(func(a []js.Value) any {
			return str(h.cpu.LoadSegment(uint32(u64(a[0])), uint32(u64(a[1])), uint32(u64(a[2]))))
		}),
	}
	js.Global().Set("roometteCPU", js.ValueOf(api))
	select {}
}
