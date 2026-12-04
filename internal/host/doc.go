// Package host is what Roomette needs of the host's operating system and
// processor, as each host has it:
//
//   - Memory that machine code can be written to and run from. MapCode
//     returns such memory. Code is written between BeginWrite and
//     EndWrite, which names what was written; on hosts that keep memory
//     either writable or executable the calling goroutine cannot run code
//     from the mapping in between, and stays on its thread.
//   - Address space that is reserved first and made usable a part at a
//     time: Reserve, Commit and Release. The kernel's memory is such a
//     reservation.
//   - What an ARM64 processor has beyond ARMv8.0 of what the translators
//     use (ARM64): the processor runs those instructions as the guest
//     wrote them.
package host
