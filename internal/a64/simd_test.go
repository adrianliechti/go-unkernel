//go:build arm64 || amd64

package a64

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/bits"
	"testing"
)

// A v128 is a V register: its bytes from the lowest up.
type v128 [16]byte

func halves(lo, hi uint64) (v v128) {
	binary.LittleEndian.PutUint64(v[:], lo)
	binary.LittleEndian.PutUint64(v[8:], hi)
	return
}

func (v v128) lo() uint64     { return binary.LittleEndian.Uint64(v[:]) }
func (v v128) hi() uint64     { return binary.LittleEndian.Uint64(v[8:]) }
func (v v128) s(i int) uint32 { return binary.LittleEndian.Uint32(v[4*i:]) }
func (v v128) h(i int) uint16 { return binary.LittleEndian.Uint16(v[2*i:]) }
func (v v128) low() v128      { return halves(v.lo(), 0) }
func words(s ...uint32) v128 {
	return halves(uint64(s[1])<<32|uint64(s[0]), uint64(s[3])<<32|uint64(s[2]))
}
func ror64(x uint64, n int) uint64 { return bits.RotateLeft64(x, -n) }

// TestVectorInstructions runs, one after the other, the AdvSIMD, SHA-512,
// SHA-3 and checksum instructions that an x86-64 host has to work out, and
// compares each result with what the architecture says it is. On an AArch64
// host the processor runs them itself, which checks the expectations.
func TestVectorInstructions(t *testing.T) {
	d := halves(0x0123456789abcdef, 0xfedcba9876543210)      // what v0 has before each instruction
	n := halves(0x8f1e2d3c4b5a6978, 0x1122334455667788)      // v1
	m := halves(0xdeadbeefcafef00d, 0x0f1e2d3c4b5a6987)      // v2
	a := halves(^n.lo(), 0x7700ff0012345678)                 // v3: its low half shares no bit with v1's
	x1, x2 := uint64(0xa1b2c3d4e5f60718), uint64(0x9d8c7b6a) // x2 is the checksum so far

	big := func(x uint64, r1, r2, r3 int) uint64 { return ror64(x, r1) ^ ror64(x, r2) ^ ror64(x, r3) }
	small := func(x uint64, r1, r2, shift int) uint64 { return ror64(x, r1) ^ ror64(x, r2) ^ x>>shift }
	crc := func(table *crc32.Table, bytes int) v128 {
		var data [8]byte
		binary.LittleEndian.PutUint64(data[:], x1)
		return halves(uint64(^crc32.Update(^uint32(x2), table, data[:bytes])), 0)
	}
	castagnoli := crc32.MakeTable(crc32.Castagnoli)
	bytewise := func(f func(i int) byte) (v v128) {
		for i := range v {
			v[i] = f(i)
		}
		return
	}
	both := append(n[:], m[:]...) // v1 and then v2

	type test struct {
		name string
		inst uint32
		want v128
	}
	const rn, rm, ra = 1 << 5, 2 << 16, 3 << 10
	const sum = 1<<16 | 2<<5 // w0 from the checksum in w2 and x1
	tests := []test{
		{"rev16 x0, x1", 0xdac00400 | rn, halves(x1>>8&0x00ff00ff00ff00ff|x1<<8&0xff00ff00ff00ff00, 0)},
		{"crc32b", 0x1ac04000 | sum, crc(crc32.IEEETable, 1)},
		{"crc32h", 0x1ac04400 | sum, crc(crc32.IEEETable, 2)},
		{"crc32w", 0x1ac04800 | sum, crc(crc32.IEEETable, 4)},
		{"crc32x", 0x9ac04c00 | sum, crc(crc32.IEEETable, 8)},
		{"crc32cb", 0x1ac05000 | sum, crc(castagnoli, 1)},
		{"crc32cx", 0x9ac05c00 | sum, crc(castagnoli, 8)},

		{"cnt v0.16b, v1.16b", 0x4e205800 | rn, bytewise(func(i int) byte { return byte(bits.OnesCount8(n[i])) })},
		{"cnt v0.8b, v1.8b", 0x0e205800 | rn, bytewise(func(i int) byte { return byte(bits.OnesCount8(n[i])) }).low()},
		{"ext v0.16b, v1.16b, v2.16b, #5", 0x6e000000 | rm | 5<<11 | rn, bytewise(func(i int) byte { return both[i+5] })},
		{"ext v0.16b, v1.16b, v2.16b, #0", 0x6e000000 | rm | rn, n},
		{"ext v0.8b, v1.8b, v2.8b, #3", 0x2e000000 | rm | 3<<11 | rn, bytewise(func(i int) byte { return append(n[:8:8], m[:8]...)[(i+3)%16] }).low()},
		{"mul v0.4s, v1.4s, v2.s[3]", 0x4f808000 | 1<<21 | rm | 1<<11 | rn,
			words(n.s(0)*m.s(3), n.s(1)*m.s(3), n.s(2)*m.s(3), n.s(3)*m.s(3))},
		{"mla v0.4s, v1.4s, v2.s[1]", 0x6f800000 | 1<<21 | rm | rn,
			words(d.s(0)+n.s(0)*m.s(1), d.s(1)+n.s(1)*m.s(1), d.s(2)+n.s(2)*m.s(1), d.s(3)+n.s(3)*m.s(1))},
		{"mls v0.2s, v1.2s, v2.s[2]", 0x2f804000 | rm | 1<<11 | rn,
			words(d.s(0)-n.s(0)*m.s(2), d.s(1)-n.s(1)*m.s(2), 0, 0)},
		{"mul v0.8h, v1.8h, v2.h[5]", 0x4f408000 | 1<<20 | rm | 1<<11 | rn, func() (v v128) {
			for i := range 8 {
				binary.LittleEndian.PutUint16(v[2*i:], n.h(i)*m.h(5))
			}
			return
		}()},
		{"addp v0.16b, v1.16b, v2.16b", 0x4e20bc00 | rm | rn, bytewise(func(i int) byte { return both[2*i] + both[2*i+1] })},
		{"addp v0.8b, v1.8b, v2.8b", 0x0e20bc00 | rm | rn, bytewise(func(i int) byte {
			pairs := append(n[:8:8], m[:8]...)
			return pairs[2*i%16] + pairs[(2*i+1)%16]
		}).low()},
		{"addp v0.2d, v1.2d, v2.2d", 0x4ee0bc00 | rm | rn, halves(n.lo()+n.hi(), m.lo()+m.hi())},
		{"umaxp v0.4s, v1.4s, v2.4s", 0x6ea0a400 | rm | rn,
			words(max(n.s(0), n.s(1)), max(n.s(2), n.s(3)), max(m.s(0), m.s(1)), max(m.s(2), m.s(3)))},
		{"sminp v0.2s, v1.2s, v2.2s", 0x0ea0ac00 | rm | rn,
			words(uint32(min(int32(n.s(0)), int32(n.s(1)))), uint32(min(int32(m.s(0)), int32(m.s(1)))), 0, 0)},
		{"cmtst v0.2d, v1.2d, v3.2d", 0x4ee08c00 | 3<<16 | rn, halves(0, ^uint64(0))},
		{"uzp1 v0.4s, v1.4s, v2.4s", 0x4e801800 | rm | rn, words(n.s(0), n.s(2), m.s(0), m.s(2))},
		{"uzp2 v0.4s, v1.4s, v2.4s", 0x4e805800 | rm | rn, words(n.s(1), n.s(3), m.s(1), m.s(3))},
		{"uzp2 v0.2s, v1.2s, v2.2s", 0x0e805800 | rm | rn, words(n.s(1), m.s(1), 0, 0)},
		{"uzp1 v0.2d, v1.2d, v2.2d", 0x4ec01800 | rm | rn, halves(n.lo(), m.lo())},
		{"add d0, d1, d2", 0x5ee08400 | rm | rn, halves(n.lo()+m.lo(), 0)},
		{"sub d0, d1, d2", 0x7ee08400 | rm | rn, halves(n.lo()-m.lo(), 0)},
		{"addp d0, v1.2d", 0x5ef1b800 | rn, halves(n.lo()+n.hi(), 0)},
		{"shl d0, d1, #34", 0x5f405400 | 34<<16 | rn, halves(n.lo()<<34, 0)},
		{"ushr d0, d1, #13", 0x7f400400 | (64-13)<<16 | rn, halves(n.lo()>>13, 0)},
		{"sshr d0, d1, #64", 0x5f400400 | rn, halves(^uint64(0), 0)},
		{"bic v0.8h, #0xab, lsl #8", 0x6f00b400 | 5<<16 | 0x0b<<5, halves(d.lo()&^0xab00ab00ab00ab00, d.hi()&^0xab00ab00ab00ab00)},
		{"orr v0.2s, #0x5a, lsl #16", 0x0f005400 | 2<<16 | 0x1a<<5, halves(d.lo()|0x005a0000005a0000, 0)},
		{"frintn d0, d5", 0x1e644000 | 5<<5, halves(math.Float64bits(2), 0)},
		{"frintp d0, d5", 0x1e64c000 | 5<<5, halves(math.Float64bits(3), 0)},
		{"frintm d0, d6", 0x1e654000 | 6<<5, halves(math.Float64bits(-3), 0)},
		{"frintz d0, d6", 0x1e65c000 | 6<<5, halves(math.Float64bits(-2), 0)},
	}
	if hostSHA512 {
		// Two rounds of SHA-512, as the architecture puts them: the
		// first instruction makes the new E and the second the new A.
		t1 := (m.hi()&n.lo() ^ ^m.hi()&n.hi()) + big(m.hi(), 14, 18, 41) + d.hi()
		e := t1 + m.lo()
		h := halves((e&m.hi()^^e&n.lo())+big(e, 14, 18, 41)+d.lo(), t1)
		maj := func(x, y, z uint64) uint64 { return x&y ^ x&z ^ y&z }
		t2 := maj(n.lo(), m.hi(), m.lo()) + big(m.lo(), 28, 34, 39) + d.hi()
		h2 := halves(maj(t2, m.lo(), m.hi())+big(t2, 28, 34, 39)+d.lo(), t2)
		tests = append(tests,
			test{"sha512h q0, q1, v2.2d", 0xce608000 | rm | rn, h},
			test{"sha512h2 q0, q1, v2.2d", 0xce608400 | rm | rn, h2},
			test{"sha512su1 v0.2d, v1.2d, v2.2d", 0xce608800 | rm | rn,
				halves(d.lo()+small(n.lo(), 19, 61, 6)+m.lo(), d.hi()+small(n.hi(), 19, 61, 6)+m.hi())},
			test{"sha512su0 v0.2d, v1.2d", 0xcec08000 | rn,
				halves(d.lo()+small(d.hi(), 1, 8, 7), d.hi()+small(n.lo(), 1, 8, 7))},
			test{"eor3 v0.16b, v1.16b, v2.16b, v3.16b", 0xce000000 | rm | ra | rn, halves(n.lo()^m.lo()^a.lo(), n.hi()^m.hi()^a.hi())},
			test{"bcax v0.16b, v1.16b, v2.16b, v3.16b", 0xce200000 | rm | ra | rn, halves(n.lo()^m.lo()&^a.lo(), n.hi()^m.hi()&^a.hi())},
			test{"rax1 v0.2d, v1.2d, v2.2d", 0xce608c00 | rm | rn, halves(n.lo()^ror64(m.lo(), 63), n.hi()^ror64(m.hi(), 63))},
			test{"xar v0.2d, v1.2d, v2.2d, #17", 0xce800000 | rm | 17<<10 | rn, halves(ror64(n.lo()^m.lo(), 17), ror64(n.hi()^m.hi(), 17))},
		)
	}

	mc := newMachine(t)
	for i, v := range []v128{d, n, m, a, d, halves(math.Float64bits(2.5), 0), halves(math.Float64bits(-2.75), 0)} {
		copy(mc.ram[testRegs+regV+16*i:], v[:])
	}
	mc.setReg(1, x1)
	mc.setReg(2, x2)
	mc.setReg(9, dataVA)
	var code []uint32
	for _, c := range tests {
		code = append(code, 0x4ea41c80) // mov v0.16b, v4.16b
		if c.inst>>24&0x1f == 0x1a {    // the result is x0
			code = append(code, c.inst, 0xf8010520) // str x0, [x9], #16
			continue
		}
		code = append(code, c.inst, 0x3c810520) // str q0, [x9], #16
	}
	mc.run(append(code, svc)...)
	results := mc.ram[mc.phys(dataVA):]
	for i, c := range tests {
		if got := v128(results[16*i:][:16]); got != c.want {
			t.Errorf("%s: %x, want %x", c.name, got, c.want)
		}
	}
	if left := mc.e.Stats.Why[0]; left != 0 {
		t.Errorf("%d instructions were left to the reference", left)
	}
}
