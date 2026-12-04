//go:build js

package a64

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"runtime"
	"strconv"
	"syscall/js"
	"testing"

	"github.com/adrianliechti/roomette/internal/wasmjit"
)

// These tests run in Node (GOOS=js): the blocks run in its WebAssembly,
// against the interpreter on a copy of the same memory.
//
//	GOOS=js GOARCH=wasm go test -exec="$(go env GOROOT)/lib/wasm/go_js_wasm_exec" -run Wasm ./internal/a64

const (
	wtCPU    = 0x1000
	wtRegs   = 0x2000
	wtPGD    = 0x10000
	wtCode   = 0x400000
	wtData   = 0x800000
	wtStack  = 0x7ff000
	wtRAM    = 1 << 20
	wtBudget = 1 << 24
)

// A wmachine is guest memory with page tables, a struct kw_cpu and a
// struct kw_regs, as the kernel would have them.
type wmachine struct {
	ram  []byte
	next uint64
}

func newWMachine(codeFlags uint64) *wmachine {
	m := &wmachine{ram: make([]byte, wtRAM), next: wtPGD + 0x1000}
	le.PutUint64(m.ram[wtCPU+cpuPGD:], wtPGD)
	m.mapPage(wtCode, codeFlags)
	m.mapPage(wtCode+0x1000, codeFlags)
	m.mapPage(wtData, pteR|pteW|pteD)
	m.mapPage(wtData+0x1000, pteR|pteW|pteD)
	m.mapPage(wtStack, pteR|pteW|pteD)
	return m
}

func (m *wmachine) mapPage(va, flags uint64) uint64 {
	table := uint64(wtPGD)
	for level := 3; level > 0; level-- {
		at := table + (va>>(12+9*uint(level))&511)*8
		pte := le.Uint64(m.ram[at:])
		if pte == 0 {
			pte = m.next>>12<<10 | pteV
			m.next += 0x1000
			le.PutUint64(m.ram[at:], pte)
		}
		table = pte >> 10 << 12
	}
	phys := m.next
	m.next += 0x1000
	le.PutUint64(m.ram[table+(va>>12&511)*8:], phys>>12<<10|flags|pteV|pteU|pteA)
	return phys
}

func (m *wmachine) phys(va uint64) uint64 {
	pt := pageTables{ram: m.ram, pgd: wtPGD}
	ppn, ok := pt.walk(va, pteV)
	if !ok {
		panic(fmt.Sprintf("%#x is not mapped", va))
	}
	return ppn<<12 | va&0xfff
}

func (m *wmachine) code(at uint64, words []uint32) {
	for i, w := range words {
		le.PutUint32(m.ram[m.phys(at+4*uint64(i)):], w)
	}
}

func (m *wmachine) setReg(g int, v uint64) { le.PutUint64(m.ram[wtRegs+regOff(g):], v) }

// A step is what one cpu_run ended with.
type wstep struct {
	event uint32
	pc    uint64
}

// runRef runs the program on the interpreter, cpu_run by cpu_run with
// budget instructions each, until an event other than the budget's.
func runRef(ram []byte, budget uint64) []wstep {
	ref := NewInterpreter(ram, nil)
	var steps []wstep
	for len(steps) < 100000 {
		le.PutUint64(ram[wtCPU+cpuBudget:], budget)
		var ev int
		for {
			ev = ref.Run(wtCPU, wtRegs, le.Uint64(ram[wtCPU+cpuBudget:]))
			if ev != 0 || le.Uint64(ram[wtCPU+cpuBudget:]) == 0 {
				break
			}
		}
		steps = append(steps, wstep{uint32(ev), le.Uint64(ram[wtRegs+regPC:])})
		if ev != evBudget {
			break
		}
	}
	return steps
}

// A jsGuest is the kernel's memory in a WebAssembly.Memory, and a JSJIT on
// a mirror of it.
type jsGuest struct {
	mem, view js.Value
	ram       []byte
	mirror    *Mirror
	jit       *wasmjit.JS
}

func newJSGuest(t testing.TB, image []byte) *jsGuest {
	g := &jsGuest{ram: make([]byte, len(image))}
	g.mem = js.Global().Get("WebAssembly").Get("Memory").New(map[string]any{"initial": len(image) >> 16})
	g.view = js.Global().Get("Uint8Array").New(g.mem.Get("buffer"))
	js.CopyBytesToJS(g.view, image)
	g.mirror = NewMirror(uint64(len(image))>>12, func(p uint64) {
		js.CopyBytesToGo(g.ram[p<<12:][:4096], g.view.Call("subarray", p<<12, (p+1)<<12))
	})
	ref := NewInterpreter(g.ram, nil)
	ref.SetMirror(g.mirror)
	isa := NewWasmISA(ref, func(page []byte) { g.jit.Written(page) })
	jit, err := wasmjit.NewJS(g.mem, g.ram, g.mirror.Touch, isa)
	if err != nil {
		t.Fatal(err)
	}
	jit.Hot = wtHot
	g.jit = jit
	return g
}

// call runs f as the host runs Go: on a mirror made current, whose writes
// go back after.
func (g *jsGuest) call(f func() int) int {
	g.mirror.Begin()
	r := f()
	for _, p := range g.mirror.Written {
		js.CopyBytesToJS(g.view.Call("subarray", p<<12, (p+1)<<12), g.ram[p<<12:][:4096])
	}
	return r
}

func (g *jsGuest) cpuRun() int {
	for n := 0; ; n++ {
		if n == 100000 {
			panic(fmt.Sprintf("cpu_run does not end: %+v", g.jit.Stats))
		}
		ev := g.jit.Run.Invoke(wtCPU, wtRegs).Int()
		if ev >= 0 {
			return ev
		}
		ev = g.call(func() int { return g.jit.Miss(wtCPU, wtRegs, ev) })
		if ev >= 0 {
			return ev
		}
	}
}

func (g *jsGuest) setBudget(b uint64) {
	var buf [8]byte
	le.PutUint64(buf[:], b)
	js.CopyBytesToJS(g.view.Call("subarray", wtCPU+cpuBudget, wtCPU+cpuBudget+8), buf[:])
}

func (g *jsGuest) memory() []byte {
	b := make([]byte, g.view.Get("length").Int())
	js.CopyBytesToGo(b, g.view)
	return b
}

func (g *jsGuest) run(budget uint64) []wstep {
	var steps []wstep
	for len(steps) < 100000 {
		g.setBudget(budget)
		ev := g.cpuRun()
		var pc [8]byte
		js.CopyBytesToGo(pc[:], g.view.Call("subarray", wtRegs+regPC, wtRegs+regPC+8))
		steps = append(steps, wstep{uint32(ev), le.Uint64(pc[:])})
		if ev != evBudget {
			break
		}
	}
	return steps
}

// wtHot is the JIT's Hot in the tests: 1 translates everything.
var wtHot uint32 = 1

// How many instructions the comparisons ran, and how many of them the
// interpreter ran for the JIT.
var wtTotal, wtInterpreted, wtCompares uint64

// compare runs image both ways and reports the first difference.
func compare(t *testing.T, name string, image []byte, budget uint64) *jsGuest {
	t.Helper()
	// Go's collector gets little time while JavaScript calls Go back.
	if wtCompares++; wtCompares%16 == 0 {
		runtime.GC()
	}
	ref := bytes.Clone(image)
	want := runRef(ref, budget)
	g := newJSGuest(t, image)
	got := g.run(budget)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: steps %v, want %v", name, short(got), short(want))
		return g
	}
	mem := g.memory()
	wtTotal += le.Uint64(mem[wtCPU+cpuICount:])
	wtInterpreted += g.jit.Stats.Steps
	if d := diffState(mem, ref); d != "" {
		t.Errorf("%s: %s", name, d)
	}
	return g
}

func short(s []wstep) []wstep {
	if len(s) > 6 {
		return append(s[:3:3], s[len(s)-3:]...)
	}
	return s
}

func diffState(got, want []byte) string {
	for g := range 32 {
		a, b := le.Uint64(got[wtRegs+regOff(g):]), le.Uint64(want[wtRegs+regOff(g):])
		if a != b {
			return fmt.Sprintf("x%d = %#x, want %#x", g, a, b)
		}
	}
	for _, f := range []struct {
		name string
		at   int
		n    int
	}{{"pc", wtRegs + regPC, 8}, {"nzcv", wtRegs + regNZCV, 4}, {"tpidr", wtRegs + regTPIDR, 8}, {"v", wtRegs + regV, 512},
		{"budget", wtCPU + cpuBudget, 8}, {"count", wtCPU + cpuICount, 8}, {"event", wtCPU + cpuEvent, 24}} {
		if !bytes.Equal(got[f.at:][:f.n], want[f.at:][:f.n]) {
			return fmt.Sprintf("%s = %x, want %x", f.name, got[f.at:][:f.n], want[f.at:][:f.n])
		}
	}
	if i := firstDiff(got, want); i >= 0 {
		return fmt.Sprintf("memory at %#x = %#x, want %#x", i, got[i], want[i])
	}
	return ""
}

func firstDiff(a, b []byte) int {
	for i := range a {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}

var wtValues = []uint64{0, 1, 2, 31, 32, 63, 64, 0x7f, 0x80, 0xff, 0x7fff, 0x8000, 0xffff, 0x7fffffff, 0x80000000, 0xffffffff,
	0x100000000, 0x7fffffffffffffff, 0x8000000000000000, 0xffffffffffffffff, 0xfffffffffffffffe, 0x123456789abcdef0}

// wtFloats are numbers for the floating-point instructions: exact and
// inexact results, the edges of the conversions, NaNs, infinities, tiny
// and huge numbers.
var wtFloats = []float64{
	0, math.Copysign(0, -1), 1, -1, 0.5, 3, -2.25, 10, 1.0 / 3, -2.0 / 3, 0.1, 1e10, -7.5, 2.5, 3.5,
	1 << 31, -(1 << 31), 1<<32 - 1, 1 << 32, 1 << 52, 1 << 53, 1<<53 + 2, 1 << 63, -(1 << 63), 1 << 64,
	2147483647.5, -2147483648.5, 4294967295.5, 9007199254740993,
	math.Inf(1), math.Inf(-1), math.NaN(), math.Float64frombits(0x7ff0000000000001),
	math.SmallestNonzeroFloat64, 0x1p-1022, 0x1p-970, 0x1p-126, 0x1p-149, 0x1.8p-127, math.MaxFloat64, 0x1p996, 0x1p1000,
	math.MaxFloat32, 0x1p127, 0x1p-100, 1e-300, 1e300, 1.5e-45,
}

func wtValue(r *rand.Rand) uint64 {
	if r.Intn(3) == 0 {
		return r.Uint64()
	}
	return wtValues[r.Intn(len(wtValues))]
}

// A form is an instruction class: the bits it always has and those that
// vary.
type wform struct{ fixed, free uint32 }

var aluForms = []wform{
	{0x11000000, 0xe07fffff}, // add, sub (immediate)
	{0x12000000, 0xe07fffff}, // logical (immediate)
	{0x12800000, 0xe07fffff}, // move wide
	{0x13000000, 0xe07fffff}, // bitfield
	{0x13800000, 0xe07fffff}, // extract
	{0x0a000000, 0xe0ffffff}, // logical (shifted register)
	{0x0b000000, 0xe0dfffff}, // add, sub (shifted register)
	{0x0b200000, 0xe01fffff}, // add, sub (extended register)
	{0x1a000000, 0xe01f03ff}, // adc, sbc
	{0x3a400000, 0xc01ff3ef}, // ccmn, ccmp (register)
	{0x3a400800, 0xc01ff3ef}, // ccmn, ccmp (immediate)
	{0x1a800000, 0xc01ff7ff}, // conditional select
	{0x1b000000, 0x80ffffff}, // three sources
}

// legal says whether the interpreter takes inst, which reaches no memory.
func legal(inst uint32) bool {
	var regs registers
	s := &Interpreter{isa: SupportedISA, monitor: noPage, r: &regs}
	return s.execute(inst)
}

func aluWord(r *rand.Rand) uint32 {
	for {
		if w := anyALUWord(r); legal(w) {
			return w
		}
	}
}

func anyALUWord(r *rand.Rand) uint32 {
	pick := func(ops ...uint32) uint32 { return ops[r.Intn(len(ops))] }
	fr := func() uint32 { return uint32(r.Intn(8)) } // the registers of wtFloats
	switch r.Intn(45) {
	case 43, 44: // half precision; FMLAL and its kin; BFCVT, BFCVTN
		fr := func() uint32 { return uint32(r.Intn(8)) }
		rd := r.Uint32() & 31
		q := uint32(r.Intn(2)) << 30
		switch r.Intn(18) {
		case 16: // FCMLA, FCADD
			size := uint32(1+r.Intn(3)) << 22
			if r.Intn(2) == 0 {
				return 0x2e00c400 | q | size | fr()<<16 | uint32(r.Intn(4))<<11 | fr()<<5 | rd
			}
			return 0x2e00e400 | q | size | fr()<<16 | uint32(r.Intn(2))<<12 | fr()<<5 | rd
		case 17: // FCMLA by element
			return 0x2f001000 | q | uint32(1+r.Intn(2))<<22 | r.Uint32()&0x00300800 | fr()<<16 | uint32(r.Intn(4))<<13 | fr()<<5 | rd
		case 0: // FMUL, FDIV, FADD, FSUB, FMAX, FMIN, FMAXNM, FMINNM, FNMUL
			return 0x1ee00800 | fr()<<16 | uint32(r.Intn(9))<<12 | fr()<<5 | rd
		case 1: // FMOV, FABS, FNEG, FSQRT, FCVT, FRINT*
			return 0x1e204000 | pick(3<<22, 3<<22, 0, 1<<22) | pick(0, 1, 2, 3, 4, 5, 7, 8, 9, 10, 11, 12, 14, 15)<<15 | fr()<<5 | rd
		case 2: // FMADD and its kin
			return 0x1fc00000 | uint32(r.Intn(2))<<21 | fr()<<16 | uint32(r.Intn(2))<<15 | fr()<<10 | fr()<<5 | rd
		case 3: // FCMP, FCCMP, FCSEL, FMOV of a constant
			switch r.Intn(4) {
			case 0:
				return 0x1ee02000 | fr()<<16 | fr()<<5 | pick(0, 8, 16, 24)
			case 1:
				return 0x1ee00400 | fr()<<16 | r.Uint32()&0xf01f | fr()<<5
			case 2:
				return 0x1ee00c00 | fr()<<16 | r.Uint32()&0xf000 | fr()<<5 | rd
			}
			return 0x1ee01000 | r.Uint32()&0x1fe000 | rd
		case 4: // FCVT*, SCVTF, UCVTF of halves; FMOV to and from general registers
			w := 0x1ee00000 | uint32(r.Intn(2))<<31 | rd
			switch r.Intn(3) {
			case 0:
				return w | uint32(r.Intn(4))<<19 | uint32(r.Intn(2))<<16 | fr()<<5
			case 1:
				return w | uint32(2+r.Intn(4))<<16 | r.Uint32()&31<<5
			}
			return w | uint32(6+r.Intn(2))<<16 | r.Uint32()&31<<5
		case 5: // fixed point
			return 0x1ec00000 | uint32(r.Intn(2))<<31 | pick(2, 3, 24, 25)<<16 | uint32(32+r.Intn(32))<<10 | fr()<<5 | rd
		case 6, 7: // three same of halves, of vectors and scalars
			w := 0x0e400400 | q | uint32(r.Intn(2))<<29 | uint32(r.Intn(2))<<23 | fr()<<16 | uint32(r.Intn(8))<<11 | fr()<<5 | rd
			if r.Intn(3) == 0 {
				w |= 0x50000000
			}
			return w
		case 8: // two-register miscellaneous of halves
			w := 0x0e780800 | q | uint32(r.Intn(2))<<29 | uint32(r.Intn(2))<<23 | pick(0x0c, 0x0d, 0x0e, 0x0f, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1f)<<12 | fr()<<5 | rd
			if r.Intn(3) == 0 {
				w |= 0x50000000
			}
			return w
		case 9: // by element of halves
			w := 0x0f000000 | q | uint32(r.Intn(2))<<29 | r.Uint32()&0x00300800 | fr()<<16 | pick(1, 5, 9)<<12 | fr()<<5 | rd
			if r.Intn(3) == 0 {
				w |= 0x50000000
			}
			return w
		case 10: // across lanes of halves; pairwise of a scalar
			if r.Intn(2) == 0 {
				return 0x0e300800 | q | uint32(r.Intn(2))<<23 | pick(0x0c, 0x0f)<<12 | fr()<<5 | rd
			}
			return 0x5e300800 | uint32(r.Intn(2))<<23 | pick(0x0c, 0x0d, 0x0f)<<12 | fr()<<5 | rd
		case 11: // FMLAL, FMLSL, FMLAL2, FMLSL2
			if r.Intn(2) == 0 {
				return pick(0x0e20ec00, 0x0ea0ec00, 0x2e20cc00, 0x2ea0cc00) | q | fr()<<16 | fr()<<5 | rd
			}
			return 0x0f800000 | q | r.Uint32()&0x00300800 | fr()<<16 | pick(0, 4, 0x18, 0x1c)<<12&0xf000 | pick(0, 1)<<29 | fr()<<5 | rd
		case 12: // BFCVT, BFCVTN
			if r.Intn(2) == 0 {
				return 0x1e634000 | fr()<<5 | rd
			}
			return 0x0ea16800 | q | fr()<<5 | rd
		case 13: // FCVTN, FCVTL of halves
			return pick(0x0e216800, 0x0e217800) | q | fr()<<5 | rd
		case 14: // fixed point of vectors of halves
			return pick(0x0f00e400, 0x2f00e400, 0x0f00fc00, 0x2f00fc00) | q | uint32(0x10+r.Intn(16))<<16 | fr()<<5 | rd
		}
		return 0x1ee20000 | uint32(r.Intn(4))<<19 | fr()<<5 | rd // FCVT*S of a half
	case 36: // FMADD, FMSUB, FNMADD, FNMSUB; fixed point; MRS, MSR of FPCR and FPSR
		switch r.Intn(4) {
		case 0:
			return 0x1e000000 | uint32(r.Intn(2))<<31 | uint32(r.Intn(2))<<22 | pick(2, 3, 24, 25)<<16 | uint32(r.Intn(64))<<10 | fr()<<5 | r.Uint32()&31
		case 1:
			return []uint32{0xd53b4400, 0xd51b4400, 0xd53b4420, 0xd51b4420}[r.Intn(4)] | r.Uint32()&31
		}
		return 0x1f000000 | uint32(r.Intn(2))<<22 | uint32(r.Intn(2))<<21 | fr()<<16 | uint32(r.Intn(2))<<15 | fr()<<10 | fr()<<5 | r.Uint32()&31
	case 37: // AdvSIMD three same of floating point, of vectors and scalars
		w := 0x0e20c400 | uint32(r.Intn(2))<<30 | r.Uint32()&0x20c00000 | fr()<<16 | uint32(r.Intn(8))<<11 | fr()<<5 | r.Uint32()&31
		if r.Intn(3) == 0 {
			w |= 0x50000000
		}
		return w
	case 38: // AdvSIMD two-register miscellaneous of floating point
		w := 0x0e200800 | uint32(r.Intn(2))<<30 | r.Uint32()&0x20c00000 | pick(0x0c, 0x0d, 0x0e, 0x0f, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f)<<12 | fr()<<5 | r.Uint32()&31
		if r.Intn(3) == 0 {
			w |= 0x50000000
		}
		return w
	case 39: // FMLA, FMLS, FMUL, FMULX by element, of vectors and scalars
		w := 0x0f000000 | uint32(r.Intn(2))<<30 | uint32(r.Intn(2))<<29 | uint32(2+r.Intn(2))<<22 | r.Uint32()&0x00300800 |
			fr()<<16 | pick(1, 5, 9)<<12 | fr()<<5 | r.Uint32()&31
		if r.Intn(3) == 0 {
			w |= 0x50000000
		}
		return w
	case 41: // SHA512H, SHA512H2, SHA512SU1, RAX1; SHA512SU0; EOR3, BCAX; XAR
		switch r.Intn(4) {
		case 0:
			return 0xce608000 | r.Uint32()&0x001f0fff
		case 1:
			return 0xcec08000 | r.Uint32()&0x3ff
		case 2:
			return 0xce000000 | r.Uint32()&0x003f7fff
		}
		return 0xce800000 | r.Uint32()&0x001fffff
	case 42: // fixed point of vectors and scalars; FCVTN, FCVTXN, FCVTL
		if r.Intn(2) == 0 {
			w := 0x0f00e400 | uint32(r.Intn(2))<<30 | uint32(r.Intn(2))<<29 | uint32(4+r.Intn(12))<<19 | uint32(r.Intn(8))<<16 |
				uint32(r.Intn(2))<<11 | fr()<<5 | r.Uint32()&31
			if r.Intn(3) == 0 {
				w |= 0x50000000
			}
			return w
		}
		return 0x0e216800 | uint32(r.Intn(2))<<30 | uint32(r.Intn(2))<<29 | uint32(r.Intn(2))<<22 | uint32(r.Intn(2))<<12 | fr()<<5 | r.Uint32()&31
	case 40: // FADDP and its kin of a scalar; FMAXV and its kin
		if r.Intn(2) == 0 {
			return 0x6e300800 | uint32(r.Intn(2))<<23 | pick(0x0c, 0x0f)<<12 | fr()<<5 | r.Uint32()&31
		}
		return 0x7e300800 | r.Uint32()&0x00c00000 | pick(0x0c, 0x0d, 0x0f)<<12 | fr()<<5 | r.Uint32()&31
	case 29: // AdvSIMD three same of integers, element by element; of scalars
		if r.Intn(2) == 0 {
			return 0x5e200400 | r.Uint32()&0x20df03ff | pick(0x01, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x10, 0x11, 0x16)<<11
		}
		return 0x0e200400 | r.Uint32()&0x60df03ff | pick(0x00, 0x01, 0x02, 0x04, 0x05, 0x08, 0x09, 0x0a, 0x0b, 0x0f, 0x12, 0x13, 0x16)<<11
	case 30: // AdvSIMD two-register miscellaneous, element by element; of scalars
		if r.Intn(2) == 0 {
			return 0x5e200800 | r.Uint32()&0x20c003ff | pick(3, 7, 8, 9, 10, 11, 0x12, 0x14)<<12
		}
		return 0x0e200800 | r.Uint32()&0x60c003ff | pick(2, 3, 4, 5, 6, 7, 0x12, 0x13, 0x14)<<12
	case 31: // AdvSIMD three different; of scalars
		if r.Intn(4) == 0 {
			return 0x5e200000 | r.Uint32()&0x00df03ff | pick(9, 11, 13)<<12
		}
		return 0x0e200000 | r.Uint32()&0x60df03ff | uint32(r.Intn(14))<<12
	case 32: // AdvSIMD by element; of scalars
		if r.Intn(4) == 0 {
			return 0x5f000000 | r.Uint32()&0x20fff3ff | pick(3, 7, 11, 12, 13, 15)<<12
		}
		return 0x0f000000 | r.Uint32()&0x60fff3ff | pick(0, 2, 3, 4, 6, 7, 8, 10, 11, 12, 13, 15)<<12
	case 33: // AdvSIMD shift by immediate, all of them; of scalars
		op := pick(0, 2, 4, 6, 8, 0x0a, 0x0c, 0x0e, 0x10, 0x11, 0x12, 0x13, 0x14)
		if r.Intn(3) == 0 {
			return 0x5f000400 | r.Uint32()&0x207f03ff | uint32(1+r.Intn(15))<<19 | op<<11
		}
		return 0x0f000400 | r.Uint32()&0x607f03ff | uint32(1+r.Intn(15))<<19 | op<<11
	case 34: // INS (element), DUP (element) of a scalar
		if r.Intn(2) == 0 {
			return 0x6e000400 | r.Uint32()&0x001f7bff
		}
		return 0x5e000400 | r.Uint32()&0x001f03ff
	case 35: // RBIT, CLZ, CLS; SQRDMLAH, SQRDMLSH, SDOT, UDOT; PMUL, PMULL
		switch r.Intn(4) {
		case 0:
			return 0x2e605800 | r.Uint32()&0x400003ff | uint32(r.Intn(2))<<29 | uint32(r.Intn(2))<<22 | 4<<12&^(1<<14)
		case 1:
			return 0x0e008400 | r.Uint32()&0x60df03ff | pick(0, 1, 2)<<11
		case 2:
			return 0x0e20e000 | r.Uint32()&0x40df03ff
		}
		return 0x2e209c00 | r.Uint32()&0x401f03ff

	case 26: // FMUL, FDIV, FADD, FSUB, FMAX, FMIN, FMAXNM, FMINNM, FNMUL
		return 0x1e200800 | uint32(r.Intn(2))<<22 | fr()<<16 | uint32(r.Intn(9))<<12 | fr()<<5 | r.Uint32()&31
	case 27: // FABS, FNEG, FSQRT, FCVT, FRINT; FCMP, FCCMP, FCSEL, FMOV
		ty := uint32(r.Intn(2)) << 22
		switch r.Intn(5) {
		case 0:
			return 0x1e202000 | ty | fr()<<16 | fr()<<5 | pick(0, 8, 16, 24)
		case 1:
			return 0x1e200400 | ty | fr()<<16 | r.Uint32()&0xf01f | fr()<<5
		case 2:
			return 0x1e200c00 | ty | fr()<<16 | r.Uint32()&0xf01f | fr()<<5
		case 3:
			return 0x1e201000 | ty | r.Uint32()&0x1fe01f
		}
		return 0x1e204000 | ty | pick(1, 2, 3, 4, 5, 8, 9, 10, 11, 12, 14, 15, 16, 17, 18, 19)<<15 | fr()<<5 | r.Uint32()&31
	case 28: // FCVT[NPMZ][SU], SCVTF, UCVTF
		w := 0x1e200000 | uint32(r.Intn(2))<<31 | uint32(r.Intn(2))<<22 | r.Uint32()&31
		if r.Intn(2) == 0 {
			if r.Intn(4) == 0 {
				return w | uint32(4+r.Intn(2))<<16 | fr()<<5 // FCVTAS, FCVTAU
			}
			return w | uint32(r.Intn(4))<<19 | uint32(r.Intn(2))<<16 | fr()<<5
		}
		return w | uint32(2+r.Intn(2))<<16 | r.Uint32()&31<<5
	case 8: // AdvSIMD three same, of integers
		return 0x0e200400 | r.Uint32()&0x60df03ff | pick(0x06, 0x07, 0x10, 0x11, 0x0c, 0x0d, 0x0e, 0x12, 0x13, 0x14, 0x15, 0x17)<<11
	case 9: // AdvSIMD two-register miscellaneous
		return 0x0e200800 | r.Uint32()&0x60c003ff | pick(0, 1, 2, 5, 8, 9, 10, 11, 0x12)<<12
	case 10: // AdvSIMD across lanes
		return 0x0e300800 | r.Uint32()&0x60c003ff | pick(0x03, 0x0a, 0x1a, 0x1b)<<12
	case 11: // AdvSIMD shift by immediate
		return 0x0f000400 | r.Uint32()&0x607f03ff | uint32(1+r.Intn(15))<<19 | pick(0, 2, 0x0a, 0x10, 0x14)<<11
	case 12: // UZP, TRN, ZIP; EXT; TBL, TBX
		switch r.Intn(3) {
		case 0:
			return 0x0e000800 | r.Uint32()&0x40df03ff | pick(1, 2, 3, 5, 6, 7)<<12
		case 1:
			return 0x2e000000 | r.Uint32()&0x401f7bff
		}
		return 0x0e000000 | r.Uint32()&0x401f73ff
	case 13: // SHA1, SHA256; ADDP of a scalar
		switch r.Intn(3) {
		case 0:
			return 0x5e000000 | r.Uint32()&0x1f03ff | uint32(r.Intn(7))<<12
		case 1:
			return 0x5e280800 | r.Uint32()&0x3ff | uint32(r.Intn(3))<<12
		}
		return 0x5ef1b800 | r.Uint32()&0x3ff
	case 0: // two sources; CRC32, CRC32C; PACGA
		ops := []uint32{2, 3, 8, 9, 10, 11, 12, 16, 17, 18, 19, 20, 21, 22, 23}
		return 0x1ac00000 | uint32(r.Intn(2))<<31 | r.Uint32()&0x1f03ff | ops[r.Intn(len(ops))]<<10
	case 1: // one source; PACIA to AUTDB, XPACI, XPACD
		if r.Intn(3) == 0 {
			op := uint32(r.Intn(18))
			n := r.Uint32() & 31
			if op >= 8 {
				n = 31
			}
			return 0xdac10000 | op<<10 | n<<5 | r.Uint32()&31
		}
		return 0x5ac00000 | uint32(r.Intn(2))<<31 | r.Uint32()&0x3ff | uint32(r.Intn(6))<<10
	case 2: // MRS, MSR of NZCV and TPIDR_EL0, MRS of constants; hints of pointer authentication
		if r.Intn(3) == 0 {
			return 0xd503201f | pick(7, 8, 10, 12, 14, 24, 25, 26, 27, 28, 29, 30, 31)<<5
		}
		return []uint32{0xd53b4200, 0xd51b4200, 0xd53bd040, 0xd51bd040, 0xd53b0020, 0xd53b00e0}[r.Intn(6)] | r.Uint32()&31
	case 3: // AdvSIMD copy
		return 0x0e000400 | r.Uint32()&0x401f7bff
	case 4: // AdvSIMD modified immediate
		return 0x0f000400 | r.Uint32()&0x6007fbff
	case 5: // AdvSIMD logic
		return 0x0e201c00 | r.Uint32()&0x60df03ff
	case 6: // FMOV
		return []uint32{0x1e260000, 0x9e660000, 0x9eae0000, 0x1e270000, 0x9e670000, 0x9eaf0000, 0x1e204000, 0x1e604000}[r.Intn(8)] | r.Uint32()&0x3ff
	case 7: // AESE, AESD, AESMC, AESIMC
		return 0x4e284800 | uint32(4+r.Intn(4))<<12 | r.Uint32()&0x3ff
	}
	f := aluForms[r.Intn(len(aluForms))]
	return f.fixed | r.Uint32()&f.free
}

// branchWord is a forward branch over the next instruction.
func branchWord(r *rand.Rand) uint32 {
	switch r.Intn(4) {
	case 0:
		return 0x54000040 | r.Uint32()&15
	case 1:
		return 0x34000040 | uint32(r.Intn(2))<<31 | uint32(r.Intn(2))<<24 | r.Uint32()&31
	case 2:
		return 0x36000040 | uint32(r.Intn(2))<<31 | uint32(r.Intn(2))<<24 | r.Uint32()&0xf8001f
	}
	return 0x14000002
}

// memWord is a load or store that the interpreter takes: with no memory to
// reach, one it takes panics.
func memWord(r *rand.Rand) uint32 {
	for {
		w := anyMemWord(r)
		if func() (ok bool) {
			defer func() {
				if recover() != nil {
					ok = true
				}
			}()
			return legal(w)
		}() {
			return w
		}
	}
}

func anyMemWord(r *rand.Rand) uint32 {
	rt := uint32(5 + r.Intn(11))
	if r.Intn(8) == 0 {
		rt = 31
	}
	base := []uint32{1, 1, 1, 2, 3, 31}[r.Intn(6)]
	if r.Intn(24) == 0 { // LDRAA, LDRAB, now and then pre-indexed
		off := uint32(r.Intn(64)-32) & 0x3ff
		return 0xf8200400 | uint32(r.Intn(2))<<23 | off>>9<<22 | off&0x1ff<<12 | uint32(r.Intn(2))<<11 | base<<5 | rt
	}
	size, opc := uint32(r.Intn(4)), uint32(r.Intn(4))
	v := uint32(0)
	if r.Intn(4) == 0 {
		v = 1 << 26
	}
	switch r.Intn(6) {
	case 0: // unsigned offset
		return 0x39000000 | size<<30 | v | opc<<22 | uint32(r.Intn(16))<<10 | base<<5 | rt
	case 1: // unscaled, post- and pre-indexed
		mode := []uint32{0, 1, 3}[r.Intn(3)]
		return 0x38000000 | size<<30 | v | opc<<22 | uint32(r.Intn(512)-256)&0x1ff<<12 | mode<<10 | base<<5 | rt
	case 2: // pair
		mode := []uint32{1, 2, 3}[r.Intn(3)]
		return 0x28000000 | uint32(r.Intn(3))<<30 | v | mode<<23 | uint32(r.Intn(2))<<22 | uint32(r.Intn(32)-16)&0x7f<<15 | uint32(5+r.Intn(11))<<10 | base<<5 | rt
	case 3: // register offset
		option := []uint32{2, 3, 6, 7}[r.Intn(4)]
		return 0x38200800 | size<<30 | v | opc<<22 | 4<<16 | option<<13 | uint32(r.Intn(2))<<12 | base<<5 | rt
	case 4: // literal
		return 0x18000000 | uint32(r.Intn(3))<<30 | v | uint32(r.Intn(64)-32)&0x7ffff<<5 | rt
	}
	switch r.Intn(6) {
	case 4: // LD1, ST1 of one to four registers
		q, op := uint32(r.Intn(2)), []uint32{7, 10, 6, 2, 0, 4, 8}[r.Intn(7)]
		w := 0x0c000000 | q<<30 | uint32(r.Intn(2))<<22 | op<<12 | uint32(r.Intn(4))<<10 | base<<5 | uint32(r.Intn(32))
		if r.Intn(2) == 0 {
			w |= 1<<23 | []uint32{31, 4}[r.Intn(2)]<<16 // post-indexed
		}
		return w
	case 5: // LD1, ST1 of one element; LD1R
		w := 0x0d000000 | uint32(r.Intn(2))<<30 | uint32(r.Intn(2))<<22 | uint32(r.Intn(2))<<21 | uint32(r.Intn(8))<<13 |
			uint32(r.Intn(2))<<12 | uint32(r.Intn(4))<<10 | base<<5 | uint32(r.Intn(32))
		if r.Intn(2) == 0 {
			w |= 1<<23 | []uint32{31, 4}[r.Intn(2)]<<16
		}
		return w
	case 0:
		switch r.Intn(5) {
		case 0: // LDTR, STTR and their kin
			return 0x38000800 | size<<30 | opc<<22 | uint32(r.Intn(512))<<12 | base<<5 | rt
		case 1: // LDAPUR, STLUR
			return 0x19000000 | size<<30 | opc<<22 | uint32(r.Intn(512))<<12 | base<<5 | rt
		case 2: // LDXP, STXP and their acquire and release forms
			return 0x88200000 | uint32(r.Intn(2))<<30 | uint32(r.Intn(2))<<22 | uint32(5+r.Intn(11))<<16 |
				uint32(r.Intn(2))<<15 | uint32(5+r.Intn(11))<<10 | base<<5 | rt
		case 3: // CASP
			return 0x08207c00 | uint32(r.Intn(2))<<30 | uint32(r.Intn(2))<<22 | uint32(6+2*r.Intn(5))<<16 |
				uint32(r.Intn(2))<<15 | base<<5 | uint32(6+2*r.Intn(5))
		}
		return 0xd50b7420 | base // DC ZVA
	case 3: // the atomic memory operations, SWP and LDAPR; CAS
		ar := uint32(r.Intn(4))
		switch r.Intn(4) {
		case 0:
			return 0x38200000 | size<<30 | ar<<22 | uint32(5+r.Intn(11))<<16 | 1<<15 | base<<5 | rt
		case 1:
			return 0x38bfc000 | size<<30 | base<<5 | rt
		case 2:
			return 0x08a07c00 | size<<30 | ar&1<<22 | uint32(5+r.Intn(11))<<16 | ar>>1<<15 | base<<5 | rt
		}
		return 0x38200000 | size<<30 | ar<<22 | uint32(5+r.Intn(11))<<16 | uint32(r.Intn(8))<<12 | base<<5 | rt
	case 1, 2: // LDXR, STXR, their acquire and release forms; LDAR, STLR
		if r.Intn(4) == 0 {
			return 0x08dffc00 | size<<30 | uint32(r.Intn(2))<<22 | base<<5 | rt
		}
		return 0x08000000 | size<<30 | uint32(r.Intn(2))<<22 | uint32(5+r.Intn(11))<<16 | uint32(r.Intn(2))<<15 | 0x7c00 | base<<5 | rt
	}
	return 0xd503201f // NOP
}

func randomImage(r *rand.Rand, words []uint32) []byte {
	m := newWMachine(pteR | pteX)
	m.code(wtCode, append(words, 0xd4000001)) // SVC #0
	for g := range 31 {
		m.setReg(g, wtValue(r))
	}
	m.setReg(1, wtData+0x800)
	m.setReg(2, wtData+0xff8)
	m.setReg(3, wtData+0x3000) // not mapped
	m.setReg(4, uint64(r.Intn(64)))
	m.setReg(31, wtStack+0x800)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	le.PutUint32(m.ram[wtRegs+regNZCV:], r.Uint32()&0xf0000000)
	le.PutUint64(m.ram[wtRegs+regTPIDR:], r.Uint64())
	for i := range 512 {
		m.ram[wtRegs+regV+i] = byte(r.Intn(256))
	}
	// V8 to V11 have the edges of saturation, a byte to a half.
	for v := 8; v < 12; v++ {
		for h := range 2 {
			at := wtRegs + regV + 16*v + 8*h
			if b := []int{0, 0x7f, 0x80, 0xff, -1}[r.Intn(5)]; b >= 0 {
				for k := range 8 {
					m.ram[at+k] = byte(b)
				}
			}
		}
	}
	// V0 to V7 have numbers of single or double precision, and now and
	// then FPCR is not the default and FPSR has flags.
	for v := range 8 {
		if r.Intn(3) == 0 {
			// Halves: mostly normal numbers, now and then denormal ones,
			// infinities and NaNs, of few bits or many.
			for e := range 8 {
				ex := uint16(1 + r.Intn(30))
				switch r.Intn(16) {
				case 0:
					ex = 0
				case 1:
					ex = 31
				}
				frac := uint16(r.Intn(1 << 10))
				if r.Intn(2) == 0 {
					frac &= 0x3c0
				}
				le.PutUint16(m.ram[wtRegs+regV+16*v+2*e:], uint16(r.Intn(2))<<15|ex<<10|frac)
			}
			continue
		}
		single := r.Intn(2) == 0
		for e := range 4 {
			at := wtRegs + regV + 16*v + 4*e
			x := wtFloats[r.Intn(len(wtFloats))]
			switch r.Intn(4) {
			case 0:
				x = math.Ldexp(float64(r.Intn(1<<20)-1<<19), r.Intn(40)-20)
			case 1: // all 53 bits
				x = (2*r.Float64() - 1) * math.Ldexp(1, r.Intn(60)-30)
			}
			switch {
			case single:
				le.PutUint32(m.ram[at:], math.Float32bits(float32(x)))
			case e%2 == 0:
				le.PutUint64(m.ram[at:], math.Float64bits(x))
			}
		}
	}
	if r.Intn(8) == 0 {
		le.PutUint32(m.ram[wtRegs+regFPCR:], []uint32{fpcrFZ, 1 << 22, 2 << 22, fpcrDN, fpcrAH, fpcrNEP, fpcrFZ16, fpcrAHP}[r.Intn(8)])
	}
	if r.Intn(4) == 0 {
		le.PutUint32(m.ram[wtRegs+regFPSR:], r.Uint32()&fpsrMask)
	}
	r.Read(m.ram[m.phys(wtData):][:4096])
	r.Read(m.ram[m.phys(wtData+0x1000):][:4096])
	return m.ram
}

func TestWasmRandomALU(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := range 3000 {
		var words []uint32
		for k := range 40 {
			if k < 38 && r.Intn(6) == 0 {
				words = append(words, branchWord(r))
				continue
			}
			words = append(words, aluWord(r))
		}
		image := randomImage(r, words)
		budget := uint64(wtBudget)
		if n%4 == 0 {
			budget = uint64(1 + r.Intn(9))
		}
		compare(t, fmt.Sprintf("program %d %08x", n, words), image, budget)
		if t.Failed() {
			return
		}
	}
	t.Logf("%d instructions, %d of them translated", wtTotal, wtTotal-wtInterpreted)
}

func TestWasmRandomMemory(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for n := range 3000 {
		var words []uint32
		for range 24 {
			switch r.Intn(5) {
			case 0:
				words = append(words, aluWord(r))
			default:
				words = append(words, memWord(r))
			}
		}
		image := randomImage(r, words)
		budget := uint64(wtBudget)
		if n%4 == 0 {
			budget = uint64(1 + r.Intn(9))
		}
		compare(t, fmt.Sprintf("program %d %08x", n, words), image, budget)
		if t.Failed() {
			return
		}
	}
	t.Logf("%d instructions, %d of them translated", wtTotal, wtTotal-wtInterpreted)
}

// TestWasmRandomFloat runs programs of floating point, most of which the
// translation runs, but for the numbers whose exceptions it leaves to the
// interpreter.
func TestWasmRandomFloat(t *testing.T) {
	seed := int64(5)
	if v, err := strconv.ParseInt(os.Getenv("WT_SEED"), 10, 64); err == nil {
		seed = v
	}
	r := rand.New(rand.NewSource(seed))
	total, interpreted := wtTotal, wtInterpreted
	for n := range 3000 {
		var words []uint32
		for len(words) < 30 {
			if w := anyALUWord(r); (w>>24&0x5e == 0x1e || w>>25&7 == 7 && w>>24&0x1f != 0x1e && r.Intn(2) == 0) && legal(w) {
				words = append(words, w)
			}
		}
		compare(t, fmt.Sprintf("program %d %08x", n, words), randomImage(r, words), wtBudget)
		if t.Failed() {
			return
		}
	}
	t.Logf("%d instructions, %d of them translated", wtTotal-total, wtTotal-total-(wtInterpreted-interpreted))
}

// TestWasmFusedMultiplyAdd runs FMADD and its kin, of vectors too, on
// sums that nearly cancel: c is minus the rounded product a*b, moved a few
// units in the last place, where the fused sum shows what the product
// rounded off.
func TestWasmFusedMultiplyAdd(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	total, interpreted := wtTotal, wtInterpreted
	defer func() {
		t.Logf("%d instructions, %d of them translated", wtTotal-total, wtTotal-total-(wtInterpreted-interpreted))
	}()
	words := []uint32{
		0x1f420020, // fmadd d0, d1, d2, d0
		0x1f428044, // fmsub d4, d2, d2, d0 (another)
		0x1f22a0a5, // fnmadd s5, s5, s2, s8
		0x1f02a0c6, // fmsub s6, s6, s2, s8
		0x4e62cc27, // fmla v7.2d, v1.2d, v2.2d
		0x4ea2cd28, // fmls v8.4s, v9.4s, v2.4s
	}
	for n := range 2000 {
		image := randomImage(r, words)
		set := func(v, e int, single bool, x float64) {
			at := wtRegs + regV + 16*v
			if single {
				le.PutUint32(image[at+4*e:], math.Float32bits(float32(x)))
			} else {
				le.PutUint64(image[at+8*e:], math.Float64bits(x))
			}
		}
		for e := range 4 {
			single := e >= 2 || n%2 == 1
			k := e
			if !single {
				k = e % 2
			}
			a := (2*r.Float64() - 1) * math.Ldexp(1, r.Intn(40)-20)
			b := (2*r.Float64() - 1) * math.Ldexp(1, r.Intn(40)-20)
			if single {
				a, b = float64(float32(a)), float64(float32(b))
			}
			p := a * b
			if single {
				p = float64(float32(a) * float32(b))
			}
			ulp := math.Abs(p) * 0x1p-52
			if single {
				ulp = math.Abs(p) * 0x1p-23
			}
			c := -p + float64(r.Intn(9)-4)*ulp
			for _, v := range []int{1, 9} {
				set(v, k, single, a)
			}
			set(2, k, single, b)
			for _, v := range []int{0, 7, 8} {
				set(v, k, single, c)
			}
			set(5, k, single, a)
			set(6, k, single, a)
		}
		compare(t, fmt.Sprintf("program %d", n), image, wtBudget)
		if t.Failed() {
			return
		}
	}
}

// TestWasmRandomVector runs programs of AdvSIMD, of vectors and scalars,
// with the edges of saturation in V8 to V11.
func TestWasmRandomVector(t *testing.T) {
	r := rand.New(rand.NewSource(6))
	total, interpreted := wtTotal, wtInterpreted
	for n := range 3000 {
		var words []uint32
		for len(words) < 30 {
			if w := anyALUWord(r); w>>25&7 == 7 && w>>24&0x5f != 0x1e && legal(w) {
				words = append(words, w)
			}
		}
		compare(t, fmt.Sprintf("program %d %08x", n, words), randomImage(r, words), wtBudget)
		if t.Failed() {
			return
		}
	}
	t.Logf("%d instructions, %d of them translated", wtTotal-total, wtTotal-total-(wtInterpreted-interpreted))
}

// TestWasmRandomLoops runs loops of random instructions, which the
// translator makes loops of WebAssembly: x28 counts the times round.
func TestWasmRandomLoops(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	counter := func(w uint32) bool { // whether w may write x28
		return w&31 == 28 || w&0x3a000000 == 0x28000000 && w>>10&31 == 28
	}
	for n := range 1500 {
		words := []uint32{0xd2800000 | uint32(1+r.Intn(20))<<5 | 28} // mov x28, #k
		body := 2 + r.Intn(12)
		for k := 0; k < body; k++ {
			var w uint32
			for {
				switch {
				case k < body-1 && r.Intn(8) == 0:
					w = branchWord(r)
				case r.Intn(3) == 0:
					w = memWord(r)
				default:
					w = aluWord(r)
				}
				if !counter(w) {
					break
				}
			}
			words = append(words, w)
		}
		// subs x28, x28, #1; b.ne to the first of the body
		words = append(words, 0xf1000780|28<<5|28, 0x54000001|uint32(-(body+1))&0x7ffff<<5)
		budget := uint64(wtBudget)
		if n%3 == 0 {
			budget = uint64(1 + r.Intn(40))
		}
		compare(t, fmt.Sprintf("loop %d %08x", n, words), randomImage(r, words), budget)
		if t.Failed() {
			return
		}
	}
}

// loop is a program that sums i*i for i below x0 (in x1), with a call, a
// load and a store on the way, and makes the system call.
var wtLoop = []uint32{
	0xd2800001, // mov x1, #0
	0xd2800002, // mov x2, #0
	0x910003e3, // mov x3, sp
	// loop:
	0x9b027c44, // mul x4, x2, x2
	0x94000008, // bl add
	0xf9000064, // str x4, [x3]
	0xf9400065, // ldr x5, [x3]
	0x91000442, // add x2, x2, #1
	0xeb00005f, // cmp x2, x0
	0x54ffff43, // b.cc loop
	0xd4000001, // svc #0
	0xd503201f, // nop
	// add:
	0x8b040021, // add x1, x1, x4
	0xd65f03c0, // ret
}

func TestWasmLoop(t *testing.T) {
	m := newWMachine(pteR | pteX)
	m.code(wtCode, wtLoop)
	m.setReg(0, 1000)
	m.setReg(31, wtStack+0x800)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	compare(t, "loop", m.ram, wtBudget)
	compare(t, "loop in slices", m.ram, 97)
}

// TestWasmSelfModifying stores an instruction into its own page and runs
// it: the store goes through the interpreter, and the block is made again.
func TestWasmSelfModifying(t *testing.T) {
	m := newWMachine(pteR | pteW | pteX | pteD)
	m.code(wtCode, []uint32{
		0xd2800020, // mov x0, #1
		0xd2800003, // mov x3, #0
		// again:
		0x94000009, // bl f
		0x91000463, // add x3, x3, #1
		0xf100087f, // cmp x3, #2
		0x540000a0, // b.eq done
		0x100000a1, // adr x1, f
		0x58000122, // ldr x2, insn
		0xb9000022, // str w2, [x1]
		0x17fffff9, // b again
		// done:
		0xd4000001, // svc #0
		// f:
		0x91000400, // add x0, x0, #1
		0xd65f03c0, // ret
		0xd503201f, // nop
		0xd503201f, // nop
		0xd503201f, // nop
		0x91002800, // insn: add x0, x0, #10
	})
	m.setReg(31, wtStack+0x800)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	g := compare(t, "self-modifying", m.ram, wtBudget)
	if mem := g.memory(); le.Uint64(mem[wtRegs:]) != 12 {
		t.Errorf("x0 = %d, want 12", le.Uint64(mem[wtRegs:]))
	}
}

// TestWasmTiers runs the random programs with code translated only when
// hot, as in a browser.
func TestWasmTiers(t *testing.T) {
	defer func(h uint32) { wtHot = h }(wtHot)
	wtHot = wasmjit.DefaultHot
	r := rand.New(rand.NewSource(3))
	for n := range 300 {
		var words []uint32
		for k := range 40 {
			if k < 38 && r.Intn(6) == 0 {
				words = append(words, branchWord(r))
				continue
			}
			if r.Intn(3) == 0 {
				words = append(words, memWord(r))
				continue
			}
			words = append(words, aluWord(r))
		}
		compare(t, fmt.Sprintf("program %d %08x", n, words), randomImage(r, words), uint64(1+r.Intn(30)))
		if t.Failed() {
			return
		}
	}
	m := newWMachine(pteR | pteX)
	m.code(wtCode, wtLoop)
	m.setReg(0, 1000)
	m.setReg(31, wtStack+0x800)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	if g := compare(t, "loop", m.ram, wtBudget); g.jit.Stats.Blocks == 0 {
		t.Errorf("the loop was not translated")
	}
}

func BenchmarkWasmLoop(b *testing.B) {
	m := newWMachine(pteR | pteX)
	m.code(wtCode, wtLoop)
	m.setReg(0, 1_000_000)
	m.setReg(31, wtStack+0x800)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	image := m.ram
	b.Run("interpreter", func(b *testing.B) {
		for range b.N {
			ram := bytes.Clone(image)
			runRef(ram, wtBudget)
		}
	})
	b.Run("wasm", func(b *testing.B) {
		for range b.N {
			g := newJSGuest(b, image)
			g.run(wtBudget)
		}
	})
}

// TestWasmFlush has the kernel put other code in a page that ran, as an
// exec does, and flush it: the next run has the new code.
func TestWasmFlush(t *testing.T) {
	m := newWMachine(pteR | pteX)
	m.code(wtCode, []uint32{
		0xd2800540, // mov x0, #42
		0xd4000001, // svc #0
	})
	m.setReg(31, wtStack+0x800)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	g := newJSGuest(t, m.ram)
	reg0 := func() uint64 {
		var b [8]byte
		js.CopyBytesToGo(b[:], g.view.Call("subarray", wtRegs, wtRegs+8))
		return le.Uint64(b[:])
	}
	for round, want := range []uint64{42, 42, 42, 7, 7} {
		switch round {
		case 2:
			// A flush that changes nothing: the runtime finds the page
			// good by its hash, without the JIT.
			g.jit.Flush(wtCode, wtCode+0x1000)
		}
		if round == 3 {
			// The kernel writes the page and flushes it.
			var b [4]byte
			le.PutUint32(b[:], 0xd28000e0) // mov x0, #7
			at := m.phys(wtCode)
			js.CopyBytesToJS(g.view.Call("subarray", at, at+4), b[:])
			g.jit.Flush(wtCode, wtCode+0x1000)
		}
		var pc [8]byte
		le.PutUint64(pc[:], wtCode)
		js.CopyBytesToJS(g.view.Call("subarray", wtRegs+regPC, wtRegs+regPC+8), pc[:])
		g.setBudget(wtBudget)
		if ev := g.cpuRun(); ev != evSyscall {
			t.Fatalf("round %d: event %d", round, ev)
		}
		if got := reg0(); got != want {
			t.Errorf("round %d: x0 = %d, want %d", round, got, want)
		}
	}
	if g.jit.Stats.Changed != 1 {
		t.Errorf("%d pages found changed, want 1", g.jit.Stats.Changed)
	}
	if g.jit.Stats.Compares != 1 {
		t.Errorf("the JIT compared the page %d times, want 1 (after it changed)", g.jit.Stats.Compares)
	}
}

// TestWasmExclusive counts to ten with an exclusive load and store, with
// an instruction that the interpreter runs between them: the monitor goes
// from translated code to the interpreter and back.
func TestWasmExclusive(t *testing.T) {
	m := newWMachine(pteR | pteX)
	m.code(wtCode, []uint32{
		0xd2800144, // mov x4, #10
		0x885ffc22, // again: ldaxr w2, [x1]
		0x11000442, // add w2, w2, #1
		0x1ac640a5, // crc32b w5, w5, w6
		0x8803fc22, // stlxr w3, w2, [x1]
		0x35ffff83, // cbnz w3, again
		0xf1000484, // subs x4, x4, #1
		0x54ffff41, // b.ne again
		0xd4000001, // svc #0
	})
	m.setReg(1, wtData+0x800)
	m.setReg(31, wtStack+0x800)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	g := compare(t, "exclusive", m.ram, wtBudget)
	if v := le.Uint32(g.memory()[m.phys(wtData+0x800):]); v != 10 {
		t.Errorf("counted to %d, want 10", v)
	}
}

// wtTight sums the numbers below x0 in a loop of four instructions.
var wtTight = []uint32{
	0xd2800001, // mov x1, #0
	0xd2800002, // mov x2, #0
	0x8b020021, // loop: add x1, x1, x2
	0x91000442, // add x2, x2, #1
	0xeb00005f, // cmp x2, x0
	0x54ffffa3, // b.lo loop
	0xd4000001, // svc #0
}

func BenchmarkWasmTightLoop(b *testing.B) {
	m := newWMachine(pteR | pteX)
	m.code(wtCode, wtTight)
	m.setReg(0, 10_000_000)
	le.PutUint64(m.ram[wtRegs+regPC:], wtCode)
	b.Run("blocks", func(b *testing.B) {
		wasmLoops = false
		defer func() { wasmLoops = true }()
		for range b.N {
			newJSGuest(b, m.ram).run(wtBudget)
		}
	})
	b.Run("loops", func(b *testing.B) {
		for range b.N {
			g := newJSGuest(b, m.ram)
			g.run(wtBudget)
			if v := g.memory(); le.Uint64(v[wtRegs+8:]) != 49999995000000 {
				b.Fatalf("x1 = %d", le.Uint64(v[wtRegs+8:]))
			}
		}
	})
}

// TestWasmValidAnyWord has WebAssembly validate what the translator makes
// of random words, at every offset of a page.
func TestWasmValidAnyWord(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	page := make([]byte, 4096)
	module := js.Global().Get("WebAssembly").Get("Module")
	for round := range 4 {
		for i := range 1024 {
			w := r.Uint32()
			if round%2 == 1 {
				w = aluWord(r) // instructions that are allocated, mostly
			}
			le.PutUint32(page[4*i:], w)
		}
		var funcs []wasmjit.Func
		for off := uint64(0); off < 4096; off += 4 {
			if f, n, _ := translateWasm(page, off, SupportedISA, 0); n > 0 {
				funcs = append(funcs, f)
			}
			if len(funcs) == 64 || off == 4092 && len(funcs) > 0 {
				b := wasmjit.Module(funcs, 4)
				a := js.Global().Get("Uint8Array").New(len(b))
				js.CopyBytesToJS(a, b)
				func() {
					defer func() {
						if e := recover(); e != nil {
							t.Fatalf("near offset %d: %v", off, e)
						}
					}()
					module.New(a)
				}()
				funcs = funcs[:0]
			}
		}
	}
}
