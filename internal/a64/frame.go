package a64

// Offsets in struct kw_cpu and struct kw_regs (kw_emu.h).
const (
	cpuPhysBase = 0
	cpuPGD      = 8
	cpuBudget   = 24
	cpuICount   = 32

	regSP     = 248
	regPC     = 256
	regNZCV   = 264
	regFPCR   = 268
	regFPSR   = 272
	regPSTATE = 276
	regTPIDR  = 280
	regV      = 288
)

// Events of kw_run (enum kw_event_kind) that the engine reports itself, and
// where struct kw_cpu keeps the last event's details.
const (
	evBudget  = 0
	evSyscall = 1
	evFault   = 2
	cpuEvent  = 40

	accessRead  = 0
	accessWrite = 1
)

// noPage is no page: of the exclusive monitor, and of the translators' tables.
const noPage = ^uint64(0)

// exclKey is what the monitor holds for size bytes at va.
func exclKey(va uint64, size uint8) uint64 {
	switch size {
	case 2:
		return va | 1<<60
	case 4:
		return va | 1<<61
	case 8:
		return va | 3<<60
	}
	return va
}
