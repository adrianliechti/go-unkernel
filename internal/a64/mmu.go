package a64

import "github.com/adrianliechti/roomette/internal/mmu"

// The page tables, the bits of their entries and how a walk of them ends,
// as internal/mmu has them.
type pageTables = mmu.Tables

const (
	pteV = mmu.V
	pteR = mmu.R
	pteW = mmu.W
	pteX = mmu.X
	pteU = mmu.U
	pteG = mmu.G
	pteA = mmu.A
	pteD = mmu.D

	walkOK    = mmu.WalkOK
	walkFault = mmu.WalkFault
	walkOdd   = mmu.WalkOdd
)
