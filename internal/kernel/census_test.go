package kernel

import (
	"fmt"
	"os"
	"sort"
	"testing"
)

// TestCensus prints which instructions the bundled kernel uses, if
// WASM_CENSUS is set: what a compiler for it has to cover.
func TestCensus(t *testing.T) {
	if os.Getenv("WASM_CENSUS") == "" {
		t.Skip("WASM_CENSUS is not set")
	}
	b, err := os.ReadFile("../../bundle/roomette.wasm")
	if err != nil {
		t.Fatal(err)
	}
	m, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("types %d, imports %d (%d functions, %d globals), functions %d, tables %v, memories %v, globals %d, exports %d, start %d, elems %d, datas %d\n",
		len(m.Types), len(m.Imports), m.ImportedFuncs, m.ImportedGlobals, len(m.Funcs), m.Tables, m.Mems, len(m.Globals), len(m.Exports), m.Start, len(m.Elems), len(m.Datas))
	for i, e := range m.Elems {
		fmt.Printf("elem %d: passive %v, offset %+v, %d functions\n", i, e.Passive, e.Offset, len(e.Funcs))
	}
	passive := 0
	for _, d := range m.Datas {
		if d.Passive {
			passive++
		}
	}
	fmt.Printf("passive data segments: %d\n", passive)
	count := map[int]int{}
	maxLocals, maxParams, maxResults, maxDepth, multiBlock := 0, 0, 0, 0, 0
	for _, ft := range m.Types {
		maxParams, maxResults = max(maxParams, len(ft.Params)), max(maxResults, len(ft.Results))
	}
	floatFuncs := 0
	for i, c := range m.Codes {
		maxLocals = max(maxLocals, len(c.Locals))
		r := &reader{b: c.Body}
		depth, float := 0, false
		for r.p < len(r.b) && r.err == nil {
			op := int(r.byte())
			switch {
			case op == 0x02 || op == 0x03 || op == 0x04:
				depth++
				maxDepth = max(maxDepth, depth)
				if bt := r.s64(); bt >= 0 {
					multiBlock++
				}
			case op == 0x0b:
				depth--
			case op == 0x0c || op == 0x0d || op == 0x10 || op >= 0x20 && op <= 0x24 || op == 0xd2:
				r.u32()
			case op == 0x0e:
				for range r.u32() + 1 {
					r.u32()
				}
			case op == 0x11:
				r.u32()
				r.u32()
			case op == 0x1c:
				for range r.u32() {
					r.byte()
				}
			case op == 0x25 || op == 0x26:
				r.u32()
			case op >= 0x28 && op <= 0x3e:
				r.u32()
				r.u32()
			case op == 0x3f || op == 0x40:
				r.byte()
			case op == 0x41 || op == 0x42:
				r.s64()
			case op == 0x43:
				r.bytes(4)
				float = true
			case op == 0x44:
				r.bytes(8)
				float = true
			case op == 0xd0:
				r.byte()
			case op == 0xfc:
				sub := int(r.u32())
				op = 0xfc00 | sub
				switch sub {
				case 8:
					r.u32()
					r.byte()
				case 9, 13:
					r.u32()
				case 10:
					r.byte()
					r.byte()
				case 11:
					r.byte()
				case 12, 14:
					r.u32()
					r.u32()
				case 15, 16, 17:
					r.u32()
				}
			case op == 0xfe:
				// Atomic accesses, which a kernel for several CPUs has:
				// a fence, or an access with its alignment and offset.
				sub := int(r.u32())
				op = 0xfe00 | sub
				if sub == 3 {
					r.byte()
				} else {
					r.u32()
					r.u32()
				}
			case op >= 0xfd:
				t.Fatalf("function %d: prefix %#x", i, op)
			}
			if op >= 0x8b && op <= 0xa6 || op >= 0xb2 && op <= 0xbf && op != 0xbd {
				float = true
			}
			count[op]++
		}
		if r.err != nil {
			t.Fatalf("function %d: %v", i, r.err)
		}
		if float {
			floatFuncs++
		}
	}
	fmt.Printf("most locals %d, params %d, results %d, block depth %d, blocks with a type index %d, functions with floats %d\n", maxLocals, maxParams, maxResults, maxDepth, multiBlock, floatFuncs)
	var ops []int
	total := 0
	for op, n := range count {
		ops = append(ops, op)
		total += n
	}
	sort.Slice(ops, func(i, j int) bool { return count[ops[i]] > count[ops[j]] })
	fmt.Printf("%d instructions, %d different:\n", total, len(ops))
	for i, op := range ops {
		fmt.Printf("%04x:%-8d", op, count[op])
		if i%8 == 7 {
			fmt.Println()
		}
	}
	fmt.Println()
	var missing []string
	for op := 0; op <= 0xc4; op++ {
		if count[op] == 0 {
			missing = append(missing, fmt.Sprintf("%02x", op))
		}
	}
	fmt.Println("not used below c5:", missing)
}
