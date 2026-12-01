// SPDX-License-Identifier: GPL-2.0-or-later
// AArch64 semantics adapted from unkernel, Copyright (C) 2026 Pooya Parsa.
//go:build amd64 || arm64

package a64

import (
	"math"
	"math/bits"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/arch/arm64/arm64asm"
)

// Cache the decoded operand arrangements by instruction word. Code written
// at the same guest PC is always decoded from its current bytes.
type vectorOp struct {
	word uint32
	name string
	args [5]operand
	need uint64 // the guest features of an extension that x/arch does not decode
}
type operand struct {
	kind               byte
	reg                uint32
	size, count, index int
	imm                uint64
}

// arm64asm's decoder records table coverage in a shared slice.
var decoderMu sync.Mutex

func decodeInstruction(i uint32) (arm64asm.Inst, error) {
	var raw [4]byte
	le.PutUint32(raw[:], i)
	decoderMu.Lock()
	defer decoderMu.Unlock()
	return arm64asm.Decode(raw[:])
}

func decodeVector(i uint32) vectorOp {
	v := vectorOp{word: i}
	inst, err := decodeInstruction(i)
	if err != nil {
		return decodeExtension(i)
	}
	v.name = inst.Op.String()
	for j, arg := range inst.Args {
		if arg == nil {
			break
		}
		v.args[j] = decodeOperand(arg)
	}
	return v
}

func decodeOperand(arg arm64asm.Arg) operand {
	a := operand{count: 1}
	switch v := arg.(type) {
	case arm64asm.Reg:
		r := uint32(v)
		a.reg = r & 31
		a.kind = 'v'
		switch {
		case v <= arm64asm.WZR:
			a.kind = 'x'
			a.size = 4
		case v <= arm64asm.XZR:
			a.kind = 'x'
			a.size = 8
		case v <= arm64asm.B31:
			a.size = 1
		case v <= arm64asm.H31:
			a.size = 2
		case v <= arm64asm.S31:
			a.size = 4
		case v <= arm64asm.D31:
			a.size = 8
		default:
			a.size = 16
		}
	case arm64asm.RegisterWithArrangement, arm64asm.RegisterWithArrangementAndIndex:
		// x/arch exposes the architectural notation of an arrangement.
		// Decode it once. List operands are used only for TBL/TBX.
		label := strings.TrimPrefix(arg.String(), "{")
		reg, shape, _ := strings.Cut(label, ".")
		idx, _ := strconv.Atoi(reg[1:])
		a.reg = uint32(idx)
		a.kind = 'v'
		n := 0
		for n < len(shape) && shape[n] >= '0' && shape[n] <= '9' {
			n++
		}
		if n != 0 {
			a.count, _ = strconv.Atoi(shape[:n])
		}
		a.size = 1 << strings.IndexByte("BHSDQ", shape[n])
		if _, lane, ok := strings.Cut(shape, "["); ok {
			a.index, _ = strconv.Atoi(strings.TrimSuffix(lane, "]"))
			a.kind = 'l'
		}
	case arm64asm.Imm_fp:
		val, _ := strconv.ParseFloat(strings.TrimPrefix(arg.String(), "#"), 64)
		a.imm = math.Float64bits(val)
		a.kind = 'f'
	default:
		word := strings.TrimPrefix(arg.String(), "#")
		head, tail, _ := strings.Cut(word, ", ")
		a.imm, _ = strconv.ParseUint(head, 0, 64)
		a.kind = 'i'
		if op, shift, ok := strings.Cut(tail, " #"); ok {
			k, _ := strconv.Atoi(shift)
			a.imm <<= k
			if op == "MSL" {
				a.imm |= mask(uint32(k))
			}
		}
	}
	return a
}

func (s *Interpreter) value(a operand, j int) uint64 {
	switch a.kind {
	case 'x':
		return s.x(a.reg) & mask(uint32(a.size)*8)
	case 'i', 'f':
		return a.imm
	case 'l':
		j = a.index
	case 'v':
		j %= a.count
	default:
		return 0
	}
	pos := j * a.size
	return readLane(s.r.v[a.reg][pos:][:a.size])
}

func (s *Interpreter) vector(i uint32) bool {
	if i>>24 == 0xce || i&0xff3e0c00 == 0x4e280800 || i&0xff208c00 == 0x5e000000 || i&0xff3e0c00 == 0x5e280800 {
		return s.crypto(i)
	}
	if isRDMDot(i) {
		return s.rdmDot(i)
	}
	item := &s.decoded[(i^(i>>11)^(i>>19))%uint32(len(s.decoded))]
	if item.word != i {
		*item = decodeVector(i)
	}
	op := item.name
	if op == "" {
		return false
	}
	if item.need != 0 {
		if item.need&^s.isa != 0 {
			return false
		}
		if done, ok := s.extension(item); done {
			return ok
		}
	}
	d, n, m, a := item.args[0], item.args[1], item.args[2], item.args[3]
	var out [16]byte
	start, count := 0, d.count
	if d.kind == 'l' {
		out = s.r.v[d.reg]
		start = d.index
		count = 1
	}
	if src, ok := s.mergeSource(item); ok {
		out = s.r.v[src] // FPCR.NEP
	}
	if d.size == 0 {
		return false
	}
	if op == "TBL" || op == "TBX" {
		for j := range count {
			idx := int(s.value(m, j))
			if idx < 16*(1+int(i>>13&3)) {
				out[j] = s.r.v[(int(n.reg)+idx/16)&31][idx%16]
			} else if op == "TBX" {
				out[j] = s.r.v[d.reg][j]
			}
		}
		s.r.v[d.reg] = out
		return true
	}
	if op == "EXT" {
		var both [32]byte
		length := d.size * d.count
		off := int(a.imm)
		copy(both[:], s.r.v[n.reg][:length])
		copy(both[length:], s.r.v[m.reg][:length])
		copy(out[:length], both[off:])
		s.r.v[d.reg] = out
		return true
	}
	if op == "PMULL" || op == "PMULL2" {
		if d.size == 16 && s.isa&2 == 0 {
			return false
		}
		for j := range count {
			idx := j
			if op == "PMULL2" {
				idx += count
			}
			x, y := s.value(n, idx), s.value(m, idx)
			var lo, hi uint64
			for k := 0; k < n.size*8; k++ {
				b := uint64(0) - (y >> k & 1)
				lo ^= (x << k) & b
				hi ^= (x >> (64 - k)) & b
			}
			writeLane(out[j*d.size:][:d.size], lo)
			if d.size == 16 {
				le.PutUint64(out[8:], hi)
			}
		}
		s.r.v[d.reg] = out
		return true
	}
	// A suffix 2 selects the high half in widening and narrowing forms.
	high := strings.HasSuffix(op, "2") && !strings.HasPrefix(op, "ZIP") && !strings.HasPrefix(op, "UZP") && !strings.HasPrefix(op, "TRN") && op != "REV32"
	if high {
		op = strings.TrimSuffix(op, "2")
		if d.size < n.size {
			count /= 2
			start = count
			out = s.r.v[d.reg]
		}
	}
	fp := strings.HasPrefix(op, "F") || strings.HasSuffix(op, "CVTF")
	pairwise := op == "ADDP" || op == "SMAXP" || op == "SMINP" || op == "UMAXP" || op == "UMINP" || fp && strings.HasSuffix(op, "P") && strings.Contains(" FADDP FMAXP FMINP FMAXNMP FMINNMP ", " "+op+" ")
	reduce := strings.Contains(" ADDV UADDLV SADDLV UMAXV UMINV SMAXV SMINV FMAXV FMINV FMAXNMV FMINNMV ", " "+op+" ")
	for j := range count {
		pos := start + j
		k, l := j, j
		switch {
		case high && d.size > n.size:
			k += count
			if m.kind != 'l' && m.size != d.size {
				l += count
			}
		case high && n.size == d.size && m.size < d.size:
			l += count // SADDW2 etc.
		}
		x, y, z := s.value(n, k), s.value(m, l), s.value(a, j)
		old := s.value(d, pos)
		if pairwise {
			if m.kind == 0 {
				m = n
			} // scalar pair takes both operands from Vn
			src := n
			if k*2 >= n.count && m.kind != 0 {
				src = m
			}
			x, y = s.value(src, k*2), s.value(src, k*2+1)
		}
		var val uint64
		var ok bool
		switch {
		case reduce && fp:
			val = s.fpReduce(strings.TrimSuffix(op, "V"), d, n, 0, n.count, i)
		case reduce:
			val = s.value(n, 0)
			for lane := 1; lane < n.count; lane++ {
				b := s.value(n, lane)
				switch op {
				case "ADDV", "UADDLV":
					val += b
				case "SADDLV":
					if lane == 1 {
						val = uint64(signed(val, uint32(n.size*8)))
					}
					val += uint64(signed(b, uint32(n.size*8)))
				case "UMAXV":
					val = max(val, b)
				case "UMINV":
					val = min(val, b)
				case "SMAXV":
					val = uint64(max(signed(val, uint32(n.size*8)), signed(b, uint32(n.size*8))))
				case "SMINV":
					val = uint64(min(signed(val, uint32(n.size*8)), signed(b, uint32(n.size*8))))
				default:
					return false
				}
			}
		case op == "REV16" || op == "REV32" || op == "REV64":
			block := map[string]int{"REV16": 2, "REV32": 4, "REV64": 8}[op] / n.size
			val = s.value(n, j^(block-1))
		case strings.HasPrefix(op, "ZIP"):
			k = j / 2
			if op == "ZIP2" {
				k += count / 2
			}
			src := n
			if j&1 != 0 {
				src = m
			}
			val = s.value(src, k)
		case strings.HasPrefix(op, "UZP"):
			k = j * 2
			if op == "UZP2" {
				k++
			}
			src := n
			if k >= count {
				src = m
			}
			val = s.value(src, k)
		case strings.HasPrefix(op, "TRN"):
			k = j &^ 1
			if op == "TRN2" {
				k++
			}
			src := n
			if j&1 != 0 {
				src = m
			}
			val = s.value(src, k)
		case op == "FMOV" || op == "MOV" || op == "UMOV" || op == "DUP" || op == "INS" || op == "MOVI" || op == "MVNI" || op == "SMOV":
			val = x
			if n.kind == 'f' {
				if d.size == 4 {
					val = uint64(math.Float32bits(float32(math.Float64frombits(x))))
				}
			}
			if op == "MVNI" {
				val = ^val
			}
			if op == "SMOV" {
				val = uint64(signed(x, uint32(n.size*8)))
			}
		case fp:
			val, ok = s.fpLane(op, d, n, m, x, y, z, old, i)
			if !ok {
				return false
			}
			if strings.HasPrefix(op, "FCCMP") || op == "FCMP" || op == "FCMPE" {
				return true
			}
		default:
			if op == "SADDLP" || op == "UADDLP" || op == "SADALP" || op == "UADALP" {
				x = s.value(n, j*2)
				y = s.value(n, j*2+1)
			}
			val, ok = s.intLane(op, d, n, m, x, y, old)
			if !ok {
				return false
			}
		}
		if d.kind == 'x' {
			s.put(d.reg, val&mask(uint32(d.size*8)))
			return true
		}
		writeLane(out[pos*d.size:][:d.size], val)
	}
	s.r.v[d.reg] = out
	return true
}

func (s *Interpreter) satSigned(v int64, w uint32) uint64 {
	hi := int64(mask(w - 1))
	lo := ^hi
	if v > hi || v < lo {
		s.r.fpsr |= 1 << 27
		v = min(max(v, lo), hi)
	}
	return uint64(v)
}
func (s *Interpreter) satUnsigned(v uint64, w uint32) uint64 {
	if v > mask(w) {
		s.r.fpsr |= 1 << 27
		return mask(w)
	}
	return v
}
func (s *Interpreter) satAdd(x, y uint64, w uint32, sub, uns bool) uint64 {
	if uns {
		if sub {
			if x >= y {
				return x - y
			}
			s.r.fpsr |= 1 << 27
			return 0
		}
		v, c := bits.Add64(x, y, 0)
		if c != 0 {
			s.r.fpsr |= 1 << 27
			return mask(w)
		}
		return s.satUnsigned(v, w)
	}
	if sub {
		y = ^y & mask(w)
	}
	v := x + y + bool64(sub)
	if ^(x^y)&(x^v)&(1<<(w-1)) != 0 {
		s.r.fpsr |= 1 << 27
		if x>>(w-1)&1 != 0 {
			return 1 << (w - 1)
		}
		return mask(w - 1)
	}
	return v
}

func (s *Interpreter) intLane(op string, d, n, m operand, x, y, old uint64) (uint64, bool) {
	w, nw := uint32(8*d.size), uint32(8*n.size)
	a, b := signed(x, nw), signed(y, uint32(max(m.size, n.size)*8))
	var v uint64
	switch op {
	case "ADD", "ADDP", "UADDL", "UADDW", "UADDLP", "SADDLP", "SADDL", "SADDW", "SADALP", "UADALP", "SUB", "USUBL", "SSUBL", "USUBW", "SSUBW":
		if op[0] == 'S' && op != "SUB" {
			x = uint64(a)
			if m.size != 0 {
				y = uint64(signed(y, uint32(m.size*8)))
			} else {
				y = uint64(signed(y, nw))
			}
		}
		if strings.Contains(op, "SUB") {
			v = x - y
		} else {
			v = x + y
		}
		if strings.Contains(op, "ADALP") {
			v += old
		}
	case "ABS":
		v = uint64(a)
		if a < 0 {
			v = uint64(-a)
		}
	case "NEG":
		v = -x
	case "AND":
		v = x & y
	case "EOR":
		v = x ^ y
	case "ORR":
		v = x | y
		if m.kind == 0 {
			v = old | x
		}
	case "ORN":
		v = x | ^y
	case "BIC":
		v = x &^ y
		if m.kind == 0 {
			v = old &^ x
		}
	case "NOT", "MVN":
		v = ^x
	case "BIT":
		v = old&^y | x&y
	case "BIF":
		v = old&y | x&^y
	case "BSL":
		v = y&^old | x&old
	case "CNT":
		v = uint64(bits.OnesCount64(x))
	case "RBIT":
		v = bits.Reverse64(x) >> (64 - nw)
	case "CLZ":
		v = uint64(bits.LeadingZeros64(x) - int(64-nw))
	case "CLS":
		if a < 0 {
			x = ^x & mask(nw)
		}
		v = uint64(bits.LeadingZeros64(x) - int(64-nw) - 1)
		if x == 0 {
			v = uint64(nw - 1)
		}
	case "CMEQ", "CMGT", "CMGE", "CMLT", "CMLE", "CMHI", "CMHS", "CMTST":
		ok := false
		switch op {
		case "CMEQ":
			ok = x == y
		case "CMGT":
			ok = a > b
		case "CMGE":
			ok = a >= b
		case "CMLT":
			ok = a < b
		case "CMLE":
			ok = a <= b
		case "CMHI":
			ok = x > y
		case "CMHS":
			ok = x >= y
		case "CMTST":
			ok = x&y != 0
		}
		v = 0 - bool64(ok)
	case "UMAX", "UMAXP":
		v = max(x, y)
	case "UMIN", "UMINP":
		v = min(x, y)
	case "SMAX", "SMAXP":
		v = uint64(max(a, b))
	case "SMIN", "SMINP":
		v = uint64(min(a, b))
	case "MUL", "MLA", "MLS", "UMULL", "SMULL", "UMLAL", "SMLAL", "UMLSL", "SMLSL":
		v = x * y
		if op[0] == 'S' {
			v = uint64(a * b)
		}
		if strings.Contains(op, "MLA") {
			v = old + v
		}
		if strings.Contains(op, "MLS") {
			v = old - v
		}
	case "PMUL":
		for b := range nw {
			v ^= x << b & (0 - (y >> b & 1))
		}
	case "UABD", "UABDL", "UABA", "UABAL", "SABD", "SABDL", "SABA", "SABAL":
		if op[0] == 'S' {
			a, b = signed(x, nw), signed(y, nw)
			v = uint64(max(a, b) - min(a, b))
		} else {
			v = max(x, y) - min(x, y)
		}
		if op[3] == 'A' {
			v += old
		}
	case "SHADD", "SRHADD", "UHADD", "URHADD", "SHSUB", "UHSUB":
		sub := strings.HasSuffix(op, "SUB")
		if sub {
			v = (x - y) >> 1
			if op[0] == 'S' {
				v = uint64((a - b) >> 1)
			}
		} else {
			v = (x & y) + ((x ^ y) >> 1)
			if op[0] == 'S' {
				v = uint64((a & b) + ((a ^ b) >> 1))
			}
			if op[1] == 'R' {
				v += (x ^ y) & 1
			}
		}
	case "SQADD", "UQADD", "SQSUB", "UQSUB":
		v = s.satAdd(x, y, w, op[2] == 'S', op[0] == 'U')
	case "SQNEG", "SQABS":
		v = x
		if op == "SQNEG" || a < 0 {
			v = s.satAdd(0, x, w, true, false)
		}
	case "USQADD":
		if a >= 0 {
			v = s.satAdd(old, uint64(a), w, false, true)
		} else if uint64(-a) > old {
			s.r.fpsr |= 1 << 27
			v = 0
		} else {
			v = old - uint64(-a)
		}
	case "SUQADD":
		limit := (mask(w-1) - old) & mask(w)
		if x > limit {
			s.r.fpsr |= 1 << 27
			v = mask(w - 1)
		} else {
			v = old + x
		}
	case "XTN", "SQXTN", "UQXTN", "SQXTUN":
		v = x
		if op == "SQXTN" {
			v = s.satSigned(a, w)
		}
		if op == "UQXTN" {
			v = s.satUnsigned(x, w)
		}
		if op == "SQXTUN" {
			if a < 0 {
				s.r.fpsr |= 1 << 27
				v = 0
			} else {
				v = s.satUnsigned(x, w)
			}
		}
	case "ADDHN", "RADDHN", "SUBHN", "RSUBHN":
		v = x + y
		if strings.Contains(op, "SUB") {
			v = x - y
		}
		if op[0] == 'R' {
			v += 1 << (w - 1)
		}
		v >>= w
	case "SQDMULL", "SQDMLAL", "SQDMLSL", "SQDMULH", "SQRDMULH":
		p := a * b
		wide := nw * 2
		v = s.satAdd(uint64(p)&mask(wide), uint64(p)&mask(wide), wide, false, false)
		if op == "SQDMLAL" || op == "SQDMLSL" {
			v = s.satAdd(old, v, w, op == "SQDMLSL", false)
		}
		if strings.HasSuffix(op, "H") {
			if op == "SQRDMULH" {
				if v != mask(wide-1) {
					v += 1 << (nw - 1)
				}
			}
			v >>= nw
		}
	default:
		return s.shiftLane(op, w, nw, x, y, old)
	}
	return v, true
}
