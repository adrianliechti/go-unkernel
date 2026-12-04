//go:build amd64 || arm64

package x64

import (
	"math/rand/v2"
	"runtime"
	"testing"

	x "golang.org/x/arch/x86/x86asm"
)

// Random programs of AVX and AVX2, with SSE and general instructions
// between them, run as random_test.go runs its own. On an x86-64 host the
// translator runs the VEX instructions as the guest wrote them, so the
// interpreter is compared with the processor.

// A vexCase is a form of vex.go that the interpreter runs, and where.
type vexCase struct {
	m, pp, code byte
	f           *vexForm
}

// vexCases lists them; vex.go's init has made the forms when a test runs.
var vexCases []vexCase

func listVEXCases() (cases []vexCase) {
	for m := range vexForms {
		for pp := range vexForms[m] {
			for code := range vexForms[m][pp] {
				for k := range vexForms[m][pp][code] {
					f := &vexForms[m][pp][code][k]
					if !vexInterpreted(f.op) || f.op == x.VLDMXCSR {
						continue
					}
					switch f.op {
					case x.VRCPPS, x.VRCPSS, x.VRSQRTPS, x.VRSQRTSS:
						if runtime.GOARCH == "amd64" {
							// Approximations that each processor makes
							// its own way.
							continue
						}
					}
					if f.op == x.VSTMXCSR && runtime.GOARCH == "arm64" {
						// Translated SSE on an ARM64 host flags the
						// exceptions as FPSR does, which maskExceptionFlags
						// leaves out of the comparison, but not in memory.
						continue
					}
					cases = append(cases, vexCase{byte(m + 1), byte(pp), byte(code), f})
				}
			}
		}
	}
	return
}

// encodeRM is the ModRM, SIB and displacement bytes of rm with regBits in
// the reg field, and the X and B bits that a prefix has to add.
func (p *randomProgram) encodeRM(regBits byte, rm randomOperand) (b []byte, xb, bb byte, rip int) {
	disp32 := func(v int32) []byte { return le.AppendUint32(nil, uint32(v)) }
	rip = -1
	switch {
	case rm.reg >= 0:
		return []byte{0xc0 | regBits<<3 | byte(rm.reg)&7}, 0, byte(rm.reg) >> 3, -1
	case rm.pc != 0:
		return append([]byte{regBits<<3 | 5}, disp32(0)...), 0, 0, 1
	case rm.base < 0 && rm.index < 0:
		return append([]byte{regBits<<3 | 4, 0x25}, disp32(rm.disp)...), 0, 0, -1
	}
	mod := byte(0x40)
	disp := []byte{byte(rm.disp)}
	if rm.long || rm.disp < -128 || rm.disp > 127 {
		mod, disp = 0x80, disp32(rm.disp)
	} else if rm.disp == 0 && rm.base&7 != 5 {
		mod, disp = 0, nil
	}
	bb = byte(rm.base) >> 3
	if rm.index >= 0 || rm.base&7 == 4 {
		index := byte(4)
		if rm.index >= 0 {
			index = byte(rm.index) & 7
			xb = byte(rm.index) >> 3
		}
		b = []byte{mod | regBits<<3 | 4, rm.scale<<6 | index<<3 | byte(rm.base)&7}
	} else {
		b = []byte{mod | regBits<<3 | byte(rm.base)&7}
	}
	return append(b, disp...), xb, bb, -1
}

// vexInst puts one instruction of AVX or AVX2.
func (p *randomProgram) vexInst() {
	if vexCases == nil {
		vexCases = listVEXCases()
	}
	vc := vexCases[p.rng.IntN(len(vexCases))]
	f := vc.f
	l := byte(p.rng.IntN(2))
	switch f.l {
	case l0:
		l = 0
	case l1:
		l = 1
	}
	w := byte(p.rng.IntN(2))
	switch f.w {
	case w0:
		w = 0
	case w1:
		w = 1
	}
	reg := byte(p.rng.IntN(16))
	vvvv, mem, imm, gather := byte(0), false, -1, false
	writes := func(k uint8) bool { return f.args[0] == k }
	for _, k := range f.args[:f.n] {
		switch k {
		case oH, oHx:
			vvvv = byte(p.rng.IntN(16))
		case oM:
			mem = true
		case oX, oXx:
			mem, gather = true, true
		case oG, oGq:
			reg = byte(p.pick(randomData))
		case oI, oL:
			imm = p.rng.IntN(256)
		}
	}
	if f.digit >= 0 {
		reg = byte(f.digit)
	}
	if f.mod == -1 && p.chance(40) {
		mem = true
	}
	var rm randomOperand
	if mem {
		size := int(f.mem[l])
		align := int32(1)
		switch f.op {
		case x.VMOVAPS, x.VMOVAPD, x.VMOVDQA, x.VMOVNTPS, x.VMOVNTPD, x.VMOVNTDQ, x.VMOVNTDQA:
			if !p.chance(4) {
				align = int32(size)
			}
		}
		rm = p.memory(size, align, false)
		if gather {
			// A base, and a vector of indexes that is neither the
			// destination nor the mask.
			rm = randomOperand{reg: -1, base: p.pick(randomBase), scale: byte(p.rng.IntN(4)), disp: p.rng.Int32N(64), index: -1}
			for {
				index := p.rng.IntN(16)
				vvvv = byte(p.rng.IntN(16))
				if index != int(reg) && index != int(vvvv) && reg != vvvv {
					rm.index = index
					break
				}
			}
		}
	} else {
		rm = randomOperand{reg: p.rng.IntN(16), base: -1, index: -1}
		for _, k := range f.args[:f.n] {
			if k == oE || k == oEq {
				rm.reg = p.rng.IntN(16)
				if writes(k) {
					rm.reg = p.pick(randomData)
				}
			}
		}
	}
	if imm >= 0 && f.args[f.n-1] == oL {
		imm = imm&0xf | p.rng.IntN(16)<<4
	}
	if gather && p.chance(80) {
		// Small indexes, mostly: VPSRLQ ymm, ymm, 59 of the vector of
		// indexes first, which leaves five bits in each quadword.
		i := byte(rm.index)
		p.begin()
		p.b = append(p.b, 0xc4, 0xe1&^(i>>3<<5), 0x05|(^i&15)<<3, 0x73, 0xd0|i&7, 59)
	}
	p.begin()
	p.b = append(p.b, rm.prefix...)
	body, xb, bb, rip := p.encodeRM(reg&7, rm)
	if gather {
		// The index is a vector register; encodeRM took it for a
		// general one.
		xb = byte(rm.index) >> 3
	}
	r := reg >> 3
	if vc.m == 1 && w == 0 && xb == 0 && bb == 0 && p.chance(50) {
		p.b = append(p.b, 0xc5, (r^1)<<7|(^vvvv&15)<<3|l<<2|vc.pp)
	} else {
		p.b = append(p.b, 0xc4, (r^1)<<7|(xb^1)<<6|(bb^1)<<5|vc.m, w<<7|(^vvvv&15)<<3|l<<2|vc.pp)
	}
	p.b = append(p.b, vc.code)
	if !vexHasModRM(vc.m, vc.code) {
		return
	}
	start := len(p.b)
	p.b = append(p.b, body...)
	if imm >= 0 {
		p.b = append(p.b, byte(imm))
	}
	if rip >= 0 {
		at := start + rip
		le.PutUint32(p.b[at:], uint32(rm.pc-(p.at+uint64(len(p.b)))))
	}
}

// bmiInst puts one instruction of BMI1 or BMI2, and returns the flags that
// it leaves undefined.
func (p *randomProgram) bmiInst() (undefined uint64) {
	forms := []struct {
		m, pp, code byte
		digit       int    // ModRM.reg, or -1
		layout      string // where the destination and sources are: r reg, v vvvv, m rm
		flags       uint64 // undefined
	}{
		{2, 0, 0xf2, -1, "rvm", PF | AF},      // ANDN
		{2, 0, 0xf3, 1, "vm", PF | AF},        // BLSR
		{2, 0, 0xf3, 2, "vm", PF | AF},        // BLSMSK
		{2, 0, 0xf3, 3, "vm", PF | AF},        // BLSI
		{2, 0, 0xf5, -1, "rmv", PF | AF},      // BZHI
		{2, 2, 0xf5, -1, "rvm", 0},            // PEXT
		{2, 3, 0xf5, -1, "rvm", 0},            // PDEP
		{2, 3, 0xf6, -1, "rvm", 0},            // MULX
		{2, 0, 0xf7, -1, "rmv", PF | AF | SF}, // BEXTR
		{2, 1, 0xf7, -1, "rmv", 0},            // SHLX
		{2, 2, 0xf7, -1, "rmv", 0},            // SARX
		{2, 3, 0xf7, -1, "rmv", 0},            // SHRX
		{3, 3, 0xf0, -1, "rm", 0},             // RORX
	}
	f := forms[p.rng.IntN(len(forms))]
	w := byte(p.rng.IntN(2))
	n := 4 + 4*int(w)
	reg := byte(p.pick(randomData))
	vvvv := byte(p.rng.IntN(16))
	if f.layout[0] == 'v' || f.code == 0xf6 {
		vvvv = byte(p.pick(randomData))
	}
	if f.digit >= 0 {
		reg = byte(f.digit)
	}
	if f.code == 0xf0 {
		vvvv = 0
	}
	rm := p.operand(n, false, false)
	if rm.reg >= 0 {
		rm.reg = p.rng.IntN(16)
	}
	p.begin()
	p.b = append(p.b, rm.prefix...)
	body, xb, bb, rip := p.encodeRM(reg&7, rm)
	p.b = append(p.b, 0xc4, (reg>>3^1)<<7|(xb^1)<<6|(bb^1)<<5|f.m, w<<7|(^vvvv&15)<<3|f.pp, f.code)
	start := len(p.b)
	p.b = append(p.b, body...)
	if f.code == 0xf0 {
		p.b = append(p.b, byte(p.rng.IntN(256)))
	}
	if rip >= 0 {
		le.PutUint32(p.b[start+rip:], uint32(rm.pc-(p.at+uint64(len(p.b)))))
	}
	return f.flags
}

// randomVEXCode makes a program of about count instructions, half of them
// VEX instructions.
func randomVEXCode(seed, at uint64, count int) *randomProgram {
	p := &randomProgram{rng: rand.New(rand.NewPCG(seed, 9)), at: at, before: map[uint64]uint64{}}
	for len(p.note) < count {
		switch k := p.rng.IntN(100); {
		case k < 50:
			p.vexInst()
		case k < 68:
			p.simd()
		default:
			first := len(p.note)
			var undefined uint64
			if k < 80 {
				undefined = p.bmiInst()
			} else {
				undefined = p.integer()
			}
			if undefined != 0 {
				for _, at := range p.note[first+1:] {
					p.before[at] = undefined
				}
				p.undefined = undefined
				// What is defined of them may be read first.
				if p.chance(60) {
					for range 3 {
						cc := byte(p.rng.IntN(16))
						reads := [8]uint64{OF, CF, ZF, CF | ZF, SF, PF, SF | OF, SF | OF | ZF}[cc>>1]
						if reads&undefined == 0 {
							p.put(nil, false, []byte{0x0f, 0x90 | cc}, none, p.register(1, true, false), nil)
							break
						}
					}
				}
				p.defined()
				p.undefined = 0
			}
		}
	}
	p.before[at+uint64(len(p.b))] = 0
	return p
}

// TestRandomVEXPrograms runs programs that randomVEXCode makes, with every
// feature of x86-64-v3 offered. ROOMETTE_RANDOM and ROOMETTE_RANDOM_SEED
// say how many and from which.
func TestRandomVEXPrograms(t *testing.T) {
	withV3(t)
	randomProgramsOf(t, 3000, randomVEXCode)
}

// Every encoding that the generator makes is an instruction.
func TestRandomVEXDecodes(t *testing.T) {
	withV3(t)
	for seed := uint64(1); seed <= 300; seed++ {
		p := randomVEXCode(seed, 0, 40)
		for k, at := range p.note {
			end := len(p.b)
			if k+1 < len(p.note) {
				end = int(p.note[k+1])
			}
			i, err := Decode(p.b[at:])
			if err != nil || i.Len != end-int(at) {
				t.Fatalf("seed %d: % x decodes to %v (%v), length %d", seed, p.b[at:end], i, err, i.Len)
			}
		}
	}
}
