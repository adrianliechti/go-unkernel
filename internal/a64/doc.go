// Package a64 runs AArch64 Linux user code on arm64 and amd64 hosts.
// The portable interpreter handles the kernel CPU ABI one instruction at a
// time. Both native translators share its register layout, page translation,
// and exclusive monitor. A native block can return an event directly to
// Linux or resume in the interpreter at an instruction boundary.
//
// The interpreter is cpu.go, decode*.go and exec*.go; the engine and the
// translators to host code are engine*.go, translate_*.go and what they
// need of a host (asm_*.go, host*.go). The translator to WebAssembly is the
// package wasm below this one: what it shares with the interpreter, the
// architecture's fields, registers, features and tables, is exported for it.
package a64
