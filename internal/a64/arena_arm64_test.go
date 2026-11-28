package a64

import (
	"encoding/binary"
	"github.com/adrianliechti/go-unkernel/internal/jitmem"
	"testing"
	"unsafe"
)

func TestArena(t *testing.T) {
	code, err := jitmem.Map(1 << 16)
	if err != nil {
		t.Fatal(err)
	}
	defer jitmem.Unmap(code)
	var cell [2]uint64
	for i := range 3 {
		// ldr x1, [x0]; add x1, x1, #i+1; str x1, [x0, #8]; ret
		jitmem.BeginWrite()
		for j, w := range []uint32{0xf9400001, 0x91000021 | uint32(i+1)<<10, 0xf9000401, 0xd65f03c0} {
			binary.LittleEndian.PutUint32(code[4*j:], w)
		}
		jitmem.EndWrite(unsafe.Pointer(&code[0]), 16)
		cell[0] = 40
		enter(uintptr(unsafe.Pointer(&code[0])), uintptr(unsafe.Pointer(&cell)))
		if cell[1] != 41+uint64(i) {
			t.Fatalf("round %d: got %d", i, cell[1])
		}
	}
}

func BenchmarkEnter(b *testing.B) {
	code, _ := jitmem.Map(1 << 16)
	defer jitmem.Unmap(code)
	jitmem.BeginWrite()
	binary.LittleEndian.PutUint32(code, 0xd65f03c0)
	jitmem.EndWrite(unsafe.Pointer(&code[0]), 4)
	for b.Loop() {
		enter(uintptr(unsafe.Pointer(&code[0])), 0)
	}
}

func BenchmarkPatch(b *testing.B) {
	code, _ := jitmem.Map(1 << 16)
	defer jitmem.Unmap(code)
	for b.Loop() {
		jitmem.BeginWrite()
		binary.LittleEndian.PutUint32(code, 0xd65f03c0)
		jitmem.EndWrite(unsafe.Pointer(&code[0]), 4)
	}
}
