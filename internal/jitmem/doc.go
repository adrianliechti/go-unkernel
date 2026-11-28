// Package jitmem maps memory that machine code can be written to and run
// from, the way each host allows it.
//
// Map returns such memory. Code is written between BeginWrite and EndWrite,
// which names what was written; on hosts that keep memory either writable
// or executable the calling goroutine cannot run code from the mapping in
// between, and stays on its thread.
package jitmem
