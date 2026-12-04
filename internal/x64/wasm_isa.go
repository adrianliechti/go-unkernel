package x64

import "github.com/adrianliechti/roomette/internal/wasm"

// WasmISA is x86-64 for the JIT of internal/wasm: the translator to WebAssembly
// (wasm_translate.go) and the interpreter for what it leaves.
type WasmISA struct {
	cpu   *CPU
	touch func(off, n uint64, write bool)
}

// NewWasmISA makes the architecture for a JIT whose interpreter is cpu. If
// cpu's memory is a copy of the kernel's, touch makes parts of it current
// (mmu.Mirror's Touch).
func NewWasmISA(cpu *CPU, touch func(off, n uint64, write bool)) *WasmISA {
	return &WasmISA{cpu: cpu, touch: touch}
}

func (a *WasmISA) PC() uint32                         { return xrRIP }
func (a *WasmISA) Guard() int32                       { return xrCompat }
func (a *WasmISA) Align() uint64                      { return 1 }
func (a *WasmISA) Data() []byte                       { return nil }
func (a *WasmISA) Takes(page []byte, off uint64) bool { return false }
func (a *WasmISA) ExecPage(pc uint64) []byte          { return a.cpu.mem.UserPage(pc, 2) }

func (a *WasmISA) Translate(page []byte, off uint64) (wasm.Func, int, []uint64) {
	return translateWasm(a.cpu, page, off)
}

// Interpret runs the interpreter with the budget in struct kw_cpu cut to
// limit, and then gives back what it did not use.
func (a *WasmISA) Interpret(cpu, regs uint32, limit uint64, stop func(pc uint64) bool, monitor *uint64) int {
	c := a.cpu
	if a.touch != nil {
		a.touch(uint64(cpu), 64, true)
		a.touch(uint64(regs), x64Frame, true)
		if irq := le.Uint64(c.ram[uint64(cpu)+16:]); irq != 0 {
			a.touch(irq, 4, false)
		}
	}
	b := c.ram[uint64(cpu):][:64]
	budget := le.Uint64(b[24:])
	cut := min(limit, budget)
	le.PutUint64(b[24:], cut)
	c.stop = stop
	ev := c.Run(cpu, regs)
	c.stop = nil
	used := cut - le.Uint64(b[24:])
	le.PutUint64(b[24:], budget-used)
	return int(ev)
}

// x64Frame is the size of struct kw_x64_regs.
const x64Frame = 992

var _ wasm.ISA = (*WasmISA)(nil)
