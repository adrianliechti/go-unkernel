package a64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
)

// AES and the AdvSIMD loads and stores of structures of one element, for
// the translator to WebAssembly. Go's maps hash with AESE and AESMC, and
// load what they hash with LD1.

// aes translates AESE, AESD, AESMC and AESIMC (exec_crypto.go).
func (t *wtr) aes(inst uint32) bool {
	c := &t.c
	if t.isa&isaAES == 0 || inst>>22&3 != 0 {
		return false
	}
	d, n := rd(inst), rn(inst)
	v, r := t.local(w.V128), t.local(w.V128)
	vreg := func(k uint32) { c.LocalGet(lRegs); c.V128Load(0, vOff(k)) }
	switch op := inst >> 12 & 31; op {
	case 4, 5: // AESE, AESD: AddRoundKey, (Inv)ShiftRows, (Inv)SubBytes
		vreg(d)
		vreg(n)
		c.SIMD(w.V128Xor)
		c.LocalTee(v)
		c.LocalGet(v)
		var lanes [16]byte
		for col := range 4 {
			for row := range 4 {
				if op == 4 {
					lanes[4*col+row] = byte(4*((col+row)%4) + row)
				} else {
					lanes[4*col+row] = byte(4*((col-row+4)%4) + row)
				}
			}
		}
		c.Shuffle(lanes)
		c.LocalTee(v)
		c.LocalSet(r)
		box := uint32(wasmjit.DataAt)
		if op == 5 {
			box += 256
		}
		for k := range byte(16) {
			c.LocalGet(r)
			c.LocalGet(v)
			c.SIMDLane(w.I8x16Extract, k)
			c.Mem(w.I32Load8U, 1, 0, box)
			c.SIMDLane(w.I8x16Replace, k)
			c.LocalSet(r)
		}
	case 6, 7: // AESMC, AESIMC
		coef := [4]byte{2, 3, 1, 1}
		if op == 7 {
			coef = [4]byte{14, 11, 13, 9}
		}
		vreg(n)
		c.LocalSet(v)
		t.mixColumns(v, r, coef)
	default:
		return false
	}
	c.LocalGet(lRegs)
	c.LocalGet(r)
	c.V128Store(0, vOff(d))
	return true
}

// mixColumns leaves in r what mixColumns makes of v with coefficients coef:
// each byte of a column is the sum of coef[j] times the byte j rows below
// it, which is coef[j] times v with its columns' bytes rotated by j.
func (t *wtr) mixColumns(v, r uint32, coef [4]byte) {
	c := &t.c
	// v times 2, 4 and 8 in GF(2^8).
	var x [4]uint32 // x[k] is v times 2^k
	x[0] = v
	var poly, zero [16]byte
	for k := range poly {
		poly[k] = 0x1b
	}
	for k := 1; k < 4; k++ {
		x[k] = t.local(w.V128)
		c.LocalGet(x[k-1])
		c.I32Const(1)
		c.SIMD(w.I8x16Shl)
		c.LocalGet(x[k-1])
		c.V128Const(zero)
		c.SIMD(w.I8x16LtS)
		c.V128Const(poly)
		c.SIMD(w.V128And)
		c.SIMD(w.V128Xor)
		c.LocalSet(x[k])
	}
	c.V128Const(zero)
	c.LocalSet(r)
	for j, m := range coef {
		// m times v, then rotated by j.
		first := true
		for k := range 4 {
			if m>>k&1 == 0 {
				continue
			}
			c.LocalGet(x[k])
			if !first {
				c.SIMD(w.V128Xor)
			}
			first = false
		}
		if j != 0 {
			tmp := t.local(w.V128)
			c.LocalTee(tmp)
			c.LocalGet(tmp)
			var lanes [16]byte
			for col := range 4 {
				for row := range 4 {
					lanes[4*col+row] = byte(4*col + (row+j)%4)
				}
			}
			c.Shuffle(lanes)
		}
		c.LocalGet(r)
		c.SIMD(w.V128Xor)
		c.LocalSet(r)
	}
}

// structures translates LD1 and ST1 of one to four registers, whose
// elements are not interleaved (exec_mem.go's structures).
func (t *wtr) structures(inst uint32) bool {
	c := &t.c
	q, load := inst>>30&1, inst>>22&1 != 0
	rpt := map[uint32]int{7: 1, 10: 2, 6: 3, 2: 4}[inst>>12&15]
	if rpt == 0 {
		return false
	}
	regBytes := 8 << q
	total := rpt * regBytes
	return t.structAccess(inst, total, load, func(h uint32) {
		for r := range rpt {
			v := vOff((rd(inst) + uint32(r)) % 32)
			at := uint32(r * regBytes)
			for half := uint32(0); half < uint32(regBytes); half += 8 {
				if load {
					c.LocalGet(lRegs)
					c.LocalGet(h)
					c.Mem(w.I64Load, 0, 0, at+half)
					c.Mem(w.I64Store, 0, 3, v+half)
				} else {
					c.LocalGet(h)
					c.LocalGet(lRegs)
					c.Mem(w.I64Load, 0, 3, v+half)
					c.Mem(w.I64Store, 0, 0, at+half)
				}
			}
			if load && q == 0 {
				c.LocalGet(lRegs)
				c.I64Const(0)
				c.Mem(w.I64Store, 0, 3, v+8)
			}
		}
	})
}

// structure translates LD1 and ST1 of one element, and LD1R (exec_mem.go's
// structure), of one register.
func (t *wtr) structure(inst uint32) bool {
	c := &t.c
	q, load, size, sbit := inst>>30&1, inst>>22&1 != 0, inst>>10&3, inst>>12&1
	if inst>>13&1 != 0 || inst>>21&1 != 0 {
		return false // more than one register
	}
	scale := inst >> 14 & 3
	var index uint32
	replicate := false
	switch scale {
	case 0:
		index = q<<3 | sbit<<2 | size
	case 1:
		if size&1 != 0 {
			return false
		}
		index = q<<2 | sbit<<1 | size>>1
	case 2:
		switch {
		case size&2 != 0:
			return false
		case size == 0:
			index = q<<1 | sbit
		case sbit == 0:
			scale, index = 3, q
		default:
			return false
		}
	case 3:
		if !load || sbit != 0 {
			return false
		}
		scale, replicate = size, true
	}
	ebytes := 1 << scale
	v := vOff(rd(inst))
	return t.structAccess(inst, ebytes, load, func(h uint32) {
		switch {
		case replicate:
			c.LocalGet(h)
			c.Mem(loadOp(ebytes, extZero), 0, 0, 0)
			t.splat(scale)
			c.LocalSet(t.t0)
			t.putV(rd(inst), q, func() { c.LocalGet(t.t0) }, func() { c.LocalGet(t.t0) })
		case load:
			c.LocalGet(lRegs)
			c.LocalGet(h)
			c.Mem(loadOp(ebytes, extZero), 0, 0, 0)
			c.Mem(storeOp(ebytes), 0, 0, v+index*uint32(ebytes))
		default:
			c.LocalGet(h)
			c.LocalGet(lRegs)
			c.Mem(loadOp(ebytes, extZero), 0, 0, v+index*uint32(ebytes))
			c.Mem(storeOp(ebytes), 0, 0, 0)
		}
	})
}

// structAccess looks up the total bytes at the base register of a load or
// store of structures, has move move them with their address in a local,
// and adds to the base after, if the instruction says.
func (t *wtr) structAccess(inst uint32, total int, load bool, move func(h uint32)) bool {
	c := &t.c
	post := inst>>23&1 != 0
	if !post && inst>>16&31 != 0 {
		return false
	}
	n := rn(inst)
	t.gsp(n)
	c.LocalTee(t.base)
	c.LocalSet(t.va)
	t.host(total, !load)
	c.LocalSet(t.h)
	move(t.h)
	if post {
		c.LocalGet(t.base)
		if m := rm(inst); m != 31 {
			t.gx(m)
		} else {
			c.I64Const(int64(total))
		}
		c.Op(w.I64Add)
		t.ssp(n)
	}
	return true
}

// words loads the four 32-bit words of Vk into i32 scratch locals.
func (t *wtr) words(k uint32) (l [4]uint32) {
	c := &t.c
	for j := range l {
		l[j] = t.itmp()
		c.LocalGet(lRegs)
		c.Mem(w.I32Load, 0, 2, vOff(k)+4*uint32(j))
		c.LocalSet(l[j])
	}
	return l
}

// sha translates the SHA1 and SHA256 instructions of three registers
// (sha3Reg) and of two (sha2Reg), with the words of the registers in i32
// locals: each word a round makes is a new local, and the rotation of the
// state from round to round only renames them.
func (t *wtr) sha(inst uint32) bool {
	c := &t.c
	three := inst&0xff208c00 == 0x5e000000
	op := inst >> 12 & 31
	if three {
		op &= 7
	}
	sha1 := op <= 3 && three || op <= 1 && !three
	switch {
	case inst>>22&3 != 0, three && op == 7, !three && op > 2:
		return false
	case sha1 && t.isa&isaSHA1 == 0, !sha1 && t.isa&isaSHA2 == 0:
		return false
	}
	t.iln = 0
	d := rd(inst)
	x, y := t.words(d), t.words(rn(inst))
	var m [4]uint32
	if three {
		m = t.words(rm(inst))
	}
	get := c.LocalGet
	op2 := func(op byte) { c.Op(op) }
	rot := func(l uint32, n int32, right bool) {
		get(l)
		c.I32Const(n)
		if right {
			op2(w.I32Rotr)
		} else {
			op2(w.I32Rotl)
		}
	}
	// sigma is l rotated right by a, by b, and rotated (or shifted) by k,
	// exclusive-ored.
	sigma := func(l uint32, a, b, k int32, shift bool) {
		rot(l, a, true)
		rot(l, b, true)
		op2(w.I32Xor)
		if shift {
			get(l)
			c.I32Const(k)
			op2(w.I32ShrU)
		} else {
			rot(l, k, true)
		}
		op2(w.I32Xor)
	}
	choose := func(a, b, d uint32) {
		get(b)
		get(d)
		op2(w.I32Xor)
		get(a)
		op2(w.I32And)
		get(d)
		op2(w.I32Xor)
	}
	majority := func(a, b, d uint32) {
		get(a)
		get(b)
		op2(w.I32And)
		get(a)
		get(b)
		op2(w.I32Or)
		get(d)
		op2(w.I32And)
		op2(w.I32Or)
	}
	parity := func(a, b, d uint32) { get(a); get(b); op2(w.I32Xor); get(d); op2(w.I32Xor) }
	set := func() uint32 { l := t.itmp(); c.LocalSet(l); return l }
	switch {
	case three && op <= 2: // SHA1C, SHA1P, SHA1M
		f := [3]func(a, b, d uint32){choose, parity, majority}[op]
		e := y[0]
		for k := range 4 {
			get(e)
			rot(x[0], 5, false)
			op2(w.I32Add)
			f(x[1], x[2], x[3])
			op2(w.I32Add)
			get(m[k])
			op2(w.I32Add)
			ne := set()
			rot(x[1], 30, false)
			x1 := set()
			x, e = [4]uint32{ne, x[0], x1, x[2]}, x[3]
		}
	case three && op == 3: // SHA1SU0
		src := [4][3]uint32{{x[2], x[0], m[0]}, {x[3], x[1], m[1]}, {y[0], x[2], m[2]}, {y[1], x[3], m[3]}}
		for k, s := range src {
			parity(s[0], s[1], s[2])
			x[k] = set()
		}
	case three && op <= 5: // SHA256H, SHA256H2
		if op == 5 {
			x, y = y, x
		}
		for k := range 4 {
			get(y[3])
			sigma(y[0], 6, 11, 25, false)
			op2(w.I32Add)
			choose(y[0], y[1], y[2])
			op2(w.I32Add)
			get(m[k])
			op2(w.I32Add)
			tt := set()
			get(x[3])
			get(tt)
			op2(w.I32Add)
			x3 := set()
			get(tt)
			sigma(x[0], 2, 13, 22, false)
			op2(w.I32Add)
			majority(x[0], x[1], x[2])
			op2(w.I32Add)
			y3 := set()
			x, y = [4]uint32{y3, x[0], x[1], x[2]}, [4]uint32{x3, y[0], y[1], y[2]}
		}
		if op == 5 {
			x = y
		}
	case three: // SHA256SU1
		t0 := [4]uint32{y[1], y[2], y[3], m[0]}
		var r [4]uint32
		for k := range 4 {
			e := m[k%2+2]
			if k >= 2 {
				e = r[k-2]
			}
			sigma(e, 17, 19, 10, true)
			get(x[k])
			op2(w.I32Add)
			get(t0[k])
			op2(w.I32Add)
			r[k] = set()
		}
		x = r
	case op == 0: // SHA1H
		rot(y[0], 30, false)
		x[0] = set()
		c.I32Const(0)
		x[1] = set()
		x[2], x[3] = x[1], x[1]
	case op == 1: // SHA1SU1
		tt := [4]uint32{}
		for k := range 3 {
			get(x[k])
			get(y[k+1])
			op2(w.I32Xor)
			tt[k] = set()
		}
		tt[3] = x[3]
		for k := range 4 {
			rot(tt[k], 1, false)
			if k == 3 {
				rot(tt[0], 2, false)
				op2(w.I32Xor)
			}
			x[k] = set()
		}
	default: // SHA256SU0
		tt := [4]uint32{x[1], x[2], x[3], y[0]}
		var r [4]uint32
		for k := range 4 {
			get(x[k])
			sigma(tt[k], 7, 18, 3, true)
			op2(w.I32Add)
			r[k] = set()
		}
		x = r
	}
	for j, l := range x {
		c.LocalGet(lRegs)
		c.LocalGet(l)
		c.Mem(w.I32Store, 0, 2, vOff(d)+4*uint32(j))
	}
	return true
}
