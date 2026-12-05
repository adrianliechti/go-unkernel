//go:build amd64 || arm64

package x64

import "testing"

// spacesMemory has the pages of several address spaces, by where their page
// tables are: five pages each, which two address spaces may share.
type spacesMemory struct {
	pages  map[uint64]*[5][]byte
	access map[uint64]*[5]uint8
	pgd    uint64
}

func (m *spacesMemory) SetAddressSpace(_, pgd uint64) { m.pgd = pgd }
func (m *spacesMemory) UserPage(addr uint64, access uint32) []byte {
	n := addr >> 12
	p, a := m.pages[m.pgd], m.access[m.pgd]
	if n >= 5 || p == nil || p[n] == nil || a[n]&(1<<access) == 0 {
		return nil
	}
	return p[n]
}

// The engine keeps what it knows of an address space when another one runs,
// and takes it up where it left it when the kernel switches back.
func TestEngineAddressSpaces(t *testing.T) {
	c, _, r := testCPU(t)
	const pgdA, pgdB = 0x1000, 0x2000
	m := &spacesMemory{pages: map[uint64]*[5][]byte{}, access: map[uint64]*[5]uint8{}}
	for _, pgd := range []uint64{pgdA, pgdB} {
		m.pages[pgd], m.access[pgd] = &[5][]byte{}, &[5]uint8{5, 5, 3, 1, 3}
		for i := range m.pages[pgd] {
			m.pages[pgd][i] = make([]byte, 4096)
		}
	}
	c.mem = m
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		t.Skip("executable memory unavailable")
	}
	e := c.eng
	in := func(pgd, rip, rax uint64) uint64 {
		t.Helper()
		le.PutUint64(c.ram[8:], pgd)
		r.rip, r.gpr[0], r.gpr[7] = rip, rax, 2*4096+8
		if got := run(c, 128); got != gpf {
			t.Fatalf("event %d at %#x in %#x", got, r.rip, pgd)
		}
		return r.gpr[0]
	}
	copy(m.pages[pgdA][0], []byte{0x48, 0x8b, 0x07, 0xf4})                   // mov rax, [rdi]; hlt
	copy(m.pages[pgdB][0], []byte{0x48, 0x8b, 0x07, 0x48, 0xff, 0xc0, 0xf4}) // and inc rax
	le.PutUint64(m.pages[pgdA][2][8:], 10)
	le.PutUint64(m.pages[pgdB][2][8:], 20)
	if rax := in(pgdA, 0, 0); rax != 10 {
		t.Fatalf("rax %d in A, want 10", rax)
	}
	if rax := in(pgdB, 0, 0); rax != 21 {
		t.Fatalf("rax %d in B, want 21", rax)
	}

	// Back to A: its pages and its code are where they were. Its jump
	// cache is not, and find puts that back without a look at the page.
	compares, misses := e.stats.Compares, e.stats.Misses
	if rax := in(pgdA, 0, 0); rax != 10 || e.stats.Kept != 1 || e.stats.Compares != compares || e.stats.Misses != misses {
		t.Errorf("back in A: rax %d, %d kept, %d pages compared and %d misses, want 10, 1, 0 and 0", rax, e.stats.Kept, e.stats.Compares-compares, e.stats.Misses-misses)
	}

	// A's data page moves while B runs, and the kernel flushes A's mapping.
	in(pgdB, 0, 0)
	m.pages[pgdA][2] = make([]byte, 4096)
	le.PutUint64(m.pages[pgdA][2][8:], 30)
	c.FlushSpace(0, pgdA, 2*4096, 3*4096)
	c.FlushSpace(0, 0x123000, 0, 1<<20) // of page tables that the engine has nothing of
	if rax := in(pgdA, 0, 0); rax != 30 {
		t.Errorf("rax %d from A's moved data, want 30", rax)
	}

	// B stores into its page 2, which A then runs code from as its page 3:
	// the entry that B got to store through before goes, and B's next
	// store is the engine's to see. B stores eax with code of its own that
	// does not change, so that nothing else has the engine look at A's
	// code again.
	shared := m.pages[pgdB][2]
	copy(shared, []byte{0xb8, 7, 0, 0, 0, 0xf4})           // mov eax, 7; hlt
	copy(m.pages[pgdB][1], []byte{0x89, 0x47, 0xf8, 0xf4}) // mov [rdi-8], eax; hlt
	c.FlushSpace(0, pgdB, 4096, 2*4096)                    // B's code is new
	in(pgdB, 4096, 0x7b8)
	m.pages[pgdA][3], m.access[pgdA][3] = shared, 5
	if rax := in(pgdA, 3*4096, 0); rax != 7 {
		t.Fatalf("rax %d from B's page, want 7", rax)
	}
	in(pgdB, 4096, 0x8b8)
	if rax := in(pgdA, 3*4096, 0); rax != 8 {
		t.Errorf("rax %d from what B stored, want 8", rax)
	}

	// A flush of everything forgets every address space.
	c.Flush(0, 0)
	for _, pgd := range []uint64{pgdB, pgdA} {
		finds := e.stats.Finds
		in(pgd, 0, 0)
		if e.stats.Finds == finds {
			t.Errorf("%#x ran code that it knew from before a flush of everything", pgd)
		}
	}
}
