// Package a64 runs AArch64 Linux user code on arm64 and amd64 hosts.
// The portable interpreter handles the kernel CPU ABI one instruction at a
// time. Both native translators share its register layout, page translation,
// and exclusive monitor. A native block can return an event directly to
// Linux or resume in the interpreter at an instruction boundary.
package a64
