package x64

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"testing"
)

// withV3 offers the features of x86-64-v3 for the rest of the test.
func withV3(t testing.TB) {
	t.Helper()
	saved := SupportedISA
	SupportedISA = baseISA | V3ISA
	t.Cleanup(func() { SupportedISA = saved })
}

// v3CPU is a test CPU with every feature of x86-64-v3 and the XCR0 that
// the kernel gives it.
func v3CPU(t *testing.T) (*CPU, *testMemory, *registers) {
	withV3(t)
	c, m, r := testCPU(t)
	c.SetISA(^uint64(0))
	r.xcr0 = 7
	return c, m, r
}

func TestV3Features(t *testing.T) {
	cpuid := func(c *CPU, r *registers, m *testMemory, leaf, sub uint32) [4]uint32 {
		copy(m.page[0][:], []byte{0x0f, 0xa2})
		r.rip, r.gpr[0], r.gpr[1] = 0, uint64(leaf), uint64(sub)
		if run(c, 1) != EvBudget {
			t.Fatal("cpuid")
		}
		return [4]uint32{uint32(r.gpr[0]), uint32(r.gpr[3]), uint32(r.gpr[1]), uint32(r.gpr[2])}
	}
	c, m, r := v3CPU(t)
	if got := cpuid(c, r, m, 0, 0)[0]; got != 0xd {
		t.Fatalf("highest leaf %#x", got)
	}
	if got, want := cpuid(c, r, m, 1, 0)[2]&(1<<12|1<<26|1<<27|1<<28|1<<29), uint32(1<<12|1<<26|1<<27|1<<28|1<<29); got != want {
		t.Fatalf("leaf 1 ECX %#x", got)
	}
	if cpuid(c, r, m, 7, 0)[1]&(1<<5) == 0 {
		t.Fatal("no AVX2")
	}
	for _, tc := range []struct {
		sub  uint32
		want [4]uint32
	}{{0, [4]uint32{7, 832, 832, 0}}, {1, [4]uint32{3, 832, 0, 0}}, {2, [4]uint32{256, 576, 0, 0}}, {3, [4]uint32{}}} {
		if got := cpuid(c, r, m, 0xd, tc.sub); got != tc.want {
			t.Fatalf("leaf 0xd.%d: %x, want %x", tc.sub, got, tc.want)
		}
	}
	// XGETBV of XCR0, and of anything else a #GP.
	copy(m.page[0][:], []byte{0x0f, 0x01, 0xd0})
	r.rip, r.gpr[1], r.gpr[0], r.gpr[2] = 0, 0, ^uint64(0), ^uint64(0)
	if run(c, 1) != EvBudget || r.gpr[0] != 7 || r.gpr[2] != 0 {
		t.Fatalf("xgetbv: %#x %#x", r.gpr[0], r.gpr[2])
	}
	r.rip, r.gpr[1] = 0, 1
	if run(c, 1) != gpf {
		t.Fatal("xgetbv 1")
	}

	// The CPU supports AVX, but this task only has x87 and SSE enabled.
	r.xcr0 = 3
	if got := cpuid(c, r, m, 0xd, 0); got != [4]uint32{7, 576, 832, 0} {
		t.Errorf("leaf 0xd.0 with YMM disabled: %v", got)
	}
	if got := cpuid(c, r, m, 0xd, 1); got != [4]uint32{3, 576, 0, 0} {
		t.Errorf("leaf 0xd.1 with YMM disabled: %v", got)
	}

	// Masking AVX must also hide the YMM bit in an existing task frame.
	if got := c.SetISA(^uint64(0) &^ isaAVX); got&(isaAVX|isaAVX2|isaFMA|isaF16C) != 0 || got&isaXSAVEC == 0 {
		t.Fatalf("closure without AVX %#x", got)
	}
	r.xcr0 = 7
	copy(m.page[0][:], []byte{0x0f, 0x01, 0xd0})
	r.rip, r.gpr[1] = 0, 0
	if ev := run(c, 1); ev != EvBudget || r.gpr[0] != 3 || r.gpr[2] != 0 {
		t.Fatalf("xgetbv without AVX: event %d, EDX:EAX %#x:%#x", ev, r.gpr[2], r.gpr[0])
	}
	if got := cpuid(c, r, m, 0xd, 0); got != [4]uint32{3, 576, 576, 0} {
		t.Fatalf("leaf 0xd.0 without AVX: %x", got)
	}
	if got := cpuid(c, r, m, 1, 0)[2]; got&(1<<12|1<<28|1<<29) != 0 || got&(1<<26|1<<27) != 1<<26|1<<27 {
		t.Fatalf("leaf 1 ECX without AVX %#x", got)
	}
	if got := c.SetISA(^uint64(0) &^ isaXSAVE); got&V3ISA != 0 {
		t.Fatalf("closure without XSAVE %#x", got)
	}
	if got := cpuid(c, r, m, 1, 0)[2]; got&(1<<26|1<<27) != 0 {
		t.Fatal("OSXSAVE without XSAVE")
	}
	if got := cpuid(c, r, m, 0, 0)[0]; got != 7 {
		t.Fatalf("highest leaf without XSAVE %#x", got)
	}
	copy(m.page[0][:], []byte{0x0f, 0x01, 0xd0})
	r.rip, r.gpr[1] = 0, 0
	if run(c, 1) != illegal {
		t.Fatal("xgetbv without XSAVE")
	}
}

func TestFXSaveSoftwareBytes(t *testing.T) {
	c, m, r := testCPU(t)
	m.access[3] = 3
	r.ymm[15][15] = 0x5a
	for _, code := range [][]byte{{0x0f, 0xae, 0x07}, {0x48, 0x0f, 0xae, 0x07}} { // fxsave and fxsave64 [rdi]
		copy(m.page[0][:], code)
		for _, at := range []uint64{0x2200, 0x2e20, 0x2f00} {
			for off := uint64(0); off < 512; off++ {
				va := at + off
				m.page[va>>12][va&4095] = byte(off)
			}
			r.rip, r.gpr[7] = 0, at
			if ev := run(c, 1); ev != EvBudget || m.page[(at+415)>>12][(at+415)&4095] != 0x5a {
				t.Fatalf("%x at %#x: event %d, XMM15 was not saved", code, at, ev)
			}
			for off := uint64(464); off < 512; off++ {
				va := at + off
				if got := m.page[va>>12][va&4095]; got != byte(off) {
					t.Errorf("%x at %#x: software byte %d = %#x, want %#x", code, at, off, got, byte(off))
					break
				}
			}
		}
	}
}

// TestXSaveAgainstEPYC runs what testdata/xsaveprobe.c ran on an AMD EPYC
// and compares with what it printed, testdata/xsave_epyc.txt: XSAVE,
// XSAVEOPT and XSAVEC of every subset of the components from states in
// which each component is in use or not, XRSTOR of both forms with every
// subset and every XSTATE_BV, and the faults of XRSTOR.
func TestXSaveAgainstEPYC(t *testing.T) {
	f, err := os.Open("testdata/xsave_epyc.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var want []string
	for s := bufio.NewScanner(f); s.Scan(); {
		want = append(want, s.Text())
	}
	c, m, r := v3CPU(t)
	const setup, area, dump = 0x2000, 0x2400, 0x4000
	mem := func(va uint64) []byte { return m.page[va>>12][va&4095:] }
	exec := func(code []byte, at, rfbm uint64) uint64 {
		copy(m.page[0][:], code)
		r.rip, r.gpr[0], r.gpr[2], r.gpr[6], r.gpr[7] = 0, rfbm&0xffffffff, rfbm>>32, at, at
		return run(c, 1)
	}
	xrstor := func(at, rfbm uint64) uint64 { return exec([]byte{0x48, 0x0f, 0xae, 0x2f}, at, rfbm) }
	saves := [][]byte{{0x48, 0x0f, 0xae, 0x26}, {0x48, 0x0f, 0xae, 0x36}, {0x48, 0x0f, 0xc7, 0x26}}
	prepare := func(bv uint64, mxcsr uint32, x87, xmm, ymm bool) {
		s := mem(setup)[:1024]
		clear(s)
		s[0], s[1] = 0x7f, 0x03
		if x87 {
			s[0], s[1], s[4], s[32+7], s[32+8], s[32+9] = 0x7f, 0x02, 0x80, 0x80, 0xff, 0x3f
		}
		le.PutUint32(s[24:], mxcsr)
		le.PutUint32(s[28:], 0xffff)
		if xmm {
			s[160] = 0x11
		}
		if ymm {
			s[576] = 0x22
		}
		le.PutUint64(s[512:], bv)
		if ev := xrstor(setup, 7); ev != EvBudget {
			t.Fatalf("prepare: event %d", ev)
		}
	}
	show := func(a []byte) string {
		return fmt.Sprintf(" bv=%016x comp=%016x h16=%016x fcw=%04x ftw=%02x mxcsr=%08x mask=%08x st0=%016x xmm0=%02x b464=%02x y576=%02x y577=%02x",
			le.Uint64(a[512:]), le.Uint64(a[520:]), le.Uint64(a[528:]), le.Uint16(a[0:]), a[4], le.Uint32(a[24:]), le.Uint32(a[28:]),
			le.Uint64(a[32:]), a[160], a[464], a[576], a[577])
	}
	state := func() string {
		return fmt.Sprintf(" mxcsr=%08x fcw=%04x xmm0=%016x ymm0h=%016x", r.mxcsr, r.fpuCW, le.Uint64(r.ymm[0][:]), le.Uint64(r.ymm[0][16:]))
	}
	var got []string
	states := []struct {
		bv            uint64
		mx            uint32
		x87, xmm, ymm bool
		n             string
	}{
		{0, 0x1f80, false, false, false, "init"}, {0, 0x1fa0, false, false, false, "init+mxcsr"},
		{7, 0x1f80, false, false, false, "loaded-zeros"}, {7, 0x1f80, true, true, true, "all"},
		{2, 0x1f80, false, true, false, "xmm"}, {4, 0x1f80, false, false, true, "ymm"}, {1, 0x1f80, true, false, false, "x87"},
	}
	for _, s := range states {
		for k, name := range []string{"xsave", "xsaveopt", "xsavec"} {
			for rfbm := uint64(1); rfbm <= 7; rfbm++ {
				prepare(s.bv, s.mx, s.x87, s.xmm, s.ymm)
				a := mem(area)[:1024]
				for i := range a {
					a[i] = 0xaa
				}
				clear(a[512:576])
				le.PutUint64(a[512:], 0xf8)
				if ev := exec(saves[k], area, rfbm); ev != EvBudget {
					t.Fatalf("%s: event %d", name, ev)
				}
				got = append(got, fmt.Sprintf("%s %s rfbm=%x  %s", s.n, name, rfbm, show(a)[1:]))
			}
		}
	}
	for form := range 2 {
		for rfbm := uint64(1); rfbm <= 7; rfbm++ {
			for bv := uint64(0); bv <= 7; bv++ {
				prepare(7, 0x1fc0, true, true, true)
				d := mem(dump)[:1024]
				clear(d)
				d[0], d[1] = 0x7f, 0
				le.PutUint32(d[24:], 0x1fa0)
				d[160], d[576] = 0x33, 0x44
				le.PutUint64(d[512:], bv)
				name := "standard"
				if form == 1 {
					le.PutUint64(d[520:], 1<<63|7)
					name = "compacted"
				}
				if ev := xrstor(dump, rfbm); ev != EvBudget {
					t.Fatalf("xrstor: event %d", ev)
				}
				got = append(got, fmt.Sprintf("%s rfbm=%x bv=%x%s", name, rfbm, bv, state()))
			}
		}
	}
	prepare(7, 0x1f80, true, true, true)
	a := mem(area)[:1024]
	for i := range a {
		a[i] = 0xaa
	}
	clear(a[512:576])
	exec(saves[2], area, 5)
	got = append(got, "xsavec rfbm=5 full"+show(a), fmt.Sprintf("xsavec rfbm=5 a512+64=%02x%02x", a[576], a[577]))
	fault := func(name string, rfbm uint64, code []byte, at uint64, header func(d []byte)) {
		d := mem(dump)[:1024]
		clear(d)
		le.PutUint32(d[24:], 0x1f80)
		header(d)
		status := "0000"
		if exec(code, at, rfbm) == gpf {
			status = "008b"
		}
		got = append(got, fmt.Sprintf("gp %s status=%s", name, status))
	}
	rstor := []byte{0x48, 0x0f, 0xae, 0x2f}
	for _, g := range []struct {
		name   string
		rfbm   uint64
		header func(d []byte)
	}{
		{"std xcomp_bv", 7, func(d []byte) { le.PutUint64(d[520:], 1) }},
		{"std byte16", 7, func(d []byte) { d[528] = 1 }},
		{"std byte24", 7, func(d []byte) { d[536] = 1 }},
		{"std byte63", 7, func(d []byte) { d[575] = 1 }},
		{"std bv bit3", 7, func(d []byte) { le.PutUint64(d[512:], 8) }},
		{"std mxcsr", 7, func(d []byte) { le.PutUint32(d[24:], 0x10000) }},
		{"std mxcsr rfbm1", 1, func(d []byte) { le.PutUint32(d[24:], 0x10000) }},
		{"c byte16", 7, func(d []byte) { le.PutUint64(d[520:], 1<<63|7); d[528] = 1 }},
		{"c byte63", 7, func(d []byte) { le.PutUint64(d[520:], 1<<63|7); d[575] = 1 }},
		{"c bv not in comp", 7, func(d []byte) { le.PutUint64(d[520:], 1<<63|3); le.PutUint64(d[512:], 4) }},
		{"c comp bit3", 7, func(d []byte) { le.PutUint64(d[520:], 1<<63|15) }},
		{"c mxcsr bv0", 7, func(d []byte) { le.PutUint32(d[24:], 0x10000); le.PutUint64(d[520:], 1<<63|7) }},
		{"c mxcsr bv2", 7, func(d []byte) {
			le.PutUint32(d[24:], 0x10000)
			le.PutUint64(d[520:], 1<<63|7)
			le.PutUint64(d[512:], 2)
		}},
	} {
		fault(g.name, g.rfbm, rstor, dump, g.header)
	}
	none := func([]byte) {}
	fault("xsave align16", 7, saves[0], area+16, none)
	fault("xsavec align16", 7, saves[2], area+16, none)
	fault("xrstor align32", 7, rstor, area+32, none)
	// The processor has its own MXCSR_MASK: AMD's has the bit of
	// misaligned SSE accesses, which this one does not offer.
	if len(got) != len(want) {
		t.Fatalf("%d lines, the EPYC printed %d", len(got), len(want))
	}
	for i := range got {
		w := strings.ReplaceAll(want[i], "mask=0002ffff", "mask=0000ffff")
		if got[i] != w {
			t.Errorf("line %d:\n  got  %s\n  want %s", i+1, got[i], w)
		}
	}
}

// XSAVE takes the fault of a page that it cannot write before it writes
// anything, and a later XRSTOR finds what it saved, across two pages.
func TestXSaveAcrossPages(t *testing.T) {
	c, m, r := v3CPU(t)
	// XSAVE64 [rsi], XRSTOR64 [rsi]
	at := uint64(0x2fc0) // 64 bytes in page 2, the rest in page 3, which may only be read
	copy(m.page[0][:], []byte{0x48, 0x0f, 0xae, 0x26, 0x48, 0x0f, 0xae, 0x2e})
	for i := range r.ymm {
		for j := range r.ymm[i] {
			r.ymm[i][j] = byte(i*32 + j + 1)
		}
	}
	r.gpr[0], r.gpr[2], r.gpr[6] = 7, 0, at
	if ev := run(c, 1); ev != fault || r.rip != 0 || le.Uint64(c.ram[48:]) != 0x3000 {
		t.Fatalf("event %d at %#x for %#x", ev, r.rip, le.Uint64(c.ram[48:]))
	}
	for _, b := range m.page[2][0xfc0:] {
		if b != 0 {
			t.Fatal("XSAVE wrote before its fault")
		}
	}
	m.access[3] = 3
	saved := r.ymm
	if run(c, 1) != EvBudget || r.rip != 4 {
		t.Fatal("xsave")
	}
	r.ymm = [16][32]byte{}
	r.mxcsr = 0
	if run(c, 1) != EvBudget || r.ymm != saved || r.mxcsr != 0x1f80 {
		t.Fatal("xrstor")
	}
}

// What glibc's _dl_runtime_resolve_xsavec does around a lookup of a
// symbol: XSAVEC of every component that it knows of (0xee: SSE, AVX and
// AVX-512's), into an area whose header it has cleared, and XRSTOR of the
// same. Every vector register and MXCSR come back, and x87 is left alone.
func TestXSaveGlibcResolver(t *testing.T) {
	c, m, r := v3CPU(t)
	// xsavec [rsp+0x40]; vzeroall; ldmxcsr [rsp]; xrstor [rsp+0x40]
	copy(m.page[0][:], []byte{0x0f, 0xc7, 0x64, 0x24, 0x40, 0xc5, 0xfc, 0x77, 0x0f, 0xae, 0x14, 0x24, 0x0f, 0xae, 0x6c, 0x24, 0x40})
	for seed, upper := range []bool{true, false} {
		for i := range r.ymm {
			for j := range r.ymm[i] {
				r.ymm[i][j] = byte(i*7 + j*13 + seed)
				if j >= 16 && !upper {
					r.ymm[i][j] = 0
				}
			}
		}
		r.mxcsr, r.fpuCW = 0x1fa0|uint32(seed)<<13, 0x27f
		saved, mxcsr := r.ymm, r.mxcsr
		r.rip, r.gpr[0], r.gpr[2], r.gpr[4] = 0, 0xee, 0, 0x4000
		area := m.page[4][0x40 : 0x40+xsaveSize]
		for i := range area {
			area[i] = 0x5a
		}
		clear(area[512+16 : 576])
		le.PutUint32(m.page[4][:], 0x1f80)
		if run(c, 3) != EvBudget || r.ymm != [16][32]byte{} || r.mxcsr != 0x1f80 {
			t.Fatal("xsavec, vzeroall, ldmxcsr")
		}
		if got, want := le.Uint64(area[520:]), uint64(1<<63|6); got != want {
			t.Fatalf("XCOMP_BV %#x", got)
		}
		r.fpuCW = 0x37f
		if run(c, 1) != EvBudget || r.ymm != saved || r.mxcsr != mxcsr || r.fpuCW != 0x37f {
			t.Fatalf("xrstor: mxcsr %#x", r.mxcsr)
		}
	}
}
