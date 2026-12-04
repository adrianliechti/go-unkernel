package a64

import "github.com/adrianliechti/roomette/internal/wasm"

// WasmISA is AArch64 for the JIT of internal/wasm: the translator to WebAssembly
// (wasm_translate.go) and the interpreter for what it leaves.
type WasmISA struct{ ref *Interpreter }

// NewWasmISA makes the architecture for a JIT whose interpreter is ref. The
// JIT has to hear of the interpreter's stores: written is called with the
// page of each.
func NewWasmISA(ref *Interpreter, written func(page []byte)) *WasmISA {
	ref.SetForeign(func(page []byte) bool { written(page); return false })
	return &WasmISA{ref: ref}
}

func (a *WasmISA) PC() uint32    { return regPC }
func (a *WasmISA) Guard() int32  { return -1 }
func (a *WasmISA) Align() uint64 { return 4 }

// Data are the S-boxes of AES, which translated code finds at
// wasm.DataAt and 256 bytes on.
func (a *WasmISA) Data() []byte { return append(aesSbox[:], aesInvSbox[:]...) }

var _ wasm.ISA = (*WasmISA)(nil)

func (a *WasmISA) ExecPage(pc uint64) []byte { return a.ref.UserPage(pc, accExec) }

func (a *WasmISA) Translate(page []byte, off uint64) (wasm.Func, int, []uint64) {
	return translateWasm(page, off, a.ref.isa, 0)
}

func (a *WasmISA) Takes(page []byte, off uint64) bool { return wasmTranslates(page, off, a.ref.isa) }

func (a *WasmISA) Interpret(cpu, regs uint32, limit uint64, stop func(pc uint64) bool, monitor *uint64) int {
	a.ref.monitor, a.ref.stop = *monitor, stop
	ev := a.ref.Run(cpu, regs, limit)
	*monitor, a.ref.stop = a.ref.monitor, nil
	return ev
}
