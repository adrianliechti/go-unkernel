// SPDX-License-Identifier: GPL-2.0-or-later
// AArch64 semantics adapted from unkernel, Copyright (C) 2026 Pooya Parsa.
//go:build amd64 || arm64

package a64

func readLane(data []byte) uint64 {
	switch len(data) {
	case 1:
		return uint64(data[0])
	case 2:
		return uint64(le.Uint16(data))
	case 4:
		return uint64(le.Uint32(data))
	default:
		return le.Uint64(data)
	}
}
func writeLane(data []byte, v uint64) {
	switch len(data) {
	case 1:
		data[0] = byte(v)
	case 2:
		le.PutUint16(data, uint16(v))
	case 4:
		le.PutUint32(data, uint32(v))
	default:
		le.PutUint64(data, v)
	}
}

func (s *Interpreter) memory(i uint32) bool {
	switch {
	case i&0xbf000000 == 0x0c000000 || i&0xbf000000 == 0x0d000000:
		return s.structures(i)
	case isLDAPR(i):
		return s.ldapr(i)
	case i&0x3f000000 == 0x08000000 || i&0x3f200c00 == 0x38200000:
		return s.atomic(i)
	}
	// Unprivileged forms have ordinary user permissions at EL0.
	word := i
	if i&0x3b200c00 == 0x38000800 && i>>26&1 == 0 {
		word &^= 1 << 11
	}
	m, ok := decodeMem(word)
	if !ok {
		return s.memoryV86(i)
	}
	if m.prefetch {
		return true
	}
	base := s.base(uint32(m.base))
	addr := base + uint64(m.disp)
	switch {
	case m.kind == mLiteral:
		addr = s.r.pc + uint64(m.lit)
	case m.regoff:
		idx := s.x(uint32(m.rm))
		switch m.option {
		case 2:
			idx = uint64(uint32(idx))
		case 6:
			idx = uint64(int64(int32(idx)))
		}
		addr = base + idx<<m.shift
	}
	var buf [32]byte
	if !m.store && !s.transfer(addr, buf[:m.total], false) {
		return true
	}
	targets := [...]uint8{m.rt, m.rt2}
	for j, r := range targets[:m.total/m.elem] {
		b := buf[j*int(m.elem):][:m.elem]
		if m.vec {
			v := &s.r.v[r]
			if m.store {
				copy(b, v[:])
			} else {
				clear(v[:])
				copy(v[:], b)
			}
		} else if m.store {
			writeLane(b, s.x(uint32(r)))
		} else {
			v := readLane(b)
			if m.kind == mPair && i>>30 == 1 || m.kind == mLiteral && i>>30 == 2 || m.kind == mSingle && i>>23&1 != 0 {
				v = uint64(signed(v, uint32(m.elem)*8))
				if m.kind == mSingle && i>>22&1 != 0 {
					v = uint64(uint32(v))
				}
			}
			s.put(uint32(r), v)
		}
	}
	if m.store && !s.transfer(addr, buf[:m.total], true) {
		return true
	}
	if m.wback {
		s.putBase(uint32(m.base), base+uint64(m.wdisp))
	}
	return true
}

func (s *Interpreter) structures(i uint32) bool {
	q := int(i >> 30 & 1)
	post := i>>23&1 != 0
	load := i>>22&1 != 0
	rm, rn, rt := i>>16&31, i>>5&31, int(i&31)
	if !post && rm != 0 {
		return false
	}
	size := int(i >> 10 & 3)
	scale := 1 << size
	width := 8 << q
	repeat, fields, lanes, first := 1, 1, width/scale, 0
	single := i>>24&1 != 0
	replicate := false
	if single {
		fields = 1 + int(i>>21&1) + 2*int(i>>13&1)
		op := i >> 14 & 3
		sb := int(i >> 12 & 1)
		switch op {
		case 0:
			scale, first = 1, q*8+sb*4+size
		case 1:
			if size&1 != 0 {
				return false
			}
			scale, first = 2, q*4+sb*2+size/2
		case 2:
			if size == 0 {
				scale, first = 4, q*2+sb
			} else if size == 1 && sb == 0 {
				scale, first = 8, q
			} else {
				return false
			}
		case 3:
			if !load || sb != 0 {
				return false
			}
			replicate = true
		}
		lanes = 1
	} else {
		if i>>21&1 != 0 {
			return false
		}
		switch i >> 12 & 15 {
		case 0:
			fields = 4
		case 2:
			repeat = 4
		case 4:
			fields = 3
		case 6:
			repeat = 3
		case 7:
		case 8:
			fields = 2
		case 10:
			repeat = 2
		default:
			return false
		}
		if scale == 8 && q == 0 && fields > 1 {
			return false
		}
	}
	var buf [64]byte
	n := repeat * fields * lanes * scale
	base := s.base(rn)
	inc := uint64(n)
	if rm != 31 {
		inc = s.x(rm)
	}
	if load && !s.transfer(base, buf[:n], false) {
		return true
	}
	off := 0
	for r := range repeat {
		for lane := range lanes {
			for f := range fields {
				v := &s.r.v[(rt+r*fields+f)&31]
				data := buf[off:][:scale]
				off += scale
				at := (first + lane) * scale
				if load {
					copy(v[at:], data)
					if replicate {
						for k := scale; k < width; k += scale {
							copy(v[k:], data)
						}
					}
					if (!single || replicate) && q == 0 {
						clear(v[8:])
					}
				} else {
					copy(data, v[at:])
				}
			}
		}
	}
	if !load && !s.transfer(base, buf[:n], true) {
		return true
	}
	if post {
		s.putBase(rn, base+inc)
	}
	return true
}

func (s *Interpreter) atomic(i uint32) bool {
	rt, rn, rt2, rs := i&31, i>>5&31, i>>10&31, i>>16&31
	size := 1 << (i >> 30)
	ordered, load, pair := i>>23&1 != 0, i>>22&1 != 0, i>>21&1 != 0
	op := -1
	cas := false
	normal := i&0x3f000000 == 0x08000000
	if normal {
		cas = pair && (ordered || size < 4)
		switch {
		case cas:
			if s.isa&32 == 0 || rt2 != 31 {
				return false
			}
			pair = !ordered
			if pair {
				if (rs|rt)&1 != 0 {
					return false
				}
				size *= 4
				rt2 = rt + 1
			}
		case ordered:
			if i>>15&1 == 0 || rs != 31 || rt2 != 31 {
				return false
			}
		default:
			if !pair && rt2 != 31 || load && rs != 31 {
				return false
			}
		}
	} else {
		op = int(i >> 12 & 15)
		if s.isa&32 == 0 || op > 8 {
			return false
		}
		pair = false
	}
	n := size
	if pair {
		n *= 2
	}
	va := s.base(rn)
	if s.misaligned(va, n) {
		s.stop, s.addr = evMisaligned, va
		return true
	}
	key := exclKey(va, uint8(n))
	if n == 16 {
		key = va | 4<<60
	}
	monitor := &s.exclusive
	if s.fast != nil {
		monitor = &s.fast.st.pre[slotExcl]
	}
	storeEx := normal && !cas && !ordered && !load
	if storeEx && *monitor != key {
		s.put(rs, 1)
		*monitor = noPage
		return true
	}
	access := uint32(1)
	if normal && load && !cas {
		access = 0
	}
	page := s.page(va, access)
	if page == nil {
		return true
	}
	p := page[va&4095:][:n]
	old := readLane(p[:size])
	src := s.x(rs) & mask(uint32(size)*8)
	val := s.x(rt)
	switch {
	case cas:
		match := src == old
		var high uint64
		if pair {
			high = readLane(p[size:])
			match = match && high == s.x(rs+1)&mask(uint32(size)*8)
		}
		if match {
			writeLane(p[:size], val)
			if pair {
				writeLane(p[size:], s.x(rt2))
			}
		}
		s.put(rs, old)
		if pair {
			s.put(rs+1, high)
		}
	case op >= 0:
		switch op {
		case 0:
			val = old + src
		case 1:
			val = old &^ src
		case 2:
			val = old ^ src
		case 3:
			val = old | src
		case 4:
			val = uint64(max(signed(old, uint32(size)*8), signed(src, uint32(size)*8)))
		case 5:
			val = uint64(min(signed(old, uint32(size)*8), signed(src, uint32(size)*8)))
		case 6:
			val = max(old, src)
		case 7:
			val = min(old, src)
		case 8:
			val = src
		}
		writeLane(p, val)
		s.put(rt, old)
	case load:
		s.put(rt, old)
		if pair {
			s.put(rt2, readLane(p[size:]))
		}
		if !ordered {
			*monitor = key
		}
	default:
		writeLane(p[:size], val)
		if pair {
			writeLane(p[size:], s.x(rt2))
		}
		if storeEx {
			s.put(rs, 0)
			*monitor = noPage
		}
	}
	return true
}
