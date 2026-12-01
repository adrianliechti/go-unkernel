//go:build amd64 || arm64

package x64

import "testing"

// mapMemory maps guest pages to physical pages with permissions
// (bit 0 read, 1 write, 2 execute), so that one physical page can be at
// several guest addresses.
type mapMemory struct {
	pages map[uint64]*mapPage
}

type mapPage struct {
	mem    *[4096]byte
	access uint8
}

func (*mapMemory) SetAddressSpace(uint64, uint64) {}
func (m *mapMemory) UserPage(addr uint64, access uint32) []byte {
	p := m.pages[addr>>12]
	if p == nil || p.access&(1<<access) == 0 {
		return nil
	}
	return p.mem[:]
}

func mapCPU(t *testing.T) (*CPU, *mapMemory, *registers) {
	t.Helper()
	c, _, r := testCPU(t)
	m := &mapMemory{pages: map[uint64]*mapPage{}}
	c.mem = m
	return c, m, r
}

// A physical page P at two guest pages, V1 and V2, each followed by a
// different page. A block of P whose last instruction ends in the page
// after is made at V2; at V1, where P was looked at before the block
// existed, the instruction's end is another.
func TestEngineTailAtAlias(t *testing.T) {
	for _, native := range []bool{false, true} {
		c, m, r := mapCPU(t)
		if native {
			c.EnableNative()
			if c.eng == nil || !c.eng.ready() {
				t.Skip("executable memory unavailable")
			}
		}
		var p, q1, q2 [4096]byte
		const v1, v2 = 0x10, 0x20
		m.pages[v1] = &mapPage{&p, 5}
		m.pages[v1+1] = &mapPage{&q1, 5}
		m.pages[v2] = &mapPage{&p, 5}
		m.pages[v2+1] = &mapPage{&q2, 5}
		p[0] = 0xf4 // hlt
		p[0xffe], p[0xfff] = 0x48, 0xff
		q1[0], q1[1] = 0xc3, 0xf4 // ...inc rbx; hlt
		q2[0], q2[1] = 0xc0, 0xf4 // ...inc rax; hlt

		// 1: P at V1 runs (and is looked at) first.
		r.rip = v1 << 12
		if ev := run(c, 128); ev != gpf {
			t.Fatalf("native %v: step 1 event %d", native, ev)
		}
		// 2: the block at the end of P, made at V2.
		r.rip, r.gpr[0], r.gpr[3] = v2<<12|0xffe, 0, 0
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 1 || r.gpr[3] != 0 {
			t.Fatalf("native %v: at V2 event %d rax %d rbx %d", native, ev, r.gpr[0], r.gpr[3])
		}
		// 3: the same place at V1, where the instruction is inc rbx.
		r.rip, r.gpr[0], r.gpr[3] = v1<<12|0xffe, 0, 0
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 0 || r.gpr[3] != 1 {
			t.Fatalf("native %v: at V1 event %d rax %d rbx %d (want rax 0, rbx 1)", native, ev, r.gpr[0], r.gpr[3])
		}
	}
}

// The lists of entries in use do not grow with every flush of one page.
func TestEngineUsedListsGrow(t *testing.T) {
	c, m, r := testCPU(t)
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	copy(m.page[0][:], []byte{0x8b, 0x06, 0x48, 0xff, 0xc0, 0xf4}) // mov eax,[rsi]; inc rax; hlt
	r.gpr[6] = 8192
	for range 1000 {
		r.rip = 0
		if ev := run(c, 128); ev != gpf {
			t.Fatal(ev)
		}
		c.Flush(0, 3*4096)
	}
	e := c.eng
	if len(e.tlbUsed.at) > 100 || len(e.jcUsed.at) > 100 || len(e.xUsed.at) > 100 {
		t.Errorf("after 1000 flushes: %d TLB entries, %d jump cache entries, %d executable pages listed as in use",
			len(e.tlbUsed.at), len(e.jcUsed.at), len(e.xUsed.at))
	}
}

// One mapping only: the kernel gives the page after a copy of what it had
// (a copy on write, say) and says so. The block that ends there is good
// again, but its new page is not watched, and the guest's store into it
// afterwards is not seen.
func TestEngineTailAfterCopy(t *testing.T) {
	for _, native := range []bool{false, true} {
		c, m, r := mapCPU(t)
		if native {
			c.EnableNative()
			if c.eng == nil || !c.eng.ready() {
				t.Skip("executable memory unavailable")
			}
		}
		var p, q, q2, w [4096]byte
		const v, store = 0x10, 0x40
		m.pages[v] = &mapPage{&p, 5}
		m.pages[v+1] = &mapPage{&q, 5}
		m.pages[store] = &mapPage{&w, 5}
		p[0xffe], p[0xfff] = 0x48, 0xff
		q[0], q[1] = 0xc0, 0xf4 // ...inc rax; hlt
		// mov byte [(v+1)<<12], 0xc3; hlt
		copy(w[:], []byte{0xc6, 0x04, 0x25, 0x00, 0x10, 0x01, 0x00, 0xc3, 0xf4})

		r.rip = v<<12 | 0xffe
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 1 {
			t.Fatalf("native %v: event %d rax %d", native, ev, r.gpr[0])
		}
		// The kernel: a writable copy in place of the page after.
		q2 = q
		m.pages[v+1] = &mapPage{&q2, 7}
		c.Flush((v+1)<<12, (v+2)<<12)
		r.rip, r.gpr[0] = v<<12|0xffe, 0
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 1 {
			t.Fatalf("native %v: after the copy event %d rax %d", native, ev, r.gpr[0])
		}
		// The guest makes the instruction inc rbx.
		r.rip = store << 12
		if ev := run(c, 128); ev != gpf || q2[0] != 0xc3 {
			t.Fatalf("native %v: store event %d byte %#x", native, ev, q2[0])
		}
		r.rip, r.gpr[0], r.gpr[3] = v<<12|0xffe, 0, 0
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 0 || r.gpr[3] != 1 {
			t.Fatalf("native %v: after the store event %d rax %d rbx %d (want rax 0, rbx 1)", native, ev, r.gpr[0], r.gpr[3])
		}
	}
}

// The same, but the page after V1 starts as the one after V2 does when the
// block is first found at V1, and the guest changes it afterwards: the
// page after V1 is never one that the engine watches.
func TestEngineTailAtAliasStore(t *testing.T) {
	for _, native := range []bool{false, true} {
		c, m, r := mapCPU(t)
		if native {
			c.EnableNative()
			if c.eng == nil || !c.eng.ready() {
				t.Skip("executable memory unavailable")
			}
		}
		var p, q1, q2, w [4096]byte
		const v1, v2, data, store = 0x10, 0x20, 0x30, 0x40
		m.pages[v1] = &mapPage{&p, 5}
		m.pages[v1+1] = &mapPage{&q1, 5}
		m.pages[v2] = &mapPage{&p, 5}
		m.pages[v2+1] = &mapPage{&q2, 5}
		m.pages[data] = &mapPage{&q1, 3} // a writable alias of the page after V1
		m.pages[store] = &mapPage{&w, 5}
		p[0xffe], p[0xfff] = 0x48, 0xff
		q1[0], q1[1] = 0xc0, 0xf4 // ...inc rax; hlt
		q2[0], q2[1] = 0xc0, 0xf4 // ...inc rax; hlt
		// mov byte [data<<12], 0xc3; hlt
		copy(w[:], []byte{0xc6, 0x04, 0x25, 0x00, 0x00, data >> 4, 0x00, 0xc3, 0xf4})

		r.rip = v2<<12 | 0xffe
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 1 {
			t.Fatalf("native %v: at V2 event %d rax %d", native, ev, r.gpr[0])
		}
		r.rip, r.gpr[0] = v1<<12|0xffe, 0
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 1 {
			t.Fatalf("native %v: at V1 event %d rax %d", native, ev, r.gpr[0])
		}
		// The guest makes the instruction at V1 inc rbx.
		r.rip = store << 12
		if ev := run(c, 128); ev != gpf || q1[0] != 0xc3 {
			t.Fatalf("native %v: store event %d byte %#x", native, ev, q1[0])
		}
		r.rip, r.gpr[0], r.gpr[3] = v1<<12|0xffe, 0, 0
		if ev := run(c, 128); ev != gpf || r.gpr[0] != 0 || r.gpr[3] != 1 {
			t.Fatalf("native %v: at V1 after the store event %d rax %d rbx %d (want rax 0, rbx 1)", native, ev, r.gpr[0], r.gpr[3])
		}
	}
}
