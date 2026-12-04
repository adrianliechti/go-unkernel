package mmu

// A Mirror keeps ram, a copy of memory that lives elsewhere, up to date a
// page at a time. In a browser the guest's memory is the kernel's
// WebAssembly instance's, which Go code there cannot address: its own
// memory has ram, which Fetch fills from the kernel's a page at a time.
//
// Begin forgets every page, for memory that the kernel may have changed
// anywhere; a page is fetched the first time anything touches it after
// that. Written lists the pages that have been written since Begin, for the
// owner to copy back.
type Mirror struct {
	Fetch   func(page uint64)
	valid   []uint64 // a bit per page: ram has it
	dirty   []uint64 // a bit per page: written since Begin
	fetched []uint64
	Written []uint64
}

// NewMirror makes a mirror of pages pages that fetch fills.
func NewMirror(pages uint64, fetch func(page uint64)) *Mirror {
	words := (pages + 63) / 64
	return &Mirror{Fetch: fetch, valid: make([]uint64, words), dirty: make([]uint64, words)}
}

// Begin forgets the pages that ram has: the memory may have changed.
func (m *Mirror) Begin() {
	for _, p := range m.fetched {
		m.valid[p/64] = 0
	}
	for _, p := range m.Written {
		m.dirty[p/64] = 0
	}
	m.fetched, m.Written = m.fetched[:0], m.Written[:0]
}

func (m *Mirror) touch(page uint64, write bool) {
	w, bit := page/64, uint64(1)<<(page%64)
	if m.valid[w]&bit == 0 {
		if m.valid[w] == 0 {
			m.fetched = append(m.fetched, page)
		}
		m.valid[w] |= bit
		m.Fetch(page)
	}
	if write && m.dirty[w]&bit == 0 {
		m.dirty[w] |= bit
		m.Written = append(m.Written, page)
	}
}

// Touch makes the n bytes of ram at off current, and with write marks
// their pages written.
func (m *Mirror) Touch(off, n uint64, write bool) {
	for p := off >> 12; p <= (off+max(n, 1)-1)>>12; p++ {
		m.touch(p, write)
	}
}
