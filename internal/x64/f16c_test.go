package x64

import "testing"

func TestF16CWiden(t *testing.T) {
	var c CPU
	for h := uint64(0); h < 1<<16; h++ {
		var want uint64
		var status uint32
		if h&0x7c00 == 0x7c00 {
			want = (h&0x8000)<<16 | 0x7f800000 | (h&0x3ff)<<13
			if h&0x3ff != 0 {
				want |= 1 << 22
				if h&0x200 == 0 {
					status = invalidFlag
				}
			}
		} else {
			want = singleFormat.encode(halfFormat.value(h))
		}
		if got, flags := c.fromHalf(h); got != want || flags != status {
			t.Fatalf("widen %#04x: got %#08x flags %#x, want %#08x flags %#x", h, got, flags, want, status)
		}
	}
}

func TestF16CNarrowRounding(t *testing.T) {
	c := CPU{r: &registers{mxcsr: 0x1f80}}
	// Even and odd ties, their immediate neighbors, and a carry to the
	// next exponent. Include the exponents on either side of the fast path.
	for exp := uint64(112); exp <= 143; exp++ {
		for _, frac := range [...]uint64{0, 0xfff, 0x1000, 0x1001, 0x2fff, 0x3000, 0x3001, 0x7fe000, 0x7fffff} {
			for _, sign := range [...]uint64{0, 1 << 31} {
				single := sign | exp<<23 | frac
				exact := singleFormat.value(single)
				for mode := range uint32(4) {
					want, status := roundExact(exact, halfFormat, mode, 0x3f, false)
					if got, flags := c.toHalf(single, mode); got != want || flags != status {
						t.Fatalf("narrow %#08x mode %d: got %#04x flags %#x, want %#04x flags %#x", single, mode, got, flags, want, status)
					}
				}
			}
		}
	}
}
