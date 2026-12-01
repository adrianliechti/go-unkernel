package x64

import (
	"bytes"
	"testing"
)

func TestARMCallReturnFlags(t *testing.T) {
	c, m, r := testCPU(t)
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	// CMP sets CF/PF/AF/SF. CALL must pass them into the leaf, and RET
	// must pass the result of the leaf's ADD back to the caller.
	code := []byte{
		0x48, 0x83, 0xf8, 1, // cmp rax,1
		0xe8, 5, 0, 0, 0, // call leaf
		0x0f, 0x92, 0xc2, // setb dl
		0xf4, 0x90,
		0x0f, 0x92, 0xc1, // leaf: setb cl
		0x48, 0x83, 0xc0, 1, // add rax,1
		0xc3,
	}
	copy(m.page[0][:], code)
	r.gpr[4] = 5 * 4096
	for _, input := range []uint64{0, ^uint64(0)} {
		r.rip, r.gpr[0], r.gpr[1], r.gpr[2] = 0, input, 0xaa, 0xaa
		carryIn, carryOut, flags := uint64(1), uint64(0), uint64(0x202)
		if input != 0 {
			carryIn, carryOut, flags = 0, 1, 0x202|cf|af|zf|pf
		}
		before := c.NativeInstructions
		if got := run(c, 128); got != gpf || r.rip != 12 || r.gpr[4] != 5*4096 || r.gpr[1] != carryIn || r.gpr[2] != carryOut || r.flags != flags || r.gpr[0] != input+1 {
			t.Fatalf("event %d rip %x regs %x flags %x", got, r.rip, r.gpr[:5], r.flags)
		}
		if n := c.NativeInstructions - before; n != 6 {
			t.Fatalf("%d instructions ran in ARM64 blocks, want 6", n)
		}
	}
}

func TestARMChainedBudget(t *testing.T) {
	c, m, r := testCPU(t)
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	// inc rax; jmp back. A linked loop must yield before an instruction
	// it has no budget for. The final odd instruction is interpreted.
	copy(m.page[0][:], []byte{0x48, 0xff, 0xc0, 0xeb, 0xfb})
	for _, n := range []uint64{129, 1, 80} {
		prior := le.Uint64(c.ram[32:])
		if got := run(c, n); got != budget || le.Uint64(c.ram[24:]) != 0 || le.Uint64(c.ram[32:]) != prior+n {
			t.Fatalf("budget %d event %d", n, got)
		}
		total := prior + n
		if r.gpr[0] != (total+1)/2 || r.rip != 3*(total%2) {
			t.Fatalf("retired %d rax %d rip %d", total, r.gpr[0], r.rip)
		}
	}
	if c.NativeInstructions < 200 {
		t.Fatalf("only %d native instructions", c.NativeInstructions)
	}
}

type armAliasMemory struct{ *testMemory }

func (m armAliasMemory) UserPage(addr uint64, access uint32) []byte {
	if addr>>12 == 4 {
		return m.page[0][:]
	}
	return m.testMemory.UserPage(addr, access)
}

func TestARMStoreThroughCodeAlias(t *testing.T) {
	c, m, r := testCPU(t)
	c.mem = armAliasMemory{m}
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	// First execute the store on a data page to warm the translated block.
	// Then direct the same store through a writable alias of its own page.
	code := []byte{0xc6, 0x07, 7, 0xb8, 1, 0, 0, 0, 0xf4}
	copy(m.page[0][:], code)
	for j, dst := range []uint64{8192, 4*4096 + 4} {
		r.rip, r.gpr[7] = 0, dst
		if got := run(c, 128); got != gpf || r.rip != 8 {
			t.Fatal("store event", got, r.rip)
		}
		if want := []uint64{1, 7}[j]; r.gpr[0] != want {
			t.Fatalf("stale block: rax=%d want=%d", r.gpr[0], want)
		}
	}
	m.access[0] = 1
	r.rip = 0
	if run(c, 128) != fault || c.access != 2 || r.rip != 0 {
		t.Fatal("lost execute permission")
	}
}

func TestARMRestartableMemoryFault(t *testing.T) {
	c, m, r := testCPU(t)
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	copy(m.page[0][:], []byte{0x48, 0xff, 0xc1, 0x48, 0x89, 0x07, 0xf4}) // inc rcx; mov [rdi],rax
	r.gpr[7], r.gpr[0] = 3*4096-4, 0x8877665544332211
	if run(c, 128) != fault || c.addr != 3*4096 || c.access != 1 || r.rip != 3 || r.gpr[1] != 1 || le.Uint64(c.ram[24:]) != 127 || !bytes.Equal(m.page[2][4092:], []byte{0, 0, 0, 0}) {
		t.Fatal("imprecise cross-page store fault")
	}
	m.access[3] = 3
	if run(c, 128) != gpf || r.rip != 6 || le.Uint32(m.page[2][4092:]) != 0x44332211 || le.Uint32(m.page[3][:]) != 0x88776655 || r.gpr[1] != 1 {
		t.Fatal("restarted store")
	}
}

func TestARMMaskedV2Translation(t *testing.T) {
	c, m, r := testCPU(t)
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	copy(m.page[0][:], []byte{0xf3, 0x48, 0x0f, 0xb8, 0xc1, 0xf4}) // popcnt rax,rcx; hlt
	v2 := isaSSE3 | isaSSSE3 | isaSSE41 | isaSSE42 | isaCX16 | isaLAHF | isaPOPCNT
	for _, mask := range []uint64{v2, v2 &^ isaPOPCNT, v2} {
		c.SetISA(mask)
		r.rip, r.gpr[0], r.gpr[1] = 0, 42, 0xabcd
		before := c.NativeInstructions
		got := run(c, 128)
		if mask&isaPOPCNT != 0 {
			if got != gpf || r.rip != 5 || r.gpr[0] != 10 || c.NativeInstructions-before != 1 {
				t.Fatal("v2 POPCNT", got, r.rip, r.gpr[0])
			}
		} else if got != illegal || r.rip != 0 || r.gpr[0] != 42 || c.NativeInstructions != before {
			t.Fatal("disabled POPCNT ran")
		}
	}
}

// Raise an IRQ while the first load in a linked loop fills its TLB entry.
type armIRQMemory struct {
	*testMemory
	pending []byte
}

func (m armIRQMemory) UserPage(addr uint64, access uint32) []byte {
	if addr == 8192 && access == 0 {
		le.PutUint32(m.pending, 1)
	}
	return m.testMemory.UserPage(addr, access)
}

func TestARMChainedInterrupt(t *testing.T) {
	c, m, r := testCPU(t)
	c.mem = armIRQMemory{m, c.ram[64:68]}
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	le.PutUint64(c.ram[16:], 64)
	r.gpr[6] = 8192
	copy(m.page[0][:], []byte{0x8b, 0x06, 0xeb, 0xfc}) // mov eax,[rsi]; jmp back
	if got := run(c, 128); got != interrupt || r.rip != 0 || c.NativeInstructions != 2 || le.Uint64(c.ram[24:]) != 126 {
		t.Fatalf("event %d rip %x native %d budget %d", got, r.rip, c.NativeInstructions, le.Uint64(c.ram[24:]))
	}
}

func TestARMWordLeaveAtPageEnd(t *testing.T) {
	c, m, r := testCPU(t)
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	copy(m.page[0][:], []byte{0x66, 0xc9, 0xf4})
	m.access[3] = 0
	le.PutUint16(m.page[2][4094:], 0x1234)
	r.gpr[5] = 3*4096 - 2
	if ev := run(c, 128); ev != gpf || r.rip != 2 || r.gpr[4] != 3*4096 || r.gpr[5] != 0x1234 || c.NativeInstructions != 1 {
		t.Fatalf("event %d, rip %#x, rsp %#x, rbp %#x, translated %d", ev, r.rip, r.gpr[4], r.gpr[5], c.NativeInstructions)
	}
}
