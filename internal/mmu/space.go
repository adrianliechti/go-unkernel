package mmu

// Accesses to a page, as struct kw_event has them.
const (
	Read  = 0
	Write = 1
	Exec  = 2
)

// A Space is the user memory of the guest: the pages that the page tables
// allow an access to, which it remembers until Flush. The interpreters of
// both guest architectures read and write through one, and who has to know
// of the pages that are written (a translator with code from one, a JIT)
// hears of them (OnStore).
type Space struct {
	Tables
	tlb    [256]line
	stored []func(ppn uint64, page []byte)
	alone  func(f func())
}

// A line is a guest page that the page tables allow some accesses to.
type line struct{ vpn, ppn, perms uint64 }

// NewSpace makes the user memory of the guest whose memory is ram.
func NewSpace(ram []byte) *Space { return &Space{Tables: Tables{RAM: ram}} }

// SetAddressSpace selects the page tables at pgd, in the physical memory
// that starts at base.
func (s *Space) SetAddressSpace(base, pgd uint64) {
	if s.PhysBase != base || s.PGD != pgd {
		clear(s.tlb[:])
		s.PhysBase, s.PGD = base, pgd
	}
}

// Flush forgets what the page tables allowed.
func (s *Space) Flush() { clear(s.tlb[:]) }

// OnStore has f called with each page that UserPage gives for a write,
// after those it was given before.
func (s *Space) OnStore(f func(ppn uint64, page []byte)) { s.stored = append(s.stored, f) }

// perms are the bits of a page table entry that an access needs.
var perms = [3]uint64{
	Read:  V | U | A | R,
	Write: V | U | A | R | W | D,
	Exec:  V | U | A | X,
}

// UserPage returns the page of va for a read, a write or a fetch, or nil if
// the page tables do not allow it.
func (s *Space) UserPage(va uint64, access uint32) []byte {
	page, ppn := s.userPage(va, access)
	if page != nil && access == Write {
		for _, f := range s.stored {
			f(ppn, page)
		}
	}
	return page
}

// StorePage is UserPage for a write that is not made yet: it is for a
// translator that gives its code an entry to store into the page through,
// later and as often as it likes. Whoever hears of stores (OnStore) does
// not hear of these: the translator sees to it that they need not.
func (s *Space) StorePage(va uint64) []byte {
	page, _ := s.userPage(va, Write)
	return page
}

func (s *Space) userPage(va uint64, access uint32) ([]byte, uint64) {
	need := perms[access]
	vpn := va >> 12
	line := &s.tlb[vpn%uint64(len(s.tlb))]
	if line.vpn != vpn || line.perms&need != need {
		ppn, ok := s.Walk(va, need)
		if !ok {
			return nil, 0
		}
		if line.vpn != vpn || line.ppn != ppn {
			*line = struct{ vpn, ppn, perms uint64 }{vpn: vpn, ppn: ppn}
		}
		line.perms |= need
	}
	if m := s.Mirror; m != nil && access == Write {
		m.touch(s.PhysBase>>12+line.ppn, true)
	}
	return s.PageBytes(line.ppn), line.ppn
}
