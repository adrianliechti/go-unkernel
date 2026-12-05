//go:build arm64 || amd64

package a64

import (
	"encoding/binary"
	"fmt"
	"testing"
)

// The guest's atomic instructions do the same whether the guest has one
// CPU or several (Share), and whether the translator runs them or the
// interpreter: one CPU sees no difference between a plain access and an
// atomic one.
func TestAtomicInstructions(t *testing.T) {
	type program struct {
		name string
		code []uint32
	}
	var programs []program
	add := func(name string, code ...uint32) { programs = append(programs, program{name, append(code, svc)}) }
	// x1 has the address, x2 and x4 operands, x3 and x5 results.
	for size := uint32(0); size < 4; size++ {
		s := size << 30
		n := fmt.Sprintf(" of %d", 1<<size)
		for op, name := range []string{"ldadd", "ldclr", "ldeor", "ldset"} {
			add(name+n, 0x38220023|s|uint32(op)<<12)          // ldxxx w2, w3, [x1]
			add("st"+name[2:]+n, 0x3822003f|s|uint32(op)<<12) // stxxx w2, [x1]
		}
		add("swp"+n, 0x38228023|s)
		add("ldsmax"+n, 0x38224023|s)
		add("ldumin"+n, 0x38227023|s)
		add("cas that swaps"+n, 0x38400025|s, 0x08a57c24|s)  // ldur w5, [x1]; cas w5, w4, [x1]
		add("cas that does not"+n, 0x08a27c24|s, 0xaa0203e3) // cas w2, w4, [x1]; mov x3, x2
		add("casal"+n, 0x38400025|s, 0x08e5fc24|s)
		add("exclusives"+n, 0x085f7c23|s, 0x0b020063, 0x08057c23|s, 0x085f7c26|s) // ldxr w3; add w3, w3, w2; stxr w5, w3; ldxr w6
		add("ordered exclusives"+n, 0x085ffc23|s, 0x0805fc24|s)                   // ldaxr w3; stlxr w5, w4
		add("store exclusive alone"+n, 0x08057c24|s)                              // stxr w5, w4, [x1]
		add("exclusives of another size"+n, 0x085f7c23|s, 0x08057c24|(size+1)&3<<30)
		add("ordered"+n, 0x089ffc24|s, 0x08dffc23|s, 0xd5033fbf, 0xd5033f9f) // stlr w4; ldar w3; dmb sy; dsb sy
	}
	add("barriers", 0xd50339bf, 0xd5033abf, 0xd5033bbf, 0xd5033fdf) // dmb ishld, ishst, ish; isb
	add("exclusive pair of 8", 0x887f1423, 0x88261424)              // ldxp w3, w5, [x1]; stxp w6, w4, w5, [x1]
	add("exclusive pair of 16", 0xc87f1423, 0xc8261424)             // ldxp x3, x5, [x1]; stxp w6, x4, x5, [x1]
	add("clrex", 0xc85f7c23, 0xd503305f, 0xc8057c24)                // ldxr; clrex; stxr
	// One register as both operands, and one that an ARM64 host keeps in
	// the state (memRegs).
	add("cas of one register", 0x08ac7c2c, 0xaa0c03e3)   // cas w12, w12, [x1]; mov x3, x12
	add("ldadd of one register", 0x382c002c, 0xaa0c03e3) // ldadd w12, w12, [x1]; mov x3, x12

	start := [4]uint64{0x8877665544332211, 0x1020304050607080, 0xf0e0d0c0b0a09080, 0x0123456789abcdef}
	type result struct {
		regs [8]uint64
		mem  [4]uint64
	}
	run := func(t *testing.T, p program, shared, translated bool, at uint64) (r result) {
		m := newMachine(t)
		m.e.SetPGD(testPGD)
		ref := NewInterpreter(m.ram, m.e)
		if shared {
			ref.Share()
		}
		data := m.phys(dataVA)
		for i, v := range start {
			binary.LittleEndian.PutUint64(m.ram[data+0x100+8*uint64(i):], v)
		}
		m.setReg(1, dataVA+0x110+at)
		m.setReg(2, 0x8182838485868788)
		m.setReg(3, 0x1111111111111111)
		m.setReg(4, 0x7fffffffffffff01)
		m.setReg(5, 0x2222222222222222)
		m.setReg(6, 0x3333333333333333)
		if translated {
			// The translator, and the interpreter for what it leaves.
			m.code(codeVA, p.code...)
			le.PutUint64(m.ram[testRegs+RegPC:], codeVA)
			le.PutUint64(m.ram[testCPU+CPUBudget:], 100)
			for {
				steps, event := m.e.Run(testCPU, testRegs, false)
				if event < 0 {
					event = ref.Run(testCPU, testRegs, steps)
				}
				if event == EvSyscall {
					break
				}
				if event != 0 {
					t.Fatalf("event %d at %#x", event, m.pc())
				}
			}
		} else {
			m.code(codeVA, p.code...)
			le.PutUint64(m.ram[testRegs+RegPC:], codeVA)
			le.PutUint64(m.ram[testCPU+CPUBudget:], 100)
			if ev := ref.Run(testCPU, testRegs, 100); ev != EvSyscall {
				t.Fatalf("event %d at %#x", ev, m.pc())
			}
		}
		for i := range r.regs {
			r.regs[i] = m.reg(i)
		}
		for i := range r.mem {
			r.mem[i] = binary.LittleEndian.Uint64(m.ram[data+0x100+8*uint64(i):])
		}
		return r
	}
	for _, p := range programs {
		t.Run(p.name, func(t *testing.T) {
			want := run(t, p, false, false, 0)
			if want.mem == start && want.regs[3] == 0x1111111111111111 && want.regs[5] == 0x2222222222222222 && p.name != "barriers" {
				t.Fatalf("the program does nothing: %x", want)
			}
			for _, shared := range []bool{false, true} {
				for _, translated := range []bool{false, true} {
					if got := run(t, p, shared, translated, 0); got != want {
						t.Errorf("shared %v, translated %v:\n got %x\nwant %x", shared, translated, got, want)
					}
					if shared && translated {
						back := withoutLSE()
						if got := run(t, p, shared, translated, 0); got != want {
							t.Errorf("shared, translated, the host's exclusives:\n got %x\nwant %x", got, want)
						}
						back()
					}
				}
			}
		})
	}
}
