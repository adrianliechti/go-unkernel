//go:build js

package wasm

import (
	"fmt"
	"sync"
	"syscall/js"
)

// A JS is a JIT whose blocks run in the JavaScript host's WebAssembly,
// beside the kernel's instance, whose memory is memory.
type JS struct {
	*JIT
	// Run is the runtime's run(cpu, regs): cpu_run until it returns
	// less than zero, and then Miss.
	Run js.Value
	// Clear is cpu_clear with the translator: it clears the exclusive
	// monitor, which the interpreter takes from the runtime.
	Clear js.Value
	// FlushRuntime is the runtime's flush(lo, hi, endLo, endHi), for a
	// host that tells the JIT of it later (Flushed).
	FlushRuntime js.Value
	// Runtime has the runtime's exports and, as slots, an Int32Array of
	// its memory: slots[MissHPSlot] and slots[SpacesSlot] are what MissAt
	// takes.
	Runtime, Slots js.Value
}

// Where in the runtime's memory, in 32-bit words, run leaves what MissAt
// takes.
const (
	MissHPSlot = wjMissHP / 4
	SpacesSlot = wjSpaces / 4
)

type jsHost struct {
	rt, table, imports js.Value
	mem                js.Value // a Uint8Array of the runtime's memory
	// loader compiles the module in its stage and puts the module's
	// functions in the table, in JavaScript: a value of syscall/js has a
	// finalizer, and a module made with them takes a dozen.
	loader, load js.Value
	stage        js.Value // the loader's array of a module's bytes
	staged       int      // its length
	// fns are the runtime's functions that Call has called, by name: a
	// name is a string of JavaScript made anew each time it is looked up.
	fns  map[string]js.Value
	args []any
}

// loaderJS makes the loader: stage(n) is an array of at least n bytes,
// load(len, base, n) instantiates the module of len bytes in it and puts
// its functions b0 to b(n-1) in the table from base on.
const loaderJS = `let stage = new Uint8Array(1 << 16);
return {
  stage(n) {
    if (stage.length < n) stage = new Uint8Array(2 * n);
    return stage;
  },
  load(len, base, n) {
    const ex = new WebAssembly.Instance(new WebAssembly.Module(stage.subarray(0, len)), imports).exports;
    if (table.length < base + n) table.grow(base + n - table.length + 4096);
    for (let k = 0; k < n; k++) table.set(base + k, ex["b" + k]);
  },
};`

func bytesToJS(b []byte) js.Value {
	a := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(a, b)
	return a
}

// NewJS makes a runtime for isa in the host, and a JIT for it. ram is the
// kernel's memory, or a copy of it that touch keeps current.
func NewJS(memory js.Value, ram []byte, touch func(off, n uint64, write bool), isa ISA) (j *JS, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("wasm: the WebAssembly runtime: %v", r)
		}
	}()
	wa := js.Global().Get("WebAssembly")
	mem := wa.Get("Memory").New(map[string]any{"initial": Pages, "maximum": Pages})
	table := wa.Get("Table").New(map[string]any{"element": "anyfunc", "initial": 4096})
	env := map[string]any{"memory": memory, "jit": mem, "table": table}
	rt := wa.Get("Instance").New(wa.Get("Module").New(bytesToJS(Runtime(isa.PC(), isa.Guard(), isa.Align(), isa.Data()))), map[string]any{"env": env}).Get("exports")
	imports := js.ValueOf(map[string]any{
		"env": map[string]any{"memory": memory, "jit": mem, "table": table},
		"rt":  map[string]any{"fill": rt.Get("fill")},
	})
	isa.SetFeatures(HostFeatures())
	h := &jsHost{rt: rt, table: table, imports: imports, mem: js.Global().Get("Uint8Array").New(mem.Get("buffer"))}
	h.loader = js.Global().Get("Function").New("imports", "table", loaderJS).Invoke(imports, table)
	h.load = h.loader.Get("load")
	return &JS{JIT: New(ram, touch, isa, h), Run: rt.Get("run"), Clear: rt.Get("clear"), FlushRuntime: rt.Get("flush"),
		Runtime: rt, Slots: js.Global().Get("Int32Array").New(mem.Get("buffer"))}, nil
}

// HostFeatures finds out, once, what the host's WebAssembly does beyond
// what every translation needs.
var HostFeatures = sync.OnceValue(func() Features { return Features{FusedMulAdd: fusedMulAdd()} })

// fusedMulAdd says whether the relaxed multiply-adds of both formats round
// once: of (1+2^-30)^2 - (1+2^-29) the fused sum leaves 2^-60 and a
// rounded product 0, of the singles (1+2^-12)^2 - (1+2^-11) 2^-24 and 0.
// The operands are parameters, so that no compiler folds the sum its own
// way. An engine without relaxed SIMD refuses the module.
func fusedMulAdd() (fused bool) {
	defer func() {
		if recover() != nil {
			fused = false
		}
	}()
	var m Module
	for _, k := range []K{Single, Double} {
		splat, madd, extract, name := uint32(F32x4Splat), uint32(F32x4RelaxedMadd), uint32(F32x4Extract), "s"
		if k.Dbl {
			splat, madd, extract, name = F64x2Splat, F64x2RelaxedMadd, F64x2Extract, "d"
		}
		var c Code
		for l := range uint32(3) {
			c.LocalGet(l)
			c.SIMD(splat)
		}
		c.SIMD(madd)
		c.SIMDLane(extract, 0)
		c.End()
		ty := k.Ty()
		m.Export(name, KindFunc, m.Func(m.Type([]byte{ty, ty, ty}, []byte{ty}), nil, &c))
	}
	wa := js.Global().Get("WebAssembly")
	ex := wa.Get("Instance").New(wa.Get("Module").New(bytesToJS(m.Bytes()))).Get("exports")
	d := ex.Call("d", 1+0x1p-30, 1+0x1p-30, -(1 + 0x1p-29)).Float()
	s := ex.Call("s", 1+0x1p-12, 1+0x1p-12, -(1 + 0x1p-11)).Float()
	return d == 0x1p-60 && s == 0x1p-24
}

func (h *jsHost) Load(module []byte, base, n int) {
	if len(module) > h.staged {
		h.stage = h.loader.Call("stage", len(module))
		h.staged = h.stage.Length()
	}
	js.CopyBytesToJS(h.stage, module)
	h.load.Invoke(len(module), base, n)
}

func (h *jsHost) Call(name string, args ...uint32) {
	f, ok := h.fns[name]
	if !ok {
		if h.fns == nil {
			h.fns = map[string]js.Value{}
		}
		f = h.rt.Get(name)
		h.fns[name] = f
	}
	a := h.args[:0]
	for _, v := range args {
		a = append(a, int32(v))
	}
	h.args = a
	f.Invoke(a...)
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
