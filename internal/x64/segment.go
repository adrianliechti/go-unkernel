// SPDX-License-Identifier: GPL-2.0-or-later
// Linux user segment descriptors adapted from unkernel, Copyright (C) 2026 Jeremy Su.
package x64

func (c *CPU) LoadSegment(frame, seg, selector uint32) uint64 {
	return loadSegment(c.frame(frame), seg, uint16(selector))
}

func loadSegment(r *registers, seg uint32, sel uint16) uint64 {
	const gp = uint64(13) << 32
	if seg >= 6 {
		return gp
	}
	code := uint64(sel & 0xfffc)
	var base, limit, rights uint32
	if sel&^3 == 0 {
		if seg == 1 || seg == 2 {
			return gp
		}
	} else {
		if sel&4 != 0 {
			return gp | code
		}
		limit = 0xffffffff
		switch index := sel >> 3; index {
		case 4:
			rights = 0x00cffb00
		case 5:
			rights = 0x00cff300
		case 6:
			rights = 0x00affb00
		case 12, 13, 14:
			slot := index - 12
			f := r.tlsFlags[slot]
			if f>>31 == 0 {
				return gp | code
			}
			kind := ((f>>1)&3)<<2 | (^f>>2)&2 | 1
			rights = kind<<8 | 0x7000 | (^f&0x20)<<10 | (f&0x40)<<14 | (f&1)<<22 | (f&0x10)<<19
			base, limit = r.tlsBase[slot], r.tlsLimit[slot]&0xfffff
			if f&0x10 != 0 {
				limit = limit<<12 | 0xfff
			}
		default:
			return gp | code
		}
		executable, writable := rights&0x800 != 0, rights&0x200 != 0
		if seg == 1 && (!executable || sel&3 != 3) || seg == 2 && (sel&3 != 3 || executable || !writable) || seg != 1 && executable && !writable {
			return gp | code
		}
		if rights&0x8000 == 0 {
			if seg == 2 {
				return 12<<32 | code
			}
			return 11<<32 | code
		}
	}
	switch seg {
	case 0:
		r.es = sel
	case 1:
		r.cs = sel
		r.compat = uint32(flag(rights&0x200000 == 0, 1))
	case 2:
		r.ss = sel
	case 3:
		r.ds = sel
	case 4:
		r.fs = sel
		r.fsBase = uint64(base)
	case 5:
		r.gs = sel
		r.gsBase = uint64(base)
	}
	if seg < 4 {
		r.segBase[seg] = base
	}
	r.segLimit[seg], r.segAttr[seg] = limit, rights
	return 0
}
