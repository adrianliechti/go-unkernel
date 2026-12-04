package kernel

// The atomic accesses of a module whose memory is shared. An x86 processor
// keeps the order of its plain loads and stores, but for a store followed
// by a load of another place: so an atomic load is a load, and whatever
// stores is an instruction that locks, which is also a barrier.
//
// The value that an access stores is in tmpReg, and its address is as a
// plain access has it, unless RAX is needed for the access: RAX may be
// where the address is.
//
// An instance that is alone on its memory needs none of the locks: the
// same instructions without them, and moves where an instruction locks by
// itself.

const atomicScratch = false // the accesses need no register but the machine's own

// atomicAt is the place of an atomic access that leaves RAX alone and
// keeps its value in tmpReg.
func (m *machine) atomicAt(a reg, off uint64) opnd {
	at := m.address(a, off)
	if at.index == uint8(tmpReg) {
		m.ins(0, true, uint8(tmpReg2), at, false, 0x8d) // lea
		return xm(uint8(tmpReg2), 0)
	}
	return at
}

// sized emits an instruction of opcode op for the register r and width
// bytes of memory. The opcode is the one for 16 bits and more: the one for
// a byte is one less.
func (m *machine) sized(lock bool, width int, r reg, at opnd, op ...byte) {
	if lock && !m.alone {
		m.raw(0xf0)
	}
	pre := byte(0)
	switch width {
	case 1:
		op[len(op)-1]--
	case 2:
		pre = 0x66
	}
	m.ins(pre, width == 8, uint8(r), at, width == 1, op...)
}

// narrow sets d to the low width bytes of s.
func (m *machine) narrow(width int, d, s reg) {
	switch width {
	case 1:
		m.ins(0, false, uint8(d), xr(s), true, 0x0f, 0xb6) // movzx
	case 2:
		m.ins(0, false, uint8(d), xr(s), false, 0x0f, 0xb7)
	case 4:
		m.mov(false, d, xr(s))
	default:
		m.mov(true, d, xr(s))
	}
}

func (m *machine) atomicLoad(width int, d, a reg, off uint64) {
	m.load([...]byte{1: 0x2d, 2: 0x2f, 4: 0x28, 8: 0x29}[width], d, a, off)
}

func (m *machine) atomicStore(width int, x, a reg, _ reg, off uint64) {
	at := m.atomicAt(a, off)
	m.mov(true, tmpReg, xr(x))
	if m.alone {
		m.sized(false, width, tmpReg, at, 0x89) // mov
		return
	}
	m.sized(false, width, tmpReg, at, 0x87) // xchg, which locks
}

// loadTo is d = the width bytes at a place.
func (m *machine) loadTo(width int, d reg, at opnd) {
	switch width {
	case 1:
		m.ins(0, false, uint8(d), at, false, 0x0f, 0xb6) // movzx
	case 2:
		m.ins(0, false, uint8(d), at, false, 0x0f, 0xb7)
	default:
		m.ins(0, width == 8, uint8(d), at, false, 0x8b)
	}
}

// rmw is d = the memory's value, which becomes that value op x. op counts
// from add: sub, and, or, xor, and the exchange with x.
func (m *machine) rmw(op, width int, d, a, x, _ reg, off uint64) {
	if m.alone && op >= 2 {
		// d is no register of the access, and takes the memory's value
		// before the store.
		at := m.atomicAt(a, off)
		m.loadTo(width, d, at)
		m.mov(true, tmpReg, xr(x))
		if op < 5 {
			m.alu([...]uint8{2: xAnd, 3: xOr, 4: xXor}[op], true, tmpReg, xr(d))
		}
		m.sized(false, width, tmpReg, at, 0x89) // mov
		return
	}
	switch op {
	case 0, 1, 5:
		at := m.atomicAt(a, off)
		m.mov(true, tmpReg, xr(x))
		switch op {
		case 0:
			m.sized(true, width, tmpReg, at, 0x0f, 0xc1) // lock xadd
		case 1:
			m.ins(0, true, 3, xr(tmpReg), false, 0xf7) // neg
			m.sized(true, width, tmpReg, at, 0x0f, 0xc1)
		default:
			m.sized(false, width, tmpReg, at, 0x87)
		}
		m.narrow(width, d, tmpReg)
		return
	}
	// The others try with a value until the memory still has the one it
	// was computed from, which is in RAX.
	m.ins(0, true, uint8(tmpReg2), m.address(a, off), false, 0x8d) // lea
	at := xm(uint8(tmpReg2), 0)
	m.raw(0x50) // push rax
	operand := xr(x)
	if x == rax {
		operand = xm(rsp, 0)
	}
	m.sized(false, width, rax, at, 0x8b)
	again := m.pos()
	m.mov(true, tmpReg, xr(rax))
	m.alu([...]uint8{2: xAnd, 3: xOr, 4: xXor}[op], true, tmpReg, operand)
	m.sized(true, width, tmpReg, at, 0x0f, 0xb1) // lock cmpxchg
	m.raw(0x75, byte(again-m.pos()-2))           // jne
	m.narrow(width, tmpReg, rax)
	m.raw(0x58) // pop rax
	m.mov(true, d, xr(tmpReg))
}

// cmpxchg is d = the memory's value, which becomes y if it is x.
func (m *machine) cmpxchg(width int, d, a, x, y, _ reg, off uint64) {
	m.ins(0, true, uint8(tmpReg2), m.address(a, off), false, 0x8d) // lea
	m.raw(0x50)                                                    // push rax
	m.mov(true, tmpReg, xr(y))
	m.mov(true, rax, xr(x))
	m.sized(true, width, tmpReg, xm(uint8(tmpReg2), 0), 0x0f, 0xb1) // lock cmpxchg
	m.narrow(width, tmpReg, rax)
	m.raw(0x58) // pop rax
	m.mov(true, d, xr(tmpReg))
}

// fence is a barrier between the stores before it and the loads after it.
func (m *machine) fence() {
	if !m.alone {
		m.raw(0xf0, 0x83, 0x0c, 0x24, 0x00) // lock or dword [rsp], 0
	}
}
