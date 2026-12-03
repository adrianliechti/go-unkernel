package x64

import "testing"

func TestLoadSegment(t *testing.T) {
	const (
		user32CS = gdtUser32CS<<3 | 3
		userDS   = gdtUserDS<<3 | 3
		userCS   = gdtUserCS<<3 | 3
		tls0     = gdtTLS<<3 | 3
		tls1     = (gdtTLS+1)<<3 | 3
	)
	setup := func() *registers {
		r := &registers{}
		// A 32-bit data segment of pages at 0x1000, and a missing one.
		r.tlsBase[0], r.tlsLimit[0], r.tlsFlags[0] = 0x1000, 0xfffff, tlsInstalled|tlsSeg32|tlsPages|tlsUseable
		r.tlsBase[1], r.tlsLimit[1], r.tlsFlags[1] = 0x2000, 0x10, tlsInstalled|tlsNotPresent
		r.tlsFlags[2] = tlsInstalled | 2<<1 | tlsSeg32 | tlsReadExec // execute-only code
		return r
	}
	for _, c := range []struct {
		name     string
		seg      uint32
		sel      uint16
		want     uint64
		check    func(r *registers) bool
		describe string
	}{
		{"ds", segDS, userDS, 0, func(r *registers) bool {
			return r.ds == userDS && r.segLimit[segDS] == 0xffffffff && r.segAttr[segDS] == 0xcff300
		}, "flat data"},
		{"cs64", segCS, userCS, 0, func(r *registers) bool { return r.cs == userCS && r.compat == 0 }, "64-bit code"},
		{"cs32", segCS, user32CS, 0, func(r *registers) bool { return r.cs == user32CS && r.compat == 1 }, "compatibility mode"},
		{"es null", segES, 0, 0, func(r *registers) bool { return r.es == 0 && r.segAttr[segES] == 0 }, "null selector"},
		{"ss null", segSS, 0, vectorGP << 32, nil, ""},
		{"cs data", segCS, userDS, vectorGP<<32 | userDS&^3, nil, ""},
		{"cs rpl0", segCS, userCS &^ 3, vectorGP<<32 | userCS&^3, nil, ""},
		{"ss code", segSS, userCS, vectorGP<<32 | userCS&^3, nil, ""},
		{"ldt", segDS, 4 | 3, vectorGP<<32 | 4, nil, ""},
		{"unknown", segDS, 7<<3 | 3, vectorGP<<32 | 7<<3, nil, ""},
		{"bad register", 6, userDS, vectorGP << 32, nil, ""},
		{"fs tls", segFS, tls0, 0, func(r *registers) bool {
			return r.fs == tls0 && r.fsBase == 0x1000 && r.segLimit[segFS] == 0xffffffff && r.segAttr[segFS] == 0xd0f300
		}, "TLS data in pages"},
		{"gs missing", segGS, tls1, vectorNP<<32 | tls1&^3, nil, ""},
		{"ss missing", segSS, tls1, vectorSS<<32 | tls1&^3, nil, ""},
		{"ds tls code", segDS, (gdtTLS+2)<<3 | 3, vectorGP<<32 | (gdtTLS+2)<<3, nil, ""},
	} {
		r := setup()
		if got := loadSegment(r, c.seg, c.sel); got != c.want {
			t.Errorf("%s: got %#x, want %#x", c.name, got, c.want)
		} else if c.check != nil && !c.check(r) {
			t.Errorf("%s: wrong state for %s: %+v", c.name, c.describe, r)
		}
	}
	// A TLS entry that set_thread_area never filled.
	r := setup()
	r.tlsFlags[0] = 0
	if got := loadSegment(r, segFS, tls0); got != vectorGP<<32|tls0&^3 {
		t.Errorf("empty TLS entry: got %#x", got)
	}
}
