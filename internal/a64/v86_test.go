//go:build arm64 || amd64

package a64

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
)

// The extensions of ARMv8.1 to ARMv8.6: each instruction runs on random and
// edge-case operands through the translator, with the reference for what it
// leaves, and through the interpreter alone, which have to leave the same
// registers, flags, memory and event.

// tiers is a machine that translates and one that interprets.
type tiers struct {
	t      *testing.T
	tr, in *machine
	isa    uint64
	code   []uint32
}

func newTiers(t *testing.T) *tiers {
	p := &tiers{t: t, tr: newMachine(t), in: newMachine(t), isa: SupportedISA}
	for _, m := range []*machine{p.tr, p.in} {
		m.mapPage(dataVA+0x1000, pteR|pteW|pteD)
		m.mapPage(dataVA+0x2000, pteR) // read only
	}
	return p
}

// load puts the program at codeVA in both.
func (p *tiers) load(code ...uint32) {
	p.code = code
	for _, m := range []*machine{p.tr, p.in} {
		m.code(codeVA, code...)
		m.e.Flush(0, 0)
	}
}

// runTier runs m's program from codeVA until an event: with the engine and
// the reference for what it leaves, as roomette's native tier does, or with
// the interpreter alone.
func runTier(m *machine, translate bool, isa uint64) (event int) {
	m.e.PGD = testPGD
	c := m.ram[testCPU:][:64]
	le.PutUint64(c[cpuBudget:], 1<<16)
	le.PutUint64(m.ram[testRegs+regPC:], codeVA)
	if !translate {
		ref := NewInterpreter(m.ram, nil)
		ref.SetISA(isa)
		return ref.Run(testCPU, testRegs, 1<<16)
	}
	ref := NewInterpreter(m.ram, m.e)
	ref.SetISA(isa)
	for i := 0; ; i++ {
		steps, event := m.e.Run(testCPU, testRegs, i == 0)
		if event >= 0 {
			return event
		}
		if ev := ref.Run(testCPU, testRegs, steps); ev != evBudget || le.Uint64(c[cpuBudget:]) == 0 {
			return ev
		}
	}
}

// run sets both machines up with f and runs them; it reports what differs.
func (p *tiers) run(name string, f func(m *machine)) {
	p.t.Helper()
	for _, m := range []*machine{p.tr, p.in} {
		clear(m.ram[testRegs:][:regV+32*16])
		m.setReg(31, stackVA+0x800)
		for _, va := range []uint64{dataVA, dataVA + 0x1000, dataVA + 0x2000} {
			page := m.ram[m.phys(va):][:4096]
			for i := range page {
				page[i] = byte(i*7 + int(va>>12))
			}
		}
		f(m)
	}
	evTr := runTier(p.tr, true, p.isa)
	evIn := runTier(p.in, false, p.isa)
	var diffs []string
	if evTr != evIn {
		diffs = append(diffs, fmt.Sprintf("event %d, interpreter %d", evTr, evIn))
	}
	if a, b := p.tr.ram[testCPU+cpuEvent:][:24], p.in.ram[testCPU+cpuEvent:][:24]; evTr != evBudget && !bytes.Equal(a, b) {
		diffs = append(diffs, fmt.Sprintf("event record %x, interpreter %x", a, b))
	}
	ra, rb := p.tr.ram[testRegs:][:regV+32*16], p.in.ram[testRegs:][:regV+32*16]
	for g := 0; g < 32; g++ {
		if a, b := le.Uint64(ra[8*g:]), le.Uint64(rb[8*g:]); a != b {
			diffs = append(diffs, fmt.Sprintf("x%d %#x, interpreter %#x", g, a, b))
		}
	}
	for _, w := range []struct {
		name string
		off  int
	}{{"pc", regPC}, {"nzcv", regNZCV}, {"fpsr", regFPSR}, {"pstate", regPSTATE}} {
		if a, b := le.Uint32(ra[w.off:]), le.Uint32(rb[w.off:]); a != b {
			diffs = append(diffs, fmt.Sprintf("%s %#x, interpreter %#x", w.name, a, b))
		}
	}
	for v := 0; v < 32; v++ {
		if a, b := ra[regV+16*v:][:16], rb[regV+16*v:][:16]; !bytes.Equal(a, b) {
			diffs = append(diffs, fmt.Sprintf("v%d %x, interpreter %x", v, a, b))
		}
	}
	for _, va := range []uint64{dataVA, dataVA + 0x1000, stackVA} {
		if a, b := p.tr.ram[p.tr.phys(va):][:4096], p.in.ram[p.in.phys(va):][:4096]; !bytes.Equal(a, b) {
			diffs = append(diffs, fmt.Sprintf("memory at %#x differs", va))
		}
	}
	if len(diffs) != 0 {
		p.t.Errorf("%s (%08x): %v", name, p.code, diffs)
	}
}

// left is how many instructions the engine left to the reference so far.
func (p *tiers) left() (n uint64) {
	for _, v := range p.tr.e.Stats.Steps {
		n += v
	}
	return n
}

// pointers are values for pointer authentication: canonical ones, tagged
// ones, ones with a bad extension and ones that carry an error code.
var pointers = []uint64{
	0, dataVA, codeVA + 8, 0x0000aaaabbbbcccc, 0x0000ffffffffffff, 0x5a00000000801000, 0xff0000000040000c,
	0x00ff000012345678, 0x0080000012345678, 0xffff000012345678, 0xff80000012345678, 0x1234567812345678,
	0x7f7f7f7f7f7f7f7f, 0x8080808080808080, 0x0020000000400008, 0x0040000000400008, 0x0060000000400008,
	0x2020000000400008, 0x4000000000400008, 0x6000ffffffffffff, 0xffdfffffffffffff, 0xffbf000000400008,
}

func randomPointer(r *rand.Rand) uint64 {
	if r.IntN(2) == 0 {
		return pointers[r.IntN(len(pointers))]
	}
	v := r.Uint64()
	switch r.IntN(4) {
	case 0:
		v &= pacLow
	case 1:
		v = v&pacLow | -(v>>55&1)&^pacLow
	}
	return v
}

func TestPAuthDifferential(t *testing.T) {
	p := newTiers(t)
	r := rand.New(rand.NewPCG(1, 2))
	var forms []uint32
	for op := uint32(0); op < 18; op++ {
		rn := uint32(5)
		if op >= 8 {
			rn = 31
		}
		forms = append(forms, 0xdac10000|op<<10|rn<<5|3, 0xdac10000|op<<10|rn<<5|17, 0xdac10000|op<<10|rn<<5|31)
		if op < 8 {
			forms = append(forms, 0xdac10000|op<<10|31<<5|30) // modifier sp
		}
	}
	forms = append(forms, 0x9ac03000|2<<16|1<<5|3, 0x9ac03000|31<<16|1<<5|13)
	for _, op := range []uint32{7, 8, 10, 12, 14, 24, 25, 26, 27, 28, 29, 30, 31} {
		forms = append(forms, 0xd503201f|op<<5)
	}
	for _, inst := range forms {
		p.load(inst, svc)
		for range 40 {
			var regs [31]uint64
			for g := range regs {
				regs[g] = randomPointer(r)
			}
			p.run("pauth", func(m *machine) {
				for g, v := range regs {
					m.setReg(g, v)
				}
			})
		}
	}
	// A canonical pointer stays in translated code.
	p.load(0xd503233f, 0xd50323bf, 0xdac10023, 0xdac11823, 0xd50320ff, svc) // paciasp; autiasp; pacia x3, x1; autda x3, x1; xpaclri
	before := p.left()
	p.run("canonical", func(m *machine) {
		m.setReg(30, codeVA+0x123c)
		m.setReg(3, dataVA)
	})
	if n := p.left() - before; n != 0 {
		t.Errorf("%d instructions of pointer authentication with canonical pointers left translated code", n)
	}
}

func TestPAuthBranchesDifferential(t *testing.T) {
	p := newTiers(t)
	r := rand.New(rand.NewPCG(3, 4))
	target := uint64(codeVA + 12)
	tail := []uint32{svc, 0xd2800025, svc} // at codeVA+4: svc; target: mov x5, #1; svc
	var forms []uint32
	for key := uint32(0); key < 2; key++ {
		forms = append(forms,
			0xd71f0800|key<<10|1<<5|2, 0xd73f0800|key<<10|1<<5|31, // braa x1, x2; blraa x1, sp
			0xd61f081f|key<<10|1<<5, 0xd63f081f|key<<10|30<<5, // braaz x1; blraaz x30
			0xd65f0bff|key<<10, // retaa
		)
	}
	for _, inst := range forms {
		p.load(append([]uint32{inst, 0xd503201f}, tail...)...)
		for i := range 30 {
			ptr := target
			switch i % 3 {
			case 1:
				ptr = randomPointer(r)&^pacLow | target
			case 2:
				ptr = addPAC(target, false) ^ 1<<uint(48+r.IntN(16))
			}
			x2 := r.Uint64()
			p.run("branch", func(m *machine) {
				m.setReg(1, ptr)
				m.setReg(30, ptr)
				m.setReg(2, x2)
			})
		}
	}
}

func TestLoadAuthenticatedDifferential(t *testing.T) {
	p := newTiers(t)
	r := rand.New(rand.NewPCG(5, 6))
	for _, key := range []uint32{0, 1} {
		for _, w := range []uint32{0, 1} {
			for _, off := range []int32{0, 8, 16, -8, -256, -264, 4088, -4096, 248} {
				imm := uint32(off/8) & 0x3ff
				for _, regs := range [][2]uint32{{1, 2}, {31, 2}, {1, 1}, {14, 16}} {
					inst := 0xf8200400 | key<<23 | imm>>9<<22 | imm&0x1ff<<12 | w<<11 | regs[0]<<5 | regs[1]
					p.load(inst, svc)
					for i := range 12 {
						base := uint64(dataVA + 0x1000 + r.IntN(0x200)*8)
						if regs[0] == 31 {
							base = stackVA + 0x800
						}
						switch i % 4 {
						case 1:
							base += uint64(r.IntN(8)) // misaligned, maybe across pages
						case 2:
							base ^= uint64(r.IntN(256)) << 48
						case 3:
							base = addPAC(base, true) | 1<<54
						}
						p.run("ldraa", func(m *machine) {
							m.setReg(int(regs[0]), base)
						})
					}
				}
			}
		}
	}
}

func TestRCpcDifferential(t *testing.T) {
	p := newTiers(t)
	r := rand.New(rand.NewPCG(7, 8))
	var forms []uint32
	for size := uint32(0); size < 4; size++ {
		forms = append(forms, 0x38bfc000|size<<30|1<<5|2, 0x38bfc000|size<<30|31<<5|2) // ldapr
		for opc := uint32(0); opc < 4; opc++ {
			for _, off := range []int32{0, 1, -1, 255, -256, 13} {
				forms = append(forms, 0x19000000|size<<30|opc<<22|uint32(off)&0x1ff<<12|1<<5|2)
			}
		}
	}
	for _, inst := range forms {
		p.load(inst, svc)
		for i := range 16 {
			addr := uint64(dataVA + 0x400 + r.IntN(64))
			switch i % 4 {
			case 1:
				addr = dataVA + 0x1000 - uint64(r.IntN(8)) // to the end of the page and beyond
			case 2:
				addr = dataVA + 0x2000 + uint64(r.IntN(32)) // read only
			case 3:
				addr = dataVA + 0x3000 + uint64(r.IntN(32)) // not mapped
			}
			x2 := r.Uint64()
			p.run("rcpc", func(m *machine) {
				m.setReg(1, addr)
				m.setReg(2, x2)
				m.setReg(31, addr)
			})
		}
	}
}

// TestLSE2Differential runs the exclusive, ordered and atomic accesses at
// every offset in 32 bytes, which within their 16 aligned bytes work.
func TestLSE2Differential(t *testing.T) {
	p := newTiers(t)
	forms := map[string][]uint32{
		"ldxr x":    {0xc85f7c22, 0xd503305f},      // ldxr x2, [x1]; clrex
		"ldxr w":    {0x885f7c22, 0xd503305f},      // ldxr w2, [x1]
		"ldxrh":     {0x485f7c22, 0xd503305f},      // ldxrh w2, [x1]
		"ldxr stxr": {0xc85f7c22, 0xc8037c22},      // ldxr x2, [x1]; stxr w3, x2, [x1]
		"ldaxr":     {0xc85ffc22, 0xc803fc24},      // ldaxr x2, [x1]; stlxr w3, x4, [x1]
		"ldxp w":    {0x887f1022},                  // ldxp w2, w4, [x1]
		"ldxp x":    {0xc87f1022},                  // ldxp x2, x4, [x1]
		"ldar":      {0xc8dffc22},                  // ldar x2, [x1]
		"stlr w":    {0x889ffc24},                  // stlr w4, [x1]
		"ldadd x":   {0xf8240022},                  // ldadd x4, x2, [x1]
		"swp h":     {0x78248022},                  // swp w4, w2, [x1]
		"cas w":     {0x88a47c22},                  // cas w4, w2, [x1]
		"casp w":    {0x08247c26},                  // casp w4, w5, w6, w7, [x1]
		"ldapr x":   {0xf8bfc022},                  // ldapr x2, [x1]
		"stlxr w":   {0x885f7c22, 0x88037c24},      // ldxr w2, [x1]; stxr w3, w4, [x1]
		"stxr only": {0x88037c24, 0xc85f7c22, 0x0}, // stxr w3, w4, [x1] without a reservation
	}
	for name, code := range forms {
		if code[len(code)-1] == 0 {
			code = code[:len(code)-1]
		}
		p.load(append(code, svc)...)
		for off := uint64(0); off < 32; off++ {
			for _, isa := range []uint64{SupportedISA, SupportedISA &^ isaLSE2} {
				p.isa = isa
				p.run(fmt.Sprintf("%s +%d isa %#x", name, off, isa), func(m *machine) {
					m.setReg(1, dataVA+0x100+off)
					m.setReg(4, 0x1122334455667788)
					m.setReg(5, 0x99aabbccddeeff00)
				})
			}
		}
	}
	p.isa = SupportedISA
}

func TestFlagMDifferential(t *testing.T) {
	p := newTiers(t)
	r := rand.New(rand.NewPCG(9, 10))
	forms := []uint32{0xd500401f, 0xd500403f, 0xd500405f, 0x3a00082d, 0x3a00482d, 0x3a00080d | 13<<5}
	for range 24 {
		forms = append(forms, 0xba000400|uint32(r.IntN(64))<<15|uint32(r.IntN(31))<<5|uint32(r.IntN(16)))
	}
	for _, inst := range forms {
		// msr nzcv, x9; the instruction; mrs x10, nzcv; cset x11, the
		// conditions; b.vs over the next
		p.load(0xd51b4209, inst, 0xd53b420a, 0x9a9f17eb, 0x9a9fa7ec, 0x9a9f87ed, 0x9a9f97ee, 0x54000066, 0xd2800030, svc, 0xd2800050, svc)
		for nzcv := uint64(0); nzcv < 16; nzcv++ {
			v := r.Uint64()
			if r.IntN(3) == 0 {
				v &= 0x1ff00
			}
			p.run("flagm", func(m *machine) {
				m.setReg(9, nzcv<<28)
				for g := 0; g < 9; g++ {
					m.setReg(g, v>>uint(g*3)|uint64(g)<<60)
				}
				m.setReg(13, v)
			})
		}
	}
}

func TestRDMDotDifferential(t *testing.T) {
	p := newTiers(t)
	r := rand.New(rand.NewPCG(11, 12))
	var forms []uint32
	for q := uint32(0); q < 2; q++ {
		for size := uint32(0); size < 4; size++ {
			for _, op := range []uint32{0x2e008400, 0x2e008c00} {
				forms = append(forms, op|q<<30|size<<22|2<<16|1<<5)
			}
			for _, op := range []uint32{0x2f00d000, 0x2f00f000} {
				for idx := uint32(0); idx < 8; idx++ {
					w := op | q<<30 | size<<22 | 2<<16 | 1<<5
					w |= idx>>2<<11 | idx>>1&1<<21 | idx&1<<20
					forms = append(forms, w)
				}
			}
		}
		forms = append(forms, 0x0e809400|q<<30|2<<16|1<<5, 0x2e809400|q<<30|2<<16|1<<5, 0x0e409400|q<<30|2<<16|1<<5)
		for idx := uint32(0); idx < 4; idx++ {
			for _, op := range []uint32{0x0f80e000, 0x2f80e000} {
				forms = append(forms, op|q<<30|idx>>1<<11|idx&1<<21|18<<16|1<<5)
			}
		}
	}
	for size := uint32(1); size < 3; size++ {
		forms = append(forms, 0x7e008400|size<<22|2<<16|1<<5, 0x7e008c00|size<<22|2<<16|1<<5,
			0x7f00d000|size<<22|1<<11|2<<16|1<<5, 0x7f00f000|size<<22|1<<21|2<<16|1<<5)
	}
	edges := []uint64{0, 0x8000800080008000, 0x7fff7fff7fff7fff, 0x8000000080000000, 0x7fffffff7fffffff, 0xffffffffffffffff, 0x0001000100010001}
	for _, inst := range forms {
		p.load(inst, svc)
		for i := range 12 {
			lane := func() uint64 {
				if i%2 == 0 {
					return edges[r.IntN(len(edges))]
				}
				return r.Uint64()
			}
			var vs [64]uint64
			for j := range vs {
				vs[j] = lane()
			}
			qc := uint32(r.IntN(2)) << 27
			p.run("rdm dot", func(m *machine) {
				for j, v := range vs {
					le.PutUint64(m.ram[testRegs+regV+8*j:], v)
				}
				le.PutUint32(m.ram[testRegs+regFPSR:], qc)
			})
		}
	}
}

func TestSystemV86Differential(t *testing.T) {
	p := newTiers(t)
	programs := [][]uint32{
		{0xd503415f, 0xd53b42a0, 0xd51b42a1, 0xd53b42a2, 0xd503405f, 0xd53b42a3, svc}, // msr dit, #1; mrs x0, dit; msr dit, x1; mrs x2; msr dit, #0; mrs x3
		{0xd50330ff, 0xd2800020, svc},             // sb
		{0xd50b7c21, 0xd50b7d21, 0xd2800020, svc}, // dc cvap, x1; dc cvadp, x1
		{0xd50b7c3f, svc},                         // dc cvap, xzr
		{0xd503241f, 0xd503245f, 0xd503249f, 0xd50324df, 0xd503221f, 0xd503229f, svc}, // bti and other hints
	}
	ids := []uint32{0xd5380400, 0xd5380420, 0xd5380600, 0xd5380620, 0xd5380640, 0xd5380700, 0xd5380720, 0xd5380740}
	var mrs []uint32
	for i, id := range ids {
		mrs = append(mrs, id|uint32(i))
	}
	programs = append(programs, append(mrs, svc))
	for _, isa := range []uint64{SupportedISA, 0xff, SupportedISA &^ (isaDPB2 | isaDIT | isaSB)} {
		p.isa = isa
		for _, code := range programs {
			p.load(code...)
			for _, x1 := range []uint64{dataVA + 5, 1 << 24, ^uint64(0), dataVA + 0x3000, dataVA + 0x2000} {
				p.run(fmt.Sprintf("system isa %#x", isa), func(m *machine) {
					m.setReg(1, x1)
				})
			}
		}
	}
	p.isa = SupportedISA
}

// With the features disabled, every instruction of them is undefined in
// both tiers, but the hints, which are NOPs.
func TestV86Disabled(t *testing.T) {
	p := newTiers(t)
	p.isa = 0xff
	for _, inst := range []uint32{
		0xdac10023, 0xdac143e3, 0x9ac03043, 0xd71f0822, 0xd65f0bff, 0xf8200422, 0x38bfc022, 0x19400022,
		0x19000022, 0xd500401f, 0xd500403f, 0xba000420, 0x3a00082d, 0x6e828420, 0x4e829420, 0x6f82d020,
		0xd503233f, 0xd50323bf, 0xd50320ff,
	} {
		p.load(inst, svc)
		p.run("disabled", func(m *machine) {
			m.setReg(1, dataVA)
			m.setReg(2, dataVA)
			m.setReg(30, codeVA+4)
		})
	}
	p.isa = SupportedISA
}

// TestV86Translated runs one of each common instruction of the extensions,
// with canonical pointers and aligned addresses, and none of them may leave
// translated code.
func TestV86Translated(t *testing.T) {
	p := newTiers(t)
	code := []uint32{
		0xd503233f, // paciasp
		0xd50323bf, // autiasp
		0xd503237f, // pacibsp
		0xd50323ff, // autibsp
		0xdac10023, // pacia x3, x1
		0xdac11823, // autda x3, x1
		0xdac143e3, // xpaci x3
		0xd50320ff, // xpaclri
		0xd503211f, // pacia1716
		0x9ac23024, // pacga x4, x1, x2
		0xf8bfc025, // ldapr x5, [x1]
		0x59402026, // ldapurh w6, [x1, #2]
		0xd9008025, // stlur x5, [x1, #8]
		0xf8200427, // ldraa x7, [x1]
		0xf8a00c27, // ldrab x7, [x1, #0]!
		0xd500401f, // cfinv
		0xd500405f, // axflag
		0xd500403f, // xaflag
		0xba018445, // rmif x2, #3, #5
		0x3a00084d, // setf8 w2
		0x3a00484d, // setf16 w2
		0xd50330ff, // sb
		0xd50b7c21, // dc cvap, x1
		0xd50b7d21, // dc cvadp, x1
		0xd503415f, // msr dit, #1
		0xd53b42a8, // mrs x8, dit
		0xd51b42a9, // msr dit, x9
		0xd73f094b, // blraa x10, x11
		svc,
		0xd65f0bff, // the target: retaa
	}
	if hostCopiesRDMDot {
		code = append(code[:len(code)-3:len(code)-3], append([]uint32{
			0x6e428420, // sqrdmlah v0.8h, v1.8h, v2.8h
			0x4e829420, // sdot v0.4s, v1.16b, v2.16b
			0x6f82f820, // sqrdmlsh v0.4s, v1.4s, v2.s[2]
			0x6f82e820, // udot v0.4s, v1.16b, v2.4b[2]
		}, code[len(code)-3:]...)...)
	}
	p.load(code...)
	p.run("translated", func(m *machine) {
		m.setReg(1, dataVA+0x40)
		m.setReg(2, 0x1234)
		m.setReg(3, dataVA)
		m.setReg(10, codeVA+4*uint64(len(code)-1))
		m.setReg(17, codeVA)
	})
	if p.tr.reg(30) != codeVA+4*uint64(len(code)-2) || p.tr.pc() != codeVA+4*uint64(len(code)-1) {
		t.Errorf("the branches went elsewhere: x30 %#x, pc %#x", p.tr.reg(30), p.tr.pc())
	}
	if n := p.left(); n != 0 || p.tr.e.Stats.Why != [4]uint64{} {
		t.Errorf("%d instructions left translated code: %v, %v", n, p.tr.e.Stats.Steps, p.tr.e.Stats.Why)
	}
}
