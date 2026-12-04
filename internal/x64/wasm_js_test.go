//go:build js

package x64

import (
	"bytes"
	"fmt"
	"math/rand"
	"runtime"
	"syscall/js"
	"testing"

	"github.com/adrianliechti/roomette/internal/a64"
	"github.com/adrianliechti/roomette/internal/wasmjit"
)

// These tests run in Node (GOOS=js): the blocks of x86-64 code run in its
// WebAssembly, against the interpreter on a copy of the same memory.

const (
	xtCPU    = 0x1000
	xtRegs   = 0x2000
	xtPGD    = 0x10000
	xtCode   = 0x400000
	xtData   = 0x800000
	xtStack  = 0x7ff000
	xtRAM    = 1 << 20
	xtBudget = 1 << 24
)

// Page table entries, as the kernel writes them.
const (
	xpteV = 1 << iota
	xpteR
	xpteW
	xpteX
	xpteU
	xpteG
	xpteA
	xpteD
)

type xmachine struct {
	ram  []byte
	next uint64
}

func newXMachine() *xmachine {
	m := &xmachine{ram: make([]byte, xtRAM), next: xtPGD + 0x1000}
	le.PutUint64(m.ram[xtCPU+8:], xtPGD)
	m.mapPage(xtCode, xpteR|xpteX)
	m.mapPage(xtCode+0x1000, xpteR|xpteX)
	m.mapPage(xtData, xpteR|xpteW|xpteD)
	m.mapPage(xtData+0x1000, xpteR|xpteW|xpteD)
	m.mapPage(xtStack, xpteR|xpteW|xpteD)
	return m
}

func (m *xmachine) mapPage(va, flags uint64) {
	table := uint64(xtPGD)
	for level := 3; level > 0; level-- {
		at := table + (va>>(12+9*uint(level))&511)*8
		pte := le.Uint64(m.ram[at:])
		if pte == 0 {
			pte = m.next>>12<<10 | xpteV
			m.next += 0x1000
			le.PutUint64(m.ram[at:], pte)
		}
		table = pte >> 10 << 12
	}
	phys := m.next
	m.next += 0x1000
	le.PutUint64(m.ram[table+(va>>12&511)*8:], phys>>12<<10|flags|xpteV|xpteU|xpteA)
}

func (m *xmachine) phys(va uint64) uint64 {
	table := uint64(xtPGD)
	for level := 3; level >= 0; level-- {
		pte := le.Uint64(m.ram[table+(va>>(12+9*uint(level))&511)*8:])
		table = pte >> 10 << 12
	}
	return table | va&0xfff
}

func (m *xmachine) code(b []byte) {
	for i, v := range b {
		m.ram[m.phys(xtCode+uint64(i))] = v
	}
}

type xstep struct {
	event uint64
	pc    uint64
}

func xRunRef(ram []byte, slice uint64) []xstep {
	mem := a64.NewInterpreter(ram, nil)
	cpu := New(ram, mem)
	var steps []xstep
	for len(steps) < 100000 {
		le.PutUint64(ram[xtCPU+24:], slice)
		ev := cpu.Run(xtCPU, xtRegs)
		steps = append(steps, xstep{ev, le.Uint64(ram[xtRegs+xrRIP:])})
		if ev != budget {
			break
		}
	}
	return steps
}

type xjsGuest struct {
	mem, view js.Value
	ram       []byte
	mirror    *a64.Mirror
	jit       *wasmjit.JS
}

var xtHot uint32 = 1

func newXJSGuest(t testing.TB, image []byte) *xjsGuest {
	g := &xjsGuest{ram: make([]byte, len(image))}
	g.mem = js.Global().Get("WebAssembly").Get("Memory").New(map[string]any{"initial": len(image) >> 16})
	g.view = js.Global().Get("Uint8Array").New(g.mem.Get("buffer"))
	js.CopyBytesToJS(g.view, image)
	g.mirror = a64.NewMirror(uint64(len(image))>>12, func(p uint64) {
		js.CopyBytesToGo(g.ram[p<<12:][:4096], g.view.Call("subarray", p<<12, (p+1)<<12))
	})
	mem := a64.NewInterpreter(g.ram, nil)
	mem.SetMirror(g.mirror)
	mem.SetForeign(func(page []byte) bool { g.jit.Written(page); return false })
	cpu := New(g.ram, mem)
	jit, err := wasmjit.NewJS(g.mem, g.ram, g.mirror.Touch, NewWasmISA(cpu, g.mirror.Touch))
	if err != nil {
		t.Fatal(err)
	}
	jit.Hot = xtHot
	g.jit = jit
	return g
}

func (g *xjsGuest) call(f func() int) int {
	g.mirror.Begin()
	r := f()
	for _, p := range g.mirror.Written {
		js.CopyBytesToJS(g.view.Call("subarray", p<<12, (p+1)<<12), g.ram[p<<12:][:4096])
	}
	return r
}

func (g *xjsGuest) cpuRun() int {
	for n := 0; ; n++ {
		if n == 100000 {
			panic(fmt.Sprintf("cpu_x64_run does not end: %+v", g.jit.Stats))
		}
		ev := g.jit.Run.Invoke(xtCPU, xtRegs).Int()
		if ev >= 0 {
			return ev
		}
		ev = g.call(func() int { return g.jit.Miss(xtCPU, xtRegs, ev) })
		if ev >= 0 {
			return ev
		}
	}
}

func (g *xjsGuest) put(at int, v uint64) {
	var b [8]byte
	le.PutUint64(b[:], v)
	js.CopyBytesToJS(g.view.Call("subarray", at, at+8), b[:])
}

func (g *xjsGuest) get(at int) uint64 {
	var b [8]byte
	js.CopyBytesToGo(b[:], g.view.Call("subarray", at, at+8))
	return le.Uint64(b[:])
}

func (g *xjsGuest) memory() []byte {
	b := make([]byte, g.view.Get("length").Int())
	js.CopyBytesToGo(b, g.view)
	return b
}

func (g *xjsGuest) run(slice uint64) []xstep {
	var steps []xstep
	for len(steps) < 100000 {
		g.put(xtCPU+24, slice)
		ev := g.cpuRun()
		steps = append(steps, xstep{uint64(ev), g.get(xtRegs + xrRIP)})
		if ev != budget {
			break
		}
	}
	return steps
}

var xtTotal, xtInterpreted, xtCompares uint64

func xcompare(t *testing.T, name string, image []byte, slice uint64) *xjsGuest {
	t.Helper()
	if xtCompares++; xtCompares%16 == 0 {
		runtime.GC()
	}
	ref := bytes.Clone(image)
	want := xRunRef(ref, slice)
	g := newXJSGuest(t, image)
	got := g.run(slice)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: steps %v, want %v", name, got[:min(len(got), 6)], want[:min(len(want), 6)])
		return g
	}
	mem := g.memory()
	xtTotal += le.Uint64(mem[xtCPU+32:])
	xtInterpreted += g.jit.Stats.Steps
	for i := range 16 {
		if a, b := le.Uint64(mem[xtRegs+8*i:]), le.Uint64(ref[xtRegs+8*i:]); a != b {
			t.Errorf("%s: %s = %#x, want %#x", name, x86Regs[i], a, b)
			return g
		}
	}
	for _, f := range []struct {
		name  string
		at, n int
	}{{"rip", xtRegs + xrRIP, 8}, {"rflags", xtRegs + xrFlags, 8}, {"budget", xtCPU + 24, 8}, {"count", xtCPU + 32, 8}, {"event", xtCPU + 40, 24}} {
		if !bytes.Equal(mem[f.at:][:f.n], ref[f.at:][:f.n]) {
			t.Errorf("%s: %s = %x, want %x", name, f.name, mem[f.at:][:f.n], ref[f.at:][:f.n])
			return g
		}
	}
	for i := range mem {
		if mem[i] != ref[i] {
			t.Errorf("%s: memory at %#x = %#x, want %#x", name, i, mem[i], ref[i])
			break
		}
	}
	return g
}

var x86Regs = [16]string{"rax", "rcx", "rdx", "rbx", "rsp", "rbp", "rsi", "rdi", "r8", "r9", "r10", "r11", "r12", "r13", "r14", "r15"}

// An encoder of the instructions that the tests use.
type xasm struct {
	b     []byte
	r     *rand.Rand
	avoid int // a register that dst does not give either, if not zero
}

// dst is a register that a program may change: not RSP, RBX (the data
// pointer) or R12 (an index).
func (a *xasm) dst() int {
	for {
		if v := a.r.Intn(16); v != 4 && v != 3 && v != 12 && (a.avoid == 0 || v != a.avoid) {
			return v
		}
	}
}

func (a *xasm) any() int { return a.r.Intn(16) }

// op emits an instruction of operand size w bytes with opcode op (one or
// two bytes), ModRM reg field reg and r/m register rm.
func (a *xasm) rr(w int, op []byte, reg, rm int) {
	if w == 2 {
		a.b = append(a.b, 0x66)
	}
	rex := byte(0x40)
	if w == 8 {
		rex |= 8
	}
	rex |= byte(reg>>3)<<2 | byte(rm>>3)
	if rex != 0x40 || w == 1 && (reg >= 4 || rm >= 4) && a.r.Intn(2) == 0 {
		a.b = append(a.b, rex)
	}
	a.b = append(a.b, op...)
	a.b = append(a.b, 0xc0|byte(reg&7)<<3|byte(rm&7))
}

// rm emits an instruction with a memory operand: [rbx + disp8], or with
// r12*scale too.
func (a *xasm) rm(w int, op []byte, reg int, seg bool) {
	if seg {
		a.b = append(a.b, 0x64) // FS
	}
	if w == 2 {
		a.b = append(a.b, 0x66)
	}
	rex := byte(0x40)
	if w == 8 {
		rex |= 8
	}
	rex |= byte(reg>>3) << 2
	index := a.r.Intn(3) == 0
	if index {
		rex |= 2 // REX.X: r12
	}
	if rex != 0x40 || w == 1 && reg >= 4 {
		a.b = append(a.b, rex)
	}
	a.b = append(a.b, op...)
	disp := byte(a.r.Intn(256) - 128)
	if index {
		a.b = append(a.b, 0x44|byte(reg&7)<<3, byte(a.r.Intn(4))<<6|4<<3|3, disp)
	} else {
		a.b = append(a.b, 0x43|byte(reg&7)<<3, disp)
	}
}

func (a *xasm) width() int { return []int{1, 2, 4, 8, 8, 4}[a.r.Intn(6)] }

func (a *xasm) alu() {
	r := a.r
	n := r.Intn(8)
	w := a.width()
	op8 := byte(0)
	if w == 1 {
		op8 = 1
	}
	switch r.Intn(12) {
	case 0, 1: // ADD OR ADC SBB AND SUB XOR CMP r/m, r
		code := []byte{0, 0x08, 0x20, 0x28, 0x30, 0x38, 0x10, 0x18}[n%8]
		a.rr(w, []byte{code + 1 - op8}, a.any(), a.dst())
	case 2: // ... r/m, imm8
		if w == 1 {
			a.rr(1, []byte{0x80}, []int{0, 1, 4, 5, 6, 7, 2, 3}[n], a.dst())
		} else {
			a.rr(w, []byte{0x83}, []int{0, 1, 4, 5, 6, 7, 2, 3}[n], a.dst())
		}
		a.b = append(a.b, byte(r.Intn(256)))
	case 3: // TEST r/m, r
		a.rr(w, []byte{0x85 - op8}, a.any(), a.dst())
	case 4: // INC DEC NOT NEG
		if r.Intn(2) == 0 {
			a.rr(w, []byte{0xff - op8}, r.Intn(2), a.dst())
		} else {
			a.rr(w, []byte{0xf7 - op8}, 2+r.Intn(2), a.dst())
		}
	case 5: // SHL SHR SAR by an immediate, or by one
		ext := []int{4, 5, 7}[r.Intn(3)]
		if r.Intn(3) == 0 {
			a.rr(w, []byte{0xd1 - op8}, ext, a.dst())
		} else {
			a.rr(w, []byte{0xc1 - op8}, ext, a.dst())
			a.b = append(a.b, byte(r.Intn(70)))
		}
	case 6: // IMUL r, r/m and r, r/m, imm8
		if w == 1 {
			w = 4
		}
		if r.Intn(2) == 0 {
			a.rr(w, []byte{0x0f, 0xaf}, a.dst(), a.any())
		} else {
			a.rr(w, []byte{0x6b}, a.dst(), a.any())
			a.b = append(a.b, byte(r.Intn(256)))
		}
	case 7: // MOV r/m, r; MOV r, imm
		if r.Intn(2) == 0 {
			a.rr(w, []byte{0x89 - op8}, a.any(), a.dst())
		} else {
			d := a.dst()
			if d >= 8 {
				a.b = append(a.b, 0x49)
			} else {
				a.b = append(a.b, 0x48)
			}
			a.b = append(a.b, 0xb8+byte(d&7))
			a.b = le.AppendUint64(a.b, r.Uint64())
		}
	case 8: // CMOVcc, SETcc
		if r.Intn(2) == 0 {
			if w == 1 {
				w = 8
			}
			a.rr(w, []byte{0x0f, 0x40 + byte(r.Intn(16))}, a.dst(), a.any())
		} else {
			a.rr(1, []byte{0x0f, 0x90 + byte(r.Intn(16))}, 0, a.dst())
		}
	case 9: // MOVZX, MOVSX, MOVSXD
		switch r.Intn(3) {
		case 0:
			a.rr([]int{2, 4, 8}[r.Intn(3)], []byte{0x0f, 0xb6 + byte(r.Intn(2))*8}, a.dst(), a.any())
		case 1:
			a.rr([]int{4, 8}[r.Intn(2)], []byte{0x0f, 0xb7 + byte(r.Intn(2))*8}, a.dst(), a.any())
		default:
			a.rr(8, []byte{0x63}, a.dst(), a.any())
		}
	case 10: // CBW CWDE CDQE CWD CDQ CQO
		ops := [][]byte{{0x66, 0x98}, {0x98}, {0x48, 0x98}, {0x66, 0x99}, {0x99}, {0x48, 0x99}}
		a.b = append(a.b, ops[r.Intn(len(ops))]...)
	case 11: // XCHG r, r; LEA
		if r.Intn(2) == 0 {
			a.rr(8, []byte{0x87}, a.dst(), a.dst())
		} else {
			d := a.dst()
			a.b = append(a.b, 0x4a|byte(d>>3)<<2, 0x8d, 0x44|byte(d&7)<<3, byte(r.Intn(4))<<6|4<<3|3, byte(r.Intn(256)))
		}
	}
}

func (a *xasm) mem() {
	r := a.r
	w := a.width()
	op8 := byte(0)
	if w == 1 {
		op8 = 1
	}
	seg := r.Intn(8) == 0
	switch r.Intn(7) {
	case 0: // MOV r, m
		a.rm(w, []byte{0x8b - op8}, a.dst(), seg)
	case 1: // MOV m, r
		a.rm(w, []byte{0x89 - op8}, a.any(), seg)
	case 2: // ALU m, r and r, m
		code := []byte{0, 0x08, 0x20, 0x28, 0x30, 0x38}[r.Intn(6)]
		a.rm(w, []byte{code + 1 - op8 + byte(r.Intn(2))*2}, a.dst(), seg)
	case 3: // MOVZX, MOVSX from memory
		a.rm([]int{4, 8}[r.Intn(2)], []byte{0x0f, []byte{0xb6, 0xb7, 0xbe, 0xbf}[r.Intn(4)]}, a.dst(), seg)
	case 4: // INC, NEG, SHL of memory
		if r.Intn(2) == 0 {
			a.rm(w, []byte{0xff - op8}, r.Intn(2), seg)
		} else {
			a.rm(w, []byte{0xc1 - op8}, 4, seg)
			a.b = append(a.b, byte(1+r.Intn(5)))
		}
	case 5: // PUSH and POP
		s := a.dst()
		d := a.dst()
		if s >= 8 {
			a.b = append(a.b, 0x41)
		}
		a.b = append(a.b, 0x50+byte(s&7))
		if d >= 8 {
			a.b = append(a.b, 0x41)
		}
		a.b = append(a.b, 0x58+byte(d&7))
	case 6: // MOV r, [rip + disp32], into the code
		d := a.dst()
		a.b = append(a.b, 0x48|byte(d>>3)<<2, 0x8b, 0x05|byte(d&7)<<3)
		a.b = le.AppendUint32(a.b, uint32(-int32(len(a.b))-4+int32(r.Intn(64))))
	}
}

// branch is a forward jump over the next instruction, which is a NOP:
// conditional, or not.
func (a *xasm) branch() {
	if a.r.Intn(4) == 0 {
		a.b = append(a.b, 0xeb, 1, 0x90)
		return
	}
	a.b = append(a.b, 0x70+byte(a.r.Intn(16)), 1, 0x90)
}

var xtValues = []uint64{0, 1, 2, 0x7f, 0x80, 0xff, 0x7fff, 0x8000, 0xffff, 0x7fffffff, 0x80000000, 0xffffffff,
	0x100000000, 0x7fffffffffffffff, 0x8000000000000000, 0xffffffffffffffff}

func xRandomImage(r *rand.Rand, code []byte) []byte {
	m := newXMachine()
	m.code(append(code, 0x0f, 0x05)) // SYSCALL
	for i := range 16 {
		v := r.Uint64()
		if r.Intn(2) == 0 {
			v = xtValues[r.Intn(len(xtValues))]
		}
		le.PutUint64(m.ram[xtRegs+8*i:], v)
	}
	le.PutUint64(m.ram[xtRegs+8*3:], xtData+0x800) // rbx
	le.PutUint64(m.ram[xtRegs+8*12:], uint64(r.Intn(64)))
	le.PutUint64(m.ram[xtRegs+8*4:], xtStack+0x800)
	le.PutUint64(m.ram[xtRegs+xrRIP:], xtCode)
	le.PutUint64(m.ram[xtRegs+xrFlags:], 0x202|uint64(r.Intn(1<<12))&xArith)
	le.PutUint64(m.ram[xtRegs+xrFS:], xtData+0x400)
	r.Read(m.ram[m.phys(xtData):][:4096])
	r.Read(m.ram[m.phys(xtData+0x1000):][:4096])
	return m.ram
}

func TestWasmRandomX86(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := range 3000 {
		a := &xasm{r: r}
		for k := range 30 {
			switch {
			case k < 28 && r.Intn(8) == 0:
				a.branch()
			case r.Intn(3) == 0:
				a.mem()
			default:
				a.alu()
			}
		}
		slice := uint64(xtBudget)
		if n%4 == 0 {
			slice = uint64(1 + r.Intn(9))
		}
		xcompare(t, fmt.Sprintf("program %d % x", n, a.b), xRandomImage(r, a.b), slice)
		if t.Failed() {
			return
		}
	}
	t.Logf("%d instructions, %d of them translated", xtTotal, xtTotal-xtInterpreted)
}

// TestWasmRandomLoopsX86 runs loops of random instructions, which the
// translator makes loops of WebAssembly: R13 counts the times round.
func TestWasmRandomLoopsX86(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	for n := range 1500 {
		a := &xasm{r: r, avoid: 13}
		a.b = append(a.b, 0x41, 0xbd)
		a.b = le.AppendUint32(a.b, uint32(1+r.Intn(20))) // mov r13d, k
		start := len(a.b)
		body := 2 + r.Intn(10)
		for k := range body {
			switch {
			case k < body-1 && r.Intn(8) == 0:
				a.branch()
			case r.Intn(3) == 0:
				a.mem()
			default:
				a.alu()
			}
		}
		a.b = append(a.b, 0x49, 0xff, 0xcd, 0x0f, 0x85) // dec r13; jnz
		a.b = le.AppendUint32(a.b, uint32(start-len(a.b)-4))
		slice := uint64(xtBudget)
		if n%3 == 0 {
			slice = uint64(1 + r.Intn(40))
		}
		xcompare(t, fmt.Sprintf("loop %d % x", n, a.b), xRandomImage(r, a.b), slice)
		if t.Failed() {
			return
		}
	}
}

// xtLoop sums i*i for i below rdi into rax, with a call, a push and a pop
// on the way.
var xtLoop = []byte{
	0x31, 0xc0, // xor eax, eax
	0x31, 0xc9, // xor ecx, ecx
	// loop:
	0x48, 0x89, 0xca, // mov rdx, rcx
	0x48, 0x0f, 0xaf, 0xd1, // imul rdx, rcx
	0xe8, 0x10, 0x00, 0x00, 0x00, // call add
	0x48, 0xff, 0xc1, // inc rcx
	0x48, 0x39, 0xf9, // cmp rcx, rdi
	0x72, 0xec, // jb loop
	0x0f, 0x05, // syscall
	0x90, 0x90, 0x90, 0x90, 0x90, 0x90, // nops
	// add:
	0x52,             // push rdx
	0x48, 0x01, 0xd0, // add rax, rdx
	0x5a, // pop rdx
	0xc3, // ret
}

func TestWasmLoopX86(t *testing.T) {
	m := newXMachine()
	m.code(xtLoop)
	le.PutUint64(m.ram[xtRegs+8*7:], 1000)
	le.PutUint64(m.ram[xtRegs+8*4:], xtStack+0x800)
	le.PutUint64(m.ram[xtRegs+xrRIP:], xtCode)
	le.PutUint64(m.ram[xtRegs+xrFlags:], 0x202)
	g := xcompare(t, "loop", m.ram, xtBudget)
	if v := g.get(xtRegs); v != 332833500 {
		t.Errorf("rax = %d, want 332833500", v)
	}
	xcompare(t, "loop in slices", m.ram, 97)
}

func BenchmarkWasmLoopX86(b *testing.B) {
	m := newXMachine()
	m.code(xtLoop)
	le.PutUint64(m.ram[xtRegs+8*7:], 1_000_000)
	le.PutUint64(m.ram[xtRegs+8*4:], xtStack+0x800)
	le.PutUint64(m.ram[xtRegs+xrRIP:], xtCode)
	le.PutUint64(m.ram[xtRegs+xrFlags:], 0x202)
	b.Run("interpreter", func(b *testing.B) {
		for range b.N {
			xRunRef(bytes.Clone(m.ram), xtBudget)
		}
	})
	b.Run("wasm", func(b *testing.B) {
		for range b.N {
			newXJSGuest(b, m.ram).run(xtBudget)
		}
	})
}
