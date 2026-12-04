//go:build js

package a64

import (
	"fmt"
	"strconv"
	"syscall/js"
)

// A JSJIT is a WasmJIT whose blocks run in the JavaScript host's
// WebAssembly, beside the kernel's instance, whose memory is memory.
type JSJIT struct {
	*WasmJIT
	// Run is the runtime's run(cpu, regs): cpu_run until it returns
	// less than zero, and then Miss.
	Run js.Value
	// Clear is cpu_clear with the translator: it clears the exclusive
	// monitor, which the interpreter takes from the runtime.
	Clear js.Value
}

type jsHost struct {
	rt, table, imports js.Value
	mem                js.Value // a Uint8Array of the runtime's memory
}

func bytesToJS(b []byte) js.Value {
	a := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(a, b)
	return a
}

// NewJSJIT makes the runtime in the host and a WasmJIT for it. ram is the
// copy of memory that mirror keeps, and ref the interpreter.
func NewJSJIT(memory js.Value, ram []byte, mirror *Mirror, ref *Interpreter) (j *JSJIT, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("a64: the WebAssembly runtime: %v", r)
		}
	}()
	wa := js.Global().Get("WebAssembly")
	mem := wa.Get("Memory").New(map[string]any{"initial": WasmJITPages, "maximum": WasmJITPages})
	table := wa.Get("Table").New(map[string]any{"element": "anyfunc", "initial": 4096})
	env := map[string]any{"memory": memory, "jit": mem, "table": table}
	rt := wa.Get("Instance").New(wa.Get("Module").New(bytesToJS(WasmRuntime())), map[string]any{"env": env}).Get("exports")
	imports := js.ValueOf(map[string]any{
		"env": map[string]any{"memory": memory, "jit": mem},
		"rt":  map[string]any{"fill": rt.Get("fill")},
	})
	h := &jsHost{rt: rt, table: table, imports: imports, mem: js.Global().Get("Uint8Array").New(mem.Get("buffer"))}
	return &JSJIT{WasmJIT: NewWasmJIT(ram, mirror, ref, h), Run: rt.Get("run"), Clear: rt.Get("clear")}, nil
}

func (h *jsHost) Monitor() uint64 {
	var b [8]byte
	js.CopyBytesToGo(b[:], h.mem.Call("subarray", wjExcl, wjExcl+8))
	return le.Uint64(b[:])
}

func (h *jsHost) SetMonitor(v uint64) {
	var b [8]byte
	le.PutUint64(b[:], v)
	js.CopyBytesToJS(h.mem.Call("subarray", wjExcl, wjExcl+8), b[:])
}

func (h *jsHost) Load(module []byte, base, n int) {
	wa := js.Global().Get("WebAssembly")
	inst := wa.Get("Instance").New(wa.Get("Module").New(bytesToJS(module)), h.imports)
	ex := inst.Get("exports")
	if have := h.table.Get("length").Int(); have < base+n {
		h.table.Call("grow", base+n-have+4096)
	}
	for k := range n {
		h.table.Call("set", base+k, ex.Get("b"+strconv.Itoa(k)))
	}
}

func (h *jsHost) Call(name string, args ...uint32) {
	a := make([]any, len(args))
	for i, v := range args {
		a[i] = int32(v)
	}
	h.rt.Call(name, a...)
}
