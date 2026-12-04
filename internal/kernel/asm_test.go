//go:build arm64 || amd64

package kernel

import "encoding/binary"

// A small assembler for the modules of the tests.

func leb(v uint64) []byte { return binary.AppendUvarint(nil, v) }

func sleb(v int64) (b []byte) {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v == 0 && c&0x40 == 0 || v == -1 && c&0x40 != 0 {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

func cat(parts ...[]byte) (b []byte) {
	for _, p := range parts {
		b = append(b, p...)
	}
	return
}

func vec(items ...[]byte) []byte { return cat(leb(uint64(len(items))), cat(items...)) }

func section(id byte, content []byte) []byte {
	return cat([]byte{id}, leb(uint64(len(content))), content)
}

func name(s string) []byte { return cat(leb(uint64(len(s))), []byte(s)) }

func sig(params, results []ValType) []byte {
	b := []byte{0x60}
	for _, types := range [][]ValType{params, results} {
		b = binary.AppendUvarint(b, uint64(len(types)))
		for _, t := range types {
			b = append(b, byte(t))
		}
	}
	return b
}

// A tfunc is a function of a test module.
type tfunc struct {
	name            string
	params, results []ValType
	locals          []ValType
	body            []byte // without the final end
}

// A tmod is a test module: one memory of a page, a table of its functions
// in order from entry 1, and imports that all come before the functions.
type tmod struct {
	imports []tfunc // only name, params and results count
	funcs   []tfunc
	globals []uint64 // mutable i64
	data    []byte   // at address 16
	is64    bool     // the memory and the table take 64-bit addresses and indexes
	shared  bool     // the memory is shared, of up to 16 GiB
	passive [][]byte // data segments for memory.init
	start   int      // the function that starts an instance, counted from 1 among funcs
}

func (m tmod) bytes() []byte {
	var types, imports, funcs, exports, codes, elems [][]byte
	for _, f := range append(append([]tfunc{}, m.imports...), m.funcs...) {
		types = append(types, sig(f.params, f.results))
	}
	for i, f := range m.imports {
		imports = append(imports, cat(name("host"), name(f.name), []byte{0}, leb(uint64(i))))
	}
	for i, f := range m.funcs {
		index := uint64(len(m.imports) + i)
		funcs = append(funcs, leb(index))
		exports = append(exports, cat(name(f.name), []byte{0}, leb(index)))
		elems = append(elems, leb(index))
		var locals [][]byte
		for _, t := range f.locals {
			locals = append(locals, []byte{1, byte(t)})
		}
		body := cat(vec(locals...), f.body, []byte{0x0b})
		codes = append(codes, cat(leb(uint64(len(body))), body))
	}
	var globals [][]byte
	for _, g := range m.globals {
		globals = append(globals, cat([]byte{byte(I64), 1, 0x42}, sleb(int64(g)), []byte{0x0b}))
	}
	limits, offset := byte(0), byte(0x41)
	if m.is64 {
		limits, offset = 4, 0x42
	}
	memory := []byte{limits, 1}
	if m.shared {
		memory = cat([]byte{limits | 3, 1}, leb(1<<18))
	}
	out := cat([]byte("\x00asm\x01\x00\x00\x00"),
		section(1, vec(types...)),
		section(2, vec(imports...)),
		section(3, vec(funcs...)),
		section(4, vec(cat([]byte{0x70, limits | 1}, leb(uint64(len(m.funcs)+1)), leb(uint64(len(m.funcs)+1))))),
		section(5, vec(memory)),
		section(6, vec(globals...)),
		section(7, vec(exports...)))
	if m.start != 0 {
		out = cat(out, section(8, leb(uint64(len(m.imports)+m.start-1))))
	}
	out = cat(out, section(9, vec(cat([]byte{0, offset, 1, 0x0b}, vec(elems...)))))
	var datas [][]byte
	if m.data != nil {
		datas = append(datas, cat([]byte{0, offset, 16, 0x0b}, leb(uint64(len(m.data))), m.data))
	}
	for _, d := range m.passive {
		datas = append(datas, cat([]byte{1}, leb(uint64(len(d))), d))
	}
	if m.passive != nil {
		out = cat(out, section(12, leb(uint64(len(datas)))))
	}
	out = cat(out, section(10, vec(codes...)))
	if datas != nil {
		out = cat(out, section(11, vec(datas...)))
	}
	return out
}

// Instructions.
func get(i uint64) []byte  { return cat([]byte{0x20}, leb(i)) }
func set(i uint64) []byte  { return cat([]byte{0x21}, leb(i)) }
func tee(i uint64) []byte  { return cat([]byte{0x22}, leb(i)) }
func i32c(v int32) []byte  { return cat([]byte{0x41}, sleb(int64(v))) }
func i64c(v int64) []byte  { return cat([]byte{0x42}, sleb(v)) }
func call(i uint64) []byte { return cat([]byte{0x10}, leb(i)) }
func br(d uint64) []byte   { return cat([]byte{0x0c}, leb(d)) }
func brIf(d uint64) []byte { return cat([]byte{0x0d}, leb(d)) }
func block(t byte) []byte  { return []byte{0x02, t} }
func loop(t byte) []byte   { return []byte{0x03, t} }
func if_(t byte) []byte    { return []byte{0x04, t} }
func mem(op byte, off uint64) []byte {
	return cat([]byte{op, 0}, leb(off))
}

var (
	else_ = []byte{0x05}
	end   = []byte{0x0b}
	void  = byte(0x40)
)
