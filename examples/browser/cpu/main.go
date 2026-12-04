//go:build js && wasm

// Command cpu is the guest CPU of the browser example: the AArch64 and
// x86-64 interpreters, compiled to WebAssembly. The page's worker runs the
// kernel and calls these for its cpu_* imports (see ../web/worker.js).
//
// The kernel's memory is a WebAssembly.Memory that this module cannot
// address, so the interpreters work on a copy (a64.Mirror): each call
// fetches the pages it touches and writes back the ones it changed.
//
// AArch64 code is translated to WebAssembly besides (a64.JSJIT): the
// translated blocks use the kernel's memory itself, and cpu_run calls the
// translator's runtime first and this module (miss) only for what that
// leaves.
package main

import (
	"encoding/json"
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
	jit    *a64.JSJIT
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
		// runs. With jit, it returns the translator's {run, clear}, or null
		// if the browser cannot run it: run(cpu, regs) for cpu_run to call
		// first, and clear for cpu_clear. A jit of "timed" has the
		// translator measure its times for jitStats.
		"attach": js.FuncOf(func(_ js.Value, args []js.Value) any {
			h.memory = args[0]
			h.view = js.Global().Get("Uint8Array").New(h.memory.Get("buffer"))
			size := uint64(h.view.Get("byteLength").Int())
			h.ram = make([]byte, size)
			h.mirror = a64.NewMirror(size>>12, func(p uint64) {
				js.CopyBytesToGo(h.ram[p<<12:][:1<<12], h.page(p))
			})
			h.cpu = guest.New(h.ram, h.mirror)
			if len(args) > 1 && args[1].Truthy() {
				jit, err := a64.NewJSJIT(h.memory, h.ram, h.mirror, h.cpu.Interpreter())
				if err != nil {
					js.Global().Get("console").Call("warn", err.Error())
					return nil
				}
				jit.Timed = args[1].String() == "timed"
				h.jit = jit
				return js.ValueOf(map[string]any{"run": jit.Run, "clear": jit.Clear})
			}
			return nil
		}),
		// miss(cpu, regs, why) is what the translator's run left: why is
		// what it returned.
		"miss": fn(func(a []js.Value) any { return h.jit.Miss(uint32(a[0].Int()), uint32(a[1].Int()), a[2].Int()) }),
		"jitStats": js.FuncOf(func(js.Value, []js.Value) any {
			if h.jit == nil {
				return nil
			}
			b, _ := json.Marshal(h.jit.Stats)
			return string(b)
		}),
		"run":    fn(func(a []js.Value) any { return h.cpu.Run(uint32(u64(a[0])), uint32(u64(a[1]))) }),
		"runX64": fn(func(a []js.Value) any { return h.cpu.RunX64(uint32(u64(a[0])), uint32(u64(a[1]))) }),
		"flush": fn(func(a []js.Value) any {
			h.cpu.Flush(u64(a[0]), u64(a[1]))
			if h.jit != nil {
				h.jit.Flush(u64(a[0]), u64(a[1]))
			}
			return nil
		}),
		"clear": fn(func(a []js.Value) any { h.cpu.Clear(); return nil }),
		"setISA": fn(func(a []js.Value) any {
			mask := h.cpu.SetISA(u64(a[0]))
			if h.jit != nil {
				h.jit.SetISA(mask)
			}
			return str(mask)
		}),
		"x64ISA":    fn(func(a []js.Value) any { return str(h.cpu.X64ISA()) }),
		"setX64ISA": fn(func(a []js.Value) any { return str(h.cpu.SetX64ISA(u64(a[0]))) }),
		"loadSegment": fn(func(a []js.Value) any {
			return str(h.cpu.LoadSegment(uint32(u64(a[0])), uint32(u64(a[1])), uint32(u64(a[2]))))
		}),
	}
	js.Global().Set("roometteCPU", js.ValueOf(api))
	select {}
}
