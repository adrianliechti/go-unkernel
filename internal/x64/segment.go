package x64

// Loading a segment register: MOV and POP to ES, SS, DS, FS and GS, and the
// far transfers and returns that load CS. Only the descriptors a Linux user
// process can name exist: the flat ones of the GDT and the three TLS
// entries of set_thread_area. There is no LDT.

// The segment registers, in the order of their encoding and of the ABI.
const (
	segES = iota
	segCS
	segSS
	segDS
	segFS
	segGS
)

// The exceptions a load raises: the vector goes in bits 39:32 of the
// result, the error code (the selector without its RPL) below.
const (
	vectorNP = 11 // segment not present
	vectorSS = 12 // stack segment fault
	vectorGP = 13 // general protection
)

// The access rights of a descriptor, as LAR reads them: bits 8 to 23 of its
// upper word. The flat descriptors keep bits 19:16 of their limit there.
const (
	rightsAccessed = 1 << 8
	rightsWritable = 1 << 9 // readable, for code
	rightsCode     = 1 << 11
	rightsUser     = 1 << 12 // a code or data segment, not a system one
	rightsDPL3     = 3 << 13
	rightsPresent  = 1 << 15
	rightsLimit    = 15 << 16
	rightsAVL      = 1 << 20
	rightsLong     = 1 << 21
	rightsBig      = 1 << 22 // D/B: 32-bit
	rightsPages    = 1 << 23 // G: the limit counts 4 KiB pages
)

// The user entries of Linux's x86-64 GDT.
const (
	gdtUser32CS = 4
	gdtUserDS   = 5
	gdtUserCS   = 6
	gdtTLS      = 12 // to 14
)

// The flags of a TLS entry, as the kernel keeps them: the bits of struct
// user_desc after base_addr and limit, and whether the entry is set.
const (
	tlsSeg32      = 1 << 0
	tlsContents   = 3 << 1 // data, data growing down, code, conforming code
	tlsReadExec   = 1 << 3 // read_exec_only
	tlsPages      = 1 << 4 // limit_in_pages
	tlsNotPresent = 1 << 5
	tlsUseable    = 1 << 6
	tlsInstalled  = 1 << 31
)

// A descriptor is what a load copies to a segment register's hidden part.
type descriptor struct {
	base, limit, rights uint32
}

// LoadSegment loads segment register seg of the frame at frame with
// selector, for the kernel: it returns 0 or the exception, as loadSegment.
func (c *CPU) LoadSegment(frame uint64, seg, selector uint32) uint64 {
	return loadSegment(c.frame(frame), seg, uint16(selector))
}

// loadSegment loads segment register seg with sel. It returns 0, or the
// exception that the load raises instead, in bits 39:32 its vector and
// below its error code.
func loadSegment(r *registers, seg uint32, sel uint16) uint64 {
	if seg > segGS {
		return raise(vectorGP, 0)
	}
	var d descriptor
	if sel&^3 != 0 {
		var ok bool
		if d, ok = lookup(r, sel); !ok {
			return raise(vectorGP, sel)
		}
		if v := check(seg, sel, d.rights); v != 0 {
			return raise(v, sel)
		}
	} else if seg == segCS || seg == segSS {
		return raise(vectorGP, 0) // the null selector, which the others take
	}
	switch seg {
	case segES:
		r.es = sel
	case segCS:
		r.cs = sel
		r.compat = 0
		if d.rights&rightsLong == 0 {
			r.compat = 1
		}
	case segSS:
		r.ss = sel
	case segDS:
		r.ds = sel
	case segFS:
		r.fs, r.fsBase = sel, uint64(d.base)
	case segGS:
		r.gs, r.gsBase = sel, uint64(d.base)
	}
	if seg < uint32(len(r.segBase)) {
		r.segBase[seg] = d.base
	}
	r.segLimit[seg], r.segAttr[seg] = d.limit, d.rights
	return 0
}

// raise is the result of a load that raises exception vector, with the
// error code of selector sel.
func raise(vector uint64, sel uint16) uint64 {
	return vector<<32 | uint64(sel&^3)
}

// lookup finds the descriptor that sel, not a null selector, names.
func lookup(r *registers, sel uint16) (descriptor, bool) {
	const flat = rightsPages | rightsBig | rightsLimit | rightsPresent | rightsDPL3 | rightsUser | rightsAccessed
	if sel&4 != 0 {
		return descriptor{}, false // the LDT, which no process has
	}
	switch index := sel >> 3; index {
	case gdtUser32CS:
		return descriptor{0, 0xffffffff, flat | rightsCode | rightsWritable}, true
	case gdtUserDS:
		return descriptor{0, 0xffffffff, flat | rightsWritable}, true
	case gdtUserCS:
		return descriptor{0, 0xffffffff, flat&^rightsBig | rightsLong | rightsCode | rightsWritable}, true
	case gdtTLS, gdtTLS + 1, gdtTLS + 2:
		k := index - gdtTLS
		return tlsDescriptor(r.tlsBase[k], r.tlsLimit[k], r.tlsFlags[k])
	}
	return descriptor{}, false
}

// tlsDescriptor is the descriptor that set_thread_area writes from a
// struct user_desc, as Linux's fill_ldt does: accessed, of user privilege
// and never 64-bit.
func tlsDescriptor(base, limit, flags uint32) (descriptor, bool) {
	if flags&tlsInstalled == 0 {
		return descriptor{}, false
	}
	rights := uint32(rightsUser | rightsDPL3 | rightsAccessed)
	rights |= flags & tlsContents << 9 // to bits 3:2 of the type: code, and conforming or growing down
	if flags&tlsReadExec == 0 {
		rights |= rightsWritable
	}
	if flags&tlsNotPresent == 0 {
		rights |= rightsPresent
	}
	if flags&tlsUseable != 0 {
		rights |= rightsAVL
	}
	if flags&tlsSeg32 != 0 {
		rights |= rightsBig
	}
	limit &= 0xfffff
	if flags&tlsPages != 0 {
		rights |= rightsPages
		limit = limit<<12 | 0xfff
	}
	return descriptor{base, limit, rights}, true
}

// check is the vector of the exception that loading a descriptor with
// rights into seg, with selector sel, raises, or 0. CS takes code, SS data
// it can write, and the others data or code it can read; CS and SS need an
// RPL of 3. The type is checked before presence.
func check(seg uint32, sel uint16, rights uint32) uint64 {
	code, writable := rights&rightsCode != 0, rights&rightsWritable != 0
	rpl3 := sel&3 == 3
	switch {
	case seg == segCS && (!code || !rpl3),
		seg == segSS && (code || !writable || !rpl3),
		seg != segCS && code && !writable:
		return vectorGP
	case rights&rightsPresent != 0:
		return 0
	case seg == segSS:
		return vectorSS
	}
	return vectorNP
}
