// Package a64 runs AArch64 user code of the guest by translating it to the
// host's machine code, a block at a time. A load or store gets the guest's
// address translated first, through a table of the pages seen so far, and a
// branch ends a block and continues at the translation of its target.
//
// There is a code generator for each host. On AArch64 an instruction that
// only computes on registers is copied, with its registers renamed where
// the host needs them, so that flags, floating point and AdvSIMD are the
// processor's own (translate_arm64.go). On x86-64 every instruction is
// rewritten, the guest's registers stay in memory, and what has no
// translation yet, floating point and AdvSIMD first of all, is left out
// (translate_amd64.go).
//
// The package knows nothing of the kernel. Whatever it does not translate it
// hands back to its caller, one guest instruction at a time.
package a64
