//go:build js

// Package jittest is what the tests of the translators to WebAssembly
// share: a guest's memory with page tables as the kernel would have them
// (Machine), and that memory in a WebAssembly.Memory with a JIT on a mirror
// of it (Guest), as a browser has them. The tests run in Node (GOOS=js).
package jittest

import (
	"encoding/binary"
	"fmt"
	"syscall/js"
	"testing"

	"github.com/adrianliechti/roomette/internal/mmu"
	"github.com/adrianliechti/roomette/internal/wasmjit"
)

var le = binary.LittleEndian

// Where a Machine has what: its struct kw_cpu, the task's registers, the
// page tables, and the guest addresses of its code, data and stack.
const (
	CPU    = 0x1000
	Regs   = 0x2000
	PGD    = 0x10000
	Code   = 0x400000
	Data   = 0x800000
	Stack  = 0x7ff000
	Size   = 1 << 20
	Budget = 1 << 24
)

// Offsets in struct kw_cpu.
const (
	CPUPGD    = 8
	CPUBudget = 24
	CPUCount  = 32
)

// A Machine is guest memory with page tables, a struct kw_cpu and a task's
// registers, as the kernel would have them.
type Machine struct {
	RAM  []byte
	next uint64
}

// NewMachine makes a machine with two pages of code that the page tables
// allow what codeFlags say, two of data and one of stack.
func NewMachine(codeFlags uint64) *Machine {
	m := &Machine{RAM: make([]byte, Size), next: PGD + 0x1000}
	le.PutUint64(m.RAM[CPU+CPUPGD:], PGD)
	m.MapPage(Code, codeFlags)
	m.MapPage(Code+0x1000, codeFlags)
	m.MapPage(Data, mmu.R|mmu.W|mmu.D)
	m.MapPage(Data+0x1000, mmu.R|mmu.W|mmu.D)
	m.MapPage(Stack, mmu.R|mmu.W|mmu.D)
	return m
}

// MapPage maps a new page at va with flags, for user code, and returns
// where it is.
func (m *Machine) MapPage(va, flags uint64) uint64 {
	table := uint64(PGD)
	for level := 3; level > 0; level-- {
		at := table + (va>>(12+9*uint(level))&511)*8
		pte := le.Uint64(m.RAM[at:])
		if pte == 0 {
			pte = m.next>>12<<10 | mmu.V
			m.next += 0x1000
			le.PutUint64(m.RAM[at:], pte)
		}
		table = pte >> 10 << 12
	}
	phys := m.next
	m.next += 0x1000
	le.PutUint64(m.RAM[table+(va>>12&511)*8:], phys>>12<<10|flags|mmu.V|mmu.U|mmu.A)
	return phys
}

// Phys is where the page tables have guest address va.
func (m *Machine) Phys(va uint64) uint64 {
	pt := mmu.Tables{RAM: m.RAM, PGD: PGD}
	ppn, ok := pt.Walk(va, mmu.V)
	if !ok {
		panic(fmt.Sprintf("%#x is not mapped", va))
	}
	return ppn<<12 | va&0xfff
}

// A Guest is the kernel's memory in a WebAssembly.Memory, and a JIT on a
// mirror of it.
type Guest struct {
	Mem, View js.Value
	RAM       []byte
	Mirror    *mmu.Mirror
	JIT       *wasmjit.JS
}

// NewGuest makes the guest whose memory starts as image. Start gives it
// its JIT.
func NewGuest(image []byte) *Guest {
	g := &Guest{RAM: make([]byte, len(image))}
	g.Mem = js.Global().Get("WebAssembly").Get("Memory").New(map[string]any{"initial": len(image) >> 16})
	g.View = js.Global().Get("Uint8Array").New(g.Mem.Get("buffer"))
	js.CopyBytesToJS(g.View, image)
	g.Mirror = mmu.NewMirror(uint64(len(image))>>12, func(p uint64) {
		js.CopyBytesToGo(g.RAM[p<<12:][:4096], g.View.Call("subarray", p<<12, (p+1)<<12))
	})
	return g
}

// Start makes the guest's JIT, of isa, which translates what it has
// reached hot times.
func (g *Guest) Start(t testing.TB, isa wasmjit.ISA, hot uint32) {
	jit, err := wasmjit.NewJS(g.Mem, g.RAM, g.Mirror.Touch, isa)
	if err != nil {
		t.Fatal(err)
	}
	jit.Hot = hot
	g.JIT = jit
}

// Call runs f as the host runs Go: on a mirror made current, whose writes
// go back after.
func (g *Guest) Call(f func() int) int {
	g.Mirror.Begin()
	r := f()
	for _, p := range g.Mirror.Written {
		js.CopyBytesToJS(g.View.Call("subarray", p<<12, (p+1)<<12), g.RAM[p<<12:][:4096])
	}
	return r
}

// CPURun is the kernel's cpu_run: translated code, and the JIT for what it
// misses, until an event.
func (g *Guest) CPURun() int {
	for n := 0; ; n++ {
		if n == 100000 {
			panic(fmt.Sprintf("cpu_run does not end: %+v", g.JIT.Stats))
		}
		ev := g.JIT.Run.Invoke(CPU, Regs).Int()
		if ev >= 0 {
			return ev
		}
		ev = g.Call(func() int { return g.JIT.Miss(CPU, Regs, ev) })
		if ev >= 0 {
			return ev
		}
	}
}

// Write writes b at at of the guest's memory, and Read reads n bytes there.
func (g *Guest) Write(at int, b []byte) {
	js.CopyBytesToJS(g.View.Call("subarray", at, at+len(b)), b)
}

func (g *Guest) Read(at, n int) []byte {
	b := make([]byte, n)
	js.CopyBytesToGo(b, g.View.Call("subarray", at, at+n))
	return b
}

// Put and Get write and read eight bytes.
func (g *Guest) Put(at int, v uint64) { g.Write(at, le.AppendUint64(nil, v)) }
func (g *Guest) Get(at int) uint64    { return le.Uint64(g.Read(at, 8)) }

// Memory is a copy of all of the guest's memory.
func (g *Guest) Memory() []byte { return g.Read(0, g.View.Get("length").Int()) }

// A Step is what one cpu_run ended with.
type Step struct {
	Event uint64
	PC    uint64
}

// Run runs the guest, cpu_run by cpu_run with slice instructions each,
// until an event other than budget, the budget's. The pc is at pcAt of the
// registers.
func (g *Guest) Run(slice uint64, pcAt int, budget uint64) []Step {
	var steps []Step
	for len(steps) < 100000 {
		g.Put(CPU+CPUBudget, slice)
		ev := uint64(g.CPURun())
		steps = append(steps, Step{ev, g.Get(Regs + pcAt)})
		if ev != budget {
			break
		}
	}
	return steps
}
