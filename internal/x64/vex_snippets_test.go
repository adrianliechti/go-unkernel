//go:build amd64 || arm64

package x64

import (
	"runtime"
	"testing"
)

// Snippets of AVX and AVX2, run as snippet runs them, with every feature
// of x86-64-v3 offered. On an x86-64 host translated code runs the VEX
// instructions themselves; an ARM64 host leaves them to the interpreter,
// and a snippet of nothing else runs on it alone.
func vexSnippet(t *testing.T, src string, event uint64) {
	t.Helper()
	withV3(t)
	snippetsMayInterpret = runtime.GOARCH == "arm64"
	defer func() { snippetsMayInterpret = false }()
	snippet(t, 0, src, false, false, event)
}

// Loads that end in the next page, which may only be read, and a store
// that stays in its page: the interpreter makes the ones that span two.
func TestVEXSnippetAcrossPages(t *testing.T) {
	vexSnippet(t, `
		c5 fe 6f 82 f0 0f 00 00  c5 fe 6f 8a e8 0f 00 00  c5 fc 10 92 f1 07 00 00  c5 fe 7f 9a c0 0f 00 00
		c5 fd fc a2 f8 0f 00 00  c5 fa 6f aa f9 0f 00 00  c5 fa 7e b2 fc 0f 00 00  c4 e2 7d 5a ba f4 0f 00 00`, 0)
}

// A store of 32 bytes whose last ones are in a page that may only be read
// faults before it stores any.
func TestVEXSnippetStoreFault(t *testing.T) {
	vexSnippet(t, `c5 e9 fc cb  c5 fe 7f 9a f0 0f 00 00`, fault)
}

// An instruction of 128 bits clears the upper half of its destination,
// whatever it is.
func TestVEXSnippetUpperZeroing(t *testing.T) {
	vexSnippet(t, `
		c5 e9 fc cb  c5 d8 57 e4  c5 f9 6e e8  c4 e3 c1 22 f3 01  c5 7a 10 02  c4 41 2a 10 cb
		c5 7b 11 62 08  c4 41 79 70 ee 1b  c5 81 71 f0 03`, 0)
}

// SSE keeps the upper halves, VEX does not, VZEROUPPER and VZEROALL clear
// them.
func TestVEXSnippetMixedWithSSE(t *testing.T) {
	vexSnippet(t, `
		66 0f fc ca  c5 f5 fc da  66 0f ef dc  f3 0f 6f 6a 40  c5 d5 eb f3  c5 f8 77
		66 0f d4 f1  c4 e3 fd 00 fe 4e  c5 fc 77  c5 45 74 c6`, 0)
}

// VZEROUPPER in other blocks than the instructions of 256 bits before it,
// which an ARM64 host keeps track of (slotUpper): the first starts with the
// upper half that the last block of the round before left in YMM10, a loop
// writes one again and again, and a block of VEX instructions writes none.
// Each VZEROUPPER is followed by a store of a register it cleared, which
// nothing writes again before.
func TestVEXSnippetUpperAcrossBlocks(t *testing.T) {
	withV3(t)
	snippet(t, 0, `
		c5 f8 77  c5 7e 7f 92 00 01 00 00  c4 e2 7d 78 d9  b9 03 00 00 00
		c5 e5 fc fb  c5 d9 ef e4  ff c9  75 f4
		c5 f8 77  c5 fe 7f 9a 20 01 00 00  c5 fe 7f ba 40 01 00 00  c4 e2 7d 78 e1  c5 d9 ef e4  b9 02 00 00 00
		c5 c9 ef f6  c5 f8 77  c5 fe 7f a2 60 01 00 00  ff c9  75 ed
		48 8d 05 02 00 00 00  ff e0  c4 62 7d 78 d1`, false, false, 0)
}

// The moves that want their operand aligned, and one that is not.
func TestVEXSnippetAligned(t *testing.T) {
	vexSnippet(t, `c5 fc 28 42 20  c5 fd 7f 42 40  c5 fd e7 4a 60  c5 f9 6f 52 10`, 0)
	vexSnippet(t, `c5 f9 6f 52 10  c5 fd 6f 42 10`, gpf)
}

// General registers in VEX instructions, among them ones without a host
// register, as operands and in addresses, and the flags of VPTEST, VTESTPS
// and VPCMPISTRI.
func TestVEXSnippetGeneralRegisters(t *testing.T) {
	vexSnippet(t, `
		c4 c1 79 7e c8  c4 c1 f9 7e d1  c4 c3 79 14 db 05  c5 7c 50 fc  c5 7d d7 f5  c4 c3 c9 22 f3 01
		c4 c3 41 22 ff 02  c4 41 79 c5 c0 03  41 81 e0 ff 00 00 00  c4 41 f9 6e c9  c4 01 35 fe 54 1c 20
		c4 21 7e 6f 1c 02  c4 c3 f9 16 74 24 08 01  c4 e3 79 63 0a 0c  c4 e2 7d 17 ca  0f 94 c0
		c4 e2 7d 0e dc  0f 92 c3`, 0)
}

// Gathers and masked loads and stores, which the interpreter makes on
// either host: indexes and masks from a table in the code.
func TestVEXSnippetGathers(t *testing.T) {
	vexSnippet(t, `
		eb 40
		00 00 00 00  04 00 00 00  00 01 00 00  0c 00 00 00  fc ff ff ff  40 00 00 00  08 00 00 00  f0 07 00 00
		ff ff ff ff  00 00 00 00  ff ff ff ff  ff ff ff ff  00 00 00 00  ff ff ff ff  00 00 00 80  01 00 00 00
		c5 fe 6f 15 b8 ff ff ff  c5 fe 6f 0d d0 ff ff ff  c5 fd 6f d9  c4 e2 75 90 44 92 10  c5 fd 6f cb
		c4 e2 f5 90 64 d2 08  c5 f9 6f cb  c4 62 7d 25 ca  c4 a2 75 93 6c 0a 04  c5 fd 6f cb
		c4 62 f5 92 14 16  c5 fd 6f cb  c4 22 f5 91 1c 4a  c4 e2 65 2c b2 80 00 00 00
		c4 e2 65 2e b2 a0 00 00 00  c4 e2 e1 8c ba e8 0f 00 00  c4 e2 65 8e ba c0 00 00 00
		c4 62 31 2d 82 00 30 00 00  c5 f9 f7 f3`, 0)
}

// A gather whose third element is in no page: the two below it are
// loaded and their elements of the mask cleared when the fault is taken.
func TestVEXSnippetGatherFault(t *testing.T) {
	vexSnippet(t, `
		eb 20
		00 00 00 00 00 00 00 00  10 00 00 00 00 00 00 00  20 00 00 00 00 00 00 00  30 00 00 00 00 00 00 00
		c5 fe 6f 15 d8 ff ff ff  c5 f5 76 c9  c4 e2 f5 91 84 14 e0 00 00 00`, fault)
}

// A masked store whose last element is in a page that may only be read
// stores nothing.
func TestVEXSnippetMaskedStoreFault(t *testing.T) {
	vexSnippet(t, `
		eb 20
		ff ff ff ff  00 00 00 00  00 00 00 00  00 00 00 00  00 00 00 00  00 00 00 00  00 00 00 00  ff ff ff ff
		c5 fe 6f 1d d8 ff ff ff  c4 e2 65 2e b2 f0 0f 00 00`, fault)
}

// XSAVEC, XRSTOR, XSAVE and XSAVEOPT between instructions that translated
// code runs, and what CPUID and XGETBV say.
func TestVEXSnippetXSave(t *testing.T) {
	vexSnippet(t, `
		b8 07 00 00 00  31 d2  48 8d bc 24 00 fc ff ff  48 83 e7 c0  0f c7 27  c5 fd ef c0  c5 f5 74 c9
		0f ae 2f  0f ae 27  c5 f5 d4 d0  0f ae 37  0f ae 2f  0f 01 d0  b8 0d 00 00 00  31 c9  0f a2
		b8 01 00 00 00  0f a2`, 0)
}
