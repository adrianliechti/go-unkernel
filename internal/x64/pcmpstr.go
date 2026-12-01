package x64

import (
	"math/bits"

	x "golang.org/x/arch/x86/x86asm"
)

// SSE4.2 packed string comparisons treat invalid elements differently in
// each aggregation mode. Polarity and output selection operate on the result.
func (c *CPU) pcmpstr() bool {
	i := c.inst
	a, _ := c.getVector(i.Args[0], 16)
	b, ok := c.getVector(i.Args[1], 16)
	if !ok {
		return c.event != running
	}
	control := int(c.read(i.Args[2], 1))
	n := 1 + control&1
	count := 16 / n
	var left, right [16]int64
	for j := range count {
		l, r := lane(a[j*n:], n), lane(b[j*n:], n)
		left[j], right[j] = int64(l), int64(r)
		if control&2 != 0 {
			left[j], right[j] = signed(l, n), signed(r, n)
		}
	}
	na, nb := count, count
	if i.Op == x.PCMPESTRI || i.Op == x.PCMPESTRM {
		length := func(reg uint64) int {
			v := int64(int32(reg))
			if i.DataSize == 64 {
				v = int64(reg)
			}
			if v <= -int64(count) || v >= int64(count) {
				return count
			}
			return int(max(v, -v))
		}
		na, nb = length(c.r.gpr[0]), length(c.r.gpr[2])
	} else {
		for na = 0; na < count && left[na] != 0; na++ {
		}
		for nb = 0; nb < count && right[nb] != 0; nb++ {
		}
	}
	var matches uint32
	for j := range count {
		match := false
		switch (control >> 2) & 3 {
		case 0: // equal any
			for k := 0; j < nb && k < na; k++ {
				if left[k] == right[j] {
					match = true
					break
				}
			}
		case 1: // inclusive pairs of range endpoints
			for k := 0; j < nb && k+1 < na; k += 2 {
				if left[k] <= right[j] && right[j] <= left[k+1] {
					match = true
					break
				}
			}
		case 2: // equal each, including two invalid elements
			match = (j >= na && j >= nb) || (j < na && j < nb && left[j] == right[j])
		case 3: // equal ordered, including a partial match at the vector boundary
			match = true
			for k := 0; k < na && j+k < count; k++ {
				if j+k >= nb || left[k] != right[j+k] {
					match = false
					break
				}
			}
		}
		if match {
			matches |= 1 << j
		}
	}
	switch (control >> 4) & 3 {
	case 1:
		matches ^= (1 << count) - 1
	case 3:
		matches ^= (1 << nb) - 1
	}
	c.r.flags = c.r.flags&^arithmeticFlags | flag(matches != 0, cf) |
		flag(na < count, sf) | flag(nb < count, zf) | flag(matches&1 != 0, of)
	if i.Op == x.PCMPESTRI || i.Op == x.PCMPISTRI {
		index := count
		if matches != 0 {
			index = bits.TrailingZeros32(matches)
			if control&64 != 0 {
				index = bits.Len32(matches) - 1
			}
		}
		return c.write(x.ECX, 4, uint64(index))
	}
	var result vector
	if control&64 == 0 {
		le.PutUint16(result[:], uint16(matches))
	} else {
		for j := range count {
			setLane(result[j*n:], n, flag(matches&(1<<j) != 0, mask(n)))
		}
	}
	return c.putVector(x.X0, result, 16)
}
