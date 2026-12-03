package a64

import "encoding/binary"

// Both guest execution paths walk the same Linux-owned four-level tables.
type pageTables struct {
	ram           []byte
	physBase, pgd uint64
	mirror        *Mirror // nil where ram is the guest's memory itself
}

func (e *pageTables) u64(addr uint64) uint64 {
	if e.mirror != nil {
		e.mirror.touch(addr>>12, false)
	}
	return binary.LittleEndian.Uint64(e.ram[addr:])
}

const (
	pteV = 1 << iota
	pteR
	pteW
	pteX
	pteU
	pteG
	pteA
	pteD
)

// walk translates a guest address for an access that the page tables allow
// as they are. Whatever it refuses, the reference decides.
func (e *pageTables) walk(va uint64, need uint64) (ppn uint64, ok bool) {
	ppn, how := e.walkHow(va, need)
	return ppn, how == walkOK
}

// How a walk ended.
const (
	walkOK    = iota
	walkFault // no page, or one that does not allow the access: a page fault, plainly
	walkOdd   // anything else, which the reference judges
)

// walkHow is walk, and says of an address that it does not translate
// whether that is the page fault that the kernel expects to mend: an entry
// that is not valid, or a page without what the access needs.
func (e *pageTables) walkHow(va uint64, need uint64) (ppn uint64, how int) {
	if va>>48 != 0 || len(e.ram) < 4096 {
		return 0, walkOdd
	}
	table := e.pgd
	for level := 3; ; level-- {
		at := e.physBase + table + (va>>(12+9*uint(level))&511)*8
		if at < e.physBase || at > uint64(len(e.ram))-8 {
			return 0, walkOdd
		}
		pte := e.u64(at)
		if pte&pteV == 0 {
			return 0, walkFault
		}
		ppn = pte >> 10 & (1<<44 - 1)
		if level == 0 {
			switch {
			case e.physBase > uint64(len(e.ram))-4096 || ppn<<12 > uint64(len(e.ram))-4096-e.physBase:
				return 0, walkOdd
			case pte&need != need || pte&(pteR|pteW) == pteW:
				return 0, walkFault
			}
			return ppn, walkOK
		}
		if pte&(pteR|pteW|pteX) != 0 {
			return 0, walkOdd
		}
		table = ppn << 12
	}
}

func (e *pageTables) pageBytes(ppn uint64) []byte {
	if e.mirror != nil {
		e.mirror.touch(e.physBase>>12+ppn, false)
	}
	return e.ram[e.physBase+ppn<<12:][:1<<12]
}
