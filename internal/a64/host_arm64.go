package a64

import (
	"encoding/binary"
	"github.com/adrianliechti/go-unkernel/internal/jitmem"
	"unsafe"
)

// The AArch64 host: what the engine needs from the code generator besides
// translate (translate_arm64.go).

// hostOK says whether the processor has what the translations use: any does.
func hostOK() bool { return true }

// hostState is the generator's part of an Engine.
type hostState struct {
	words []uint32 // of the block being translated
}

// install copies host code to the arena and returns its address.
func (e *Engine) install(w []uint32) uintptr {
	p := e.code[e.pos : e.pos+4*len(w)]
	jitmem.BeginWrite()
	for i, v := range w {
		binary.LittleEndian.PutUint32(p[4*i:], v)
	}
	jitmem.EndWrite(unsafe.Pointer(&p[0]), len(p))
	e.pos += len(p)
	return uintptr(unsafe.Pointer(&p[0]))
}

// emitStubs makes the code that enters and leaves translated code.
func (e *Engine) emitStubs() {
	var a asm
	pairs := func(f func(h1, h2 uint32, off int64), one func(h uint32, off uint32)) {
		// The guest registers that live in host registers: two that
		// follow each other in struct kw_regs move at once.
		var regs []uint32
		for g := uint32(0); g < 31; g++ {
			if gmap[g]&isMem == 0 {
				regs = append(regs, g)
			}
		}
		for i := 0; i < len(regs); i++ {
			if i+1 < len(regs) && regs[i+1] == regs[i]+1 {
				f(uint32(gmap[regs[i]]), uint32(gmap[regs[i+1]]), int64(8*regs[i]))
				i++
			} else {
				one(uint32(gmap[regs[i]]), 8*regs[i])
			}
		}
	}
	// Entry: R0 is the state. The host's link register is all that the
	// caller needs back.
	a.movReg(rSt, 0)
	a.storeSlot(30, slotHostLR)
	a.loadSlot(rT0, slotRegs)
	a.emit(0xd53b4400 | rT1) // mrs x17, fpcr
	a.storeSlot(rT1, slotFPCR)
	a.ldrW(rT2, rT0, regFPCR)
	a.emit(0xeb00001f | rT2<<16 | rT1<<5) // cmp x17, x26
	a.emit(0x54000040)                    // b.eq over the next
	a.emit(0xd51b4400 | rT2)              // msr fpcr, x26
	a.ldrW(rT1, rT0, regFPSR)
	a.emit(0xd51b4420 | rT1) // msr fpsr, x17
	a.ldrW(rT1, rT0, regNZCV)
	a.emit(0xd51b4200 | rT1) // msr nzcv, x17
	for i := uint32(0); i < 32; i += 2 {
		a.ldpQ(i, i+1, rT0, regV+16*int64(i))
	}
	a.ldrX(rSP, rT0, regSP)
	pairs(func(g1, g2 uint32, off int64) { a.ldpX(g1, g2, rT0, off) }, func(g, off uint32) { a.ldrX(g, rT0, off) })
	a.loadSlot(rBudget, slotBudget)
	a.loadSlot(rT1, slotResume)
	a.br(rT1)

	// Exit: rT0 names the exit.
	exit := a.pos()
	a.storeSlot(rT0, slotInfo)
	a.storeSlot(rBudget, slotBudget)
	a.loadSlot(rT1, slotRegs)
	pairs(func(g1, g2 uint32, off int64) { a.stpX(g1, g2, rT1, off) }, func(g, off uint32) { a.strX(g, rT1, off) })
	a.strX(rSP, rT1, regSP)
	for i := uint32(0); i < 32; i += 2 {
		a.stpQ(i, i+1, rT1, regV+16*int64(i))
	}
	a.emit(0xd53b4200 | rT0) // mrs x16, nzcv
	a.strW(rT0, rT1, regNZCV)
	a.emit(0xd53b4420 | rT0) // mrs x16, fpsr
	a.strW(rT0, rT1, regFPSR)
	a.emit(0xd53b4400 | rT0) // mrs x16, fpcr
	a.strW(rT0, rT1, regFPCR)
	a.loadSlot(rT2, slotFPCR)
	a.emit(0xeb00001f | rT2<<16 | rT0<<5) // cmp x16, x26
	a.emit(0x54000040)                    // b.eq over the next
	a.emit(0xd51b4400 | rT2)              // msr fpcr, x26
	a.loadSlot(30, slotHostLR)
	a.emit(0xd65f03c0) // ret

	e.entry = e.install(a.w)
	e.exitCommon = e.entry + 4*uintptr(exit)
	e.stubs = e.pos
}

// reg reads a guest register while translated code is not running.
func (e *Engine) reg(regs []byte, g uint8) uint64 {
	switch {
	case g == 31:
		return binary.LittleEndian.Uint64(regs[regSP:])
	case gmap[g]&isMem != 0:
		return e.st.pre[memSlot(gmap[g])]
	}
	return binary.LittleEndian.Uint64(regs[8*int(g):])
}

// setReg writes a guest register while translated code is not running. 31
// is the zero register.
func (e *Engine) setReg(regs []byte, g uint8, v uint64) {
	switch {
	case g == 31:
	case gmap[g]&isMem != 0:
		e.st.pre[memSlot(gmap[g])] = v
	default:
		binary.LittleEndian.PutUint64(regs[8*int(g):], v)
	}
}

// syncIn takes over the guest registers that translated code keeps in the
// state, and syncOut gives them back.
func (e *Engine) syncIn(regs []byte) {
	for i, g := range memRegs {
		e.st.pre[slotMem0-i] = binary.LittleEndian.Uint64(regs[8*int(g):])
	}
	e.st.pre[slotTPIDR] = binary.LittleEndian.Uint64(regs[regTPIDR:])
}

func (e *Engine) syncOut(regs []byte) {
	for i, g := range memRegs {
		binary.LittleEndian.PutUint64(regs[8*int(g):], e.st.pre[slotMem0-i])
	}
	binary.LittleEndian.PutUint64(regs[regTPIDR:], e.st.pre[slotTPIDR])
}

// patch makes the branch at site go to target.
func (e *Engine) patch(site, target uintptr) {
	i := int(site - e.codeBase)
	jitmem.BeginWrite()
	binary.LittleEndian.PutUint32(e.code[i:], bAbs(site, 0, target))
	jitmem.EndWrite(unsafe.Pointer(&e.code[i]), 4)
}
