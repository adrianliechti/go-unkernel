package x64

import x "golang.org/x/arch/x86/x86asm"

// Most of what translated code does besides the guest's own work is to
// look an address up in the table of pages, once for every access. Code
// reaches much of its memory through a register that it does not change
// for a while, a function's frame through the stack pointer, say, or the
// fields of one structure: a group is such accesses of a block, whose
// addresses lie close together. The first of them (the leader) looks up
// the page for all of them at once, and keeps in one of the state's
// places how the host has it; the others take it from there.
//
// The leader's look fails where the bytes that the group reaches are not
// all in one page that the table has: then the rest of the block runs
// from a second copy of its code, in which every access looks for
// itself.

const (
	// maxSpan is the most bytes that the accesses of one group reach:
	// the more, the more often a group's bytes are in two pages, and its
	// block runs the slow copy.
	maxSpan = 1024
	// groupSlots is how many groups may be open at once.
	groupSlots = 4
)

// A group is accesses of a block through base, unchanged between them.
// From base+low to base+high are all the bytes that they reach.
type group struct {
	base      int
	low, high int64
	write     bool
	first     int // the leader
	last      int
	slot      int // of the groupSlots
	members   int
}

// An access is what a translator says of an instruction's memory operand:
// whether it may be in a group, and the bytes that it reaches.
type access struct {
	ok    bool
	size  int
	write bool
}

// planGroups finds the groups of a block of n instructions. inst says what
// instruction i is, and acc what the translator does with its memory
// operand. in has a place for each instruction, and says the group that its
// access is in, or -1.
func planGroups(n int, inst func(int) *x.Inst, acc func(int) access, in []int8, groups []group) []group {
	groups = groups[:0]
	var open [16]int         // the group of each register, +1
	var free [groupSlots]int // the first instruction that may have the place
	end := func(g int) {
		gr := &groups[g]
		free[gr.slot] = gr.last + 1
		open[gr.base] = 0
	}
	for i := range n {
		in[i] = -1
		i0 := inst(i)
		if base, disp, ok := groupable(i0); ok {
			if a := acc(i); a.ok && a.size > 0 && a.size <= maxSpan {
				lo, hi := disp, disp+int64(a.size)
				if g := open[base] - 1; g >= 0 {
					gr := &groups[g]
					if l, h := min(gr.low, lo), max(gr.high, hi); h-l <= maxSpan {
						gr.low, gr.high, gr.last = l, h, i
						gr.write = gr.write || a.write
						gr.members++
						in[i] = int8(g)
					} else {
						end(g)
					}
				}
				if in[i] < 0 {
					// The leader of a new group, if a place is free.
					for s := range free {
						if free[s] <= i {
							groups = append(groups, group{base: base, low: lo, high: hi, write: a.write,
								first: i, last: i, slot: s, members: 1})
							open[base] = len(groups)
							in[i] = int8(len(groups) - 1)
							free[s] = n
							break
						}
					}
				}
			}
		}
		for g := range open {
			if open[g] != 0 && clobbers(i0, g) {
				end(open[g] - 1)
			}
		}
	}
	// A group of one access gains nothing.
	for i := range n {
		if g := in[i]; g >= 0 && groups[g].members < 2 {
			in[i] = -1
		}
	}
	return groups
}

// groupable reports whether the memory operand of i may be in a group: an
// access of i's own (not of the stack's, not of a string's) at a
// 64-bit register plus a displacement.
func groupable(i *x.Inst) (base int, disp int64, ok bool) {
	switch i.Op {
	case x.LEA, x.NOP, x.PUSH, x.POP, x.CALL, x.RET, x.JMP, x.LEAVE, x.ENTER, x.XLATB,
		x.CLFLUSH, x.PREFETCHT0, x.PREFETCHT1, x.PREFETCHT2, x.PREFETCHNTA, x.PREFETCHW,
		x.LDMXCSR, x.STMXCSR, x.CMPXCHG8B, x.CMPXCHG16B,
		x.MOVSB, x.MOVSW, x.MOVSD, x.MOVSQ, x.STOSB, x.STOSW, x.STOSD, x.STOSQ,
		x.LODSB, x.LODSW, x.LODSD, x.LODSQ, x.CMPSB, x.CMPSW, x.CMPSD, x.CMPSQ,
		x.SCASB, x.SCASW, x.SCASD, x.SCASQ:
		return 0, 0, false
	}
	var m x.Mem
	found := false
	for _, a := range i.Args {
		if a == nil {
			break
		}
		if mm, isMem := a.(x.Mem); isMem {
			if found {
				return 0, 0, false
			}
			m, found = mm, true
		}
	}
	if !found || i.AddrSize != 64 || m.Index != 0 || m.Segment == x.FS || m.Segment == x.GS ||
		m.Base < x.RAX || m.Base > x.R15 {
		return 0, 0, false
	}
	return int(m.Base - x.RAX), m.Disp, true
}

// clobbers reports whether instruction i may change general register g.
func clobbers(i *x.Inst, g int) bool {
	switch i.Op {
	case x.MUL, x.IMUL, x.DIV, x.IDIV, x.CWD, x.CDQ, x.CQO, x.CBW, x.CWDE, x.CDQE,
		x.MOVSB, x.MOVSW, x.MOVSD, x.MOVSQ, x.STOSB, x.STOSW, x.STOSD, x.STOSQ,
		x.LODSB, x.LODSW, x.LODSD, x.LODSQ, x.CMPSB, x.CMPSW, x.CMPSD, x.CMPSQ,
		x.SCASB, x.SCASW, x.SCASD, x.SCASQ, x.INSB, x.INSW, x.INSD, x.OUTSB, x.OUTSW, x.OUTSD,
		x.LOOP, x.LOOPE, x.LOOPNE, x.XLATB, x.CPUID, x.RDTSC, x.RDTSCP, x.RDPMC, x.RDMSR, x.XGETBV,
		x.SYSCALL, x.SYSRET, x.CMPXCHG, x.CMPXCHG8B, x.CMPXCHG16B, x.XCHG, x.XADD,
		x.PUSH, x.POP, x.PUSHF, x.PUSHFQ, x.POPF, x.POPFQ, x.CALL, x.RET, x.ENTER, x.LEAVE, x.LAHF,
		x.IRET, x.IRETD, x.IRETQ, x.PCMPESTRI, x.PCMPISTRI, x.VPCMPESTRI, x.VPCMPISTRI, x.FNSTSW, x.IN, x.RDRAND,
		opMULX:
		return true
	}
	if r, ok := i.Args[0].(x.Reg); ok {
		n, _, _ := regInfo(r)
		return n == g
	}
	return false
}
