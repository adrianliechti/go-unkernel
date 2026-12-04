//go:build darwin && arm64

package a64

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
	"unsafe"

	"github.com/adrianliechti/roomette/internal/jitmem"
)

// The processor of every Apple silicon Mac since the M2 has the extensions
// of ARMv8.1 to ARMv8.6 that are not pointer authentication's: these tests
// run their instructions on it, and the interpreter has to compute the same.
// (Pointer authentication has the host's keys, and the top byte of macOS's
// pointers is not Linux's: pauth_test.go has what Linux on the same
// processor computes.)

// nativeState is what a native run starts from and leaves: x0 to x17,
// NZCV, FPSR and v0 to v3.
type nativeState struct {
	x          [18]uint64
	nzcv, fpsr uint64
	lr, _      uint64
	v          [4][16]byte
}

const (
	nsNZCV = 144
	nsFPSR = 152
	nsLR   = 160
	nsV    = 176
)

// nativeRunner runs code on the processor, between a prologue that loads a
// nativeState and an epilogue that stores it.
type nativeRunner struct {
	code []byte
}

func newNativeRunner(t *testing.T) *nativeRunner {
	code, err := jitmem.Map(1 << 16)
	if err != nil {
		t.Skip("no executable memory:", err)
	}
	t.Cleanup(func() { jitmem.Unmap(code) })
	return &nativeRunner{code: code}
}

func (r *nativeRunner) run(s *nativeState, body []uint32) {
	const st = 27 // x27 holds the state
	var a asm
	a.emit(0xaa0003e0 | st) // mov x27, x0
	a.strX(30, st, nsLR)
	a.ldpQ(0, 1, st, nsV)
	a.ldpQ(2, 3, st, nsV+32)
	a.ldrX(26, st, nsNZCV)
	a.emit(0xd51b4200 | 26) // msr nzcv, x26
	a.ldrX(26, st, nsFPSR)
	a.emit(0xd51b4420 | 26) // msr fpsr, x26
	for i := uint32(0); i < 18; i += 2 {
		a.ldpX(i, i+1, st, int64(8*i))
	}
	for _, w := range body {
		a.emit(w)
	}
	for i := uint32(0); i < 18; i += 2 {
		a.stpX(i, i+1, st, int64(8*i))
	}
	a.emit(0xd53b4200 | 26) // mrs x26, nzcv
	a.strX(26, st, nsNZCV)
	a.emit(0xd53b4420 | 26) // mrs x26, fpsr
	a.strX(26, st, nsFPSR)
	a.stpQ(0, 1, st, nsV)
	a.stpQ(2, 3, st, nsV+32)
	a.ldrX(30, st, nsLR)
	a.emit(0xd65f03c0) // ret
	jitmem.BeginWrite()
	for i, w := range a.w {
		le.PutUint32(r.code[4*i:], w)
	}
	jitmem.EndWrite(unsafe.Pointer(&r.code[0]), 4*len(a.w))
	enter(uintptr(unsafe.Pointer(&r.code[0])), uintptr(unsafe.Pointer(s)))
}

// interpret runs body on the interpreter from the same state, with the
// guest's data page at dataVA holding data; x1 is then dataVA+off.
func interpret(t *testing.T, m *machine, ref *Interpreter, s nativeState, body []uint32) nativeState {
	m.code(codeVA, append(body, svc)...)
	regs := m.ram[testRegs:]
	clear(regs[:RegV+32*16])
	for i, v := range s.x {
		m.setReg(i, v)
	}
	le.PutUint32(regs[RegNZCV:], uint32(s.nzcv))
	le.PutUint32(regs[RegFPSR:], uint32(s.fpsr))
	for i, v := range s.v {
		copy(regs[RegV+16*i:], v[:])
	}
	le.PutUint64(regs[RegPC:], codeVA)
	le.PutUint64(m.ram[testCPU+CPUBudget:], 1<<10)
	if ev := ref.Run(testCPU, testRegs, 1<<10); ev != EvSyscall {
		t.Fatalf("%08x: event %d", body, ev)
	}
	var out nativeState
	for i := range out.x {
		out.x[i] = m.reg(i)
	}
	out.nzcv = uint64(le.Uint32(regs[RegNZCV:]))
	out.fpsr = uint64(le.Uint32(regs[RegFPSR:]))
	for i := range out.v {
		copy(out.v[i][:], regs[RegV+16*i:])
	}
	return out
}

func TestV86Native(t *testing.T) {
	if !hostHas.rdm || !hostHas.dotProd || !hostHas.flagM || !hostHas.flagM2 {
		t.Skip("the processor lacks RDM, DotProd or the flag instructions")
	}
	nr := newNativeRunner(t)
	m := newMachine(t)
	m.e.SetPGD(testPGD)
	ref := NewInterpreter(m.ram, nil)
	r := rand.New(rand.NewPCG(13, 14))
	whole := make([]byte, 2*4096) // and a page of it
	buf := whole[4096-uintptr(unsafe.Pointer(&whole[0]))%4096:][:4096]
	page := m.ram[m.phys(dataVA):][:4096]

	type form struct {
		name string
		body []uint32
		mem  bool // x1 points into memory
	}
	var forms []form
	add := func(name string, mem bool, body ...uint32) { forms = append(forms, form{name, body, mem}) }
	// RDM and DotProd, every form.
	for q := uint32(0); q < 2; q++ {
		for size := uint32(1); size < 3; size++ {
			add(fmt.Sprintf("sqrdmlah q%d size %d", q, size), false, 0x2e008400|q<<30|size<<22|2<<16|1<<5)
			add(fmt.Sprintf("sqrdmlsh q%d size %d", q, size), false, 0x2e008c00|q<<30|size<<22|2<<16|1<<5|3)
			for idx := uint32(0); idx < 8>>(size-1); idx++ {
				w := q<<30 | size<<22 | 2<<16 | 1<<5
				if size == 1 {
					w |= idx>>2<<11 | idx>>1&1<<21 | idx&1<<20
				} else {
					w |= idx>>1<<11 | idx&1<<21
				}
				add(fmt.Sprintf("sqrdmlah elem q%d size %d [%d]", q, size, idx), false, 0x2f00d000|w)
				add(fmt.Sprintf("sqrdmlsh elem q%d size %d [%d]", q, size, idx), false, 0x2f00f000|w)
			}
		}
		add(fmt.Sprintf("sdot q%d", q), false, 0x0e809400|q<<30|2<<16|1<<5)
		add(fmt.Sprintf("udot q%d", q), false, 0x2e809400|q<<30|2<<16|1<<5)
		for idx := uint32(0); idx < 4; idx++ {
			add(fmt.Sprintf("sdot elem q%d [%d]", q, idx), false, 0x0f80e000|q<<30|idx>>1<<11|idx&1<<21|2<<16|1<<5)
			add(fmt.Sprintf("udot elem q%d [%d]", q, idx), false, 0x2f80e000|q<<30|idx>>1<<11|idx&1<<21|3<<16|1<<5)
		}
	}
	for size := uint32(1); size < 3; size++ {
		add("sqrdmlah scalar", false, 0x7e008400|size<<22|2<<16|1<<5)
		add("sqrdmlsh scalar", false, 0x7e008c00|size<<22|2<<16|1<<5)
		add("sqrdmlah scalar elem", false, 0x7f00d000|size<<22|1<<11|2<<16|1<<5)
		add("sqrdmlsh scalar elem", false, 0x7f00f000|size<<22|1<<21|2<<16|1<<5)
	}
	// FlagM and FlagM2.
	add("cfinv", false, 0xd500401f)
	add("axflag", false, 0xd500405f)
	add("xaflag", false, 0xd500403f)
	add("setf8", false, 0x3a00080d|2<<5)
	add("setf16", false, 0x3a00480d|2<<5)
	for range 32 {
		add("rmif", false, 0xba000400|uint32(r.IntN(64))<<15|2<<5|uint32(r.IntN(16)))
	}
	// LRCPC and LRCPC2, every size and sign, at offsets within 16 bytes:
	// unaligned ones too, which LSE2 allows.
	for size := uint32(0); size < 4; size++ {
		add(fmt.Sprintf("ldapr size %d", size), true, 0x38bfc000|size<<30|1<<5|2)
		for opc := uint32(0); opc < 4; opc++ {
			if _, ok := RcpcWord(0x19000000 | size<<30 | opc<<22); !ok {
				continue
			}
			for _, off := range []int32{0, 1, -1, 3, 8} {
				if 4+off+1<<size > 16 {
					continue
				}
				add(fmt.Sprintf("ldapur/stlur size %d opc %d %+d", size, opc, off), true, 0x19000000|size<<30|opc<<22|uint32(off)&0x1ff<<12|1<<5|2)
			}
		}
	}
	// LSE2: what is unaligned within 16 bytes.
	add("ldar +3", true, 0x91000c24, 0xc8dffc82)                  // add x4, x1, #3; ldar x2, [x4]
	add("ldadd +5", true, 0x91001424, 0xb8230082)                 // add x4, x1, #5; ldadd w3, w2, [x4]
	add("cas +2", true, 0x91000824, 0xc8a37c82)                   // add x4, x1, #2; cas x3, x2, [x4]
	add("ldxr stxr +1", true, 0x91000424, 0xc85f7c82, 0xc8057c83) // add x4, x1, #1; ldxr x2, [x4]; stxr w5, x3, [x4]
	// DIT and SB.
	add("dit", false, 0xd503415f, 0xd53b42a2, 0xd51b42a3, 0xd53b42a4, 0xd503405f, 0xd53b42a5)
	add("sb", false, 0xd50330ff)

	for _, f := range forms {
		for i := range 64 {
			var s nativeState
			for j := range s.x {
				s.x[j] = r.Uint64()
				if i%4 == 0 {
					s.x[j] &= 0x1ff00
				}
			}
			s.x[3] |= 1 << 24 // for msr dit
			s.nzcv = uint64(i%16) << 28
			s.fpsr = uint64(r.IntN(2)) << 27
			edges := []uint64{0, 0x8000800080008000, 0x7fff7fff7fff7fff, 0x8000000080000000, 0x7fffffff7fffffff, ^uint64(0)}
			for j := range s.v {
				for k := 0; k < 16; k += 8 {
					v := r.Uint64()
					if i%2 == 1 {
						v = edges[r.IntN(len(edges))]
					}
					le.PutUint64(s.v[j][k:], v)
				}
			}
			off := 0
			if f.mem {
				off = 16*(1+r.IntN(200)) + 4 // the base is 4 bytes into 16
				for j := range buf {
					buf[j] = byte(r.Uint32())
				}
				copy(page, buf)
			}
			native := s
			if f.mem {
				native.x[1] = uint64(uintptr(unsafe.Pointer(&buf[off])))
				s.x[1] = dataVA + uint64(off)
			}
			nr.run(&native, f.body)
			got := interpret(t, m, ref, s, f.body)
			// x1 and x4 are addresses: the host's or the guest's.
			native.x[1], got.x[1] = 0, 0
			if f.mem {
				native.x[4], got.x[4] = 0, 0
			}
			native.nzcv &= 0xf0000000
			native.fpsr &= 1 << 27
			if native.x != got.x || native.nzcv != got.nzcv || native.fpsr != got.fpsr || native.v != got.v {
				t.Errorf("%s (%08x), input %d:\n processor   %x %08x %08x %x\n interpreter %x %08x %08x %x", f.name, f.body, i,
					native.x, native.nzcv, native.fpsr, native.v, got.x, got.nzcv, got.fpsr, got.v)
				break
			}
			if f.mem && !bytes.Equal(buf, page) {
				t.Errorf("%s (%08x), input %d: memory differs", f.name, f.body, i)
				break
			}
		}
	}
	t.Logf("%d forms, %d inputs each", len(forms), 64)
}
