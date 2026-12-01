//go:build !amd64

package x64

import "time"

// Hosts other than x86-64 run x86-64 guests on the interpreter alone.
type engine struct {
	stats Stats
	timed bool
}

// Stats counts what the translator did.
type Stats struct {
	Blocks, Insts, Bytes, Untranslated, Enters, Misses, Fills, Links, Unlinks uint64
	Resets, Drops, Loosened, Changed, Finds, Compares, Flushes, FullFlushes   uint64
	Why                                                                       [4]uint64
	Steps                                                                     map[string]uint64
	Code, Translating                                                         time.Duration
}

const maxBlock = 64

func newEngine(*CPU) *engine                { return nil }
func (*engine) close()                      {}
func (*engine) flush(uint64, uint64)        {}
func (*engine) stored([]byte) bool          { return false }
func (*engine) usable(*registers) bool      { return false }
func (*engine) space(uint64, uint64)        {}
func (*engine) run(*uint64, *uint32) uint64 { return 1 }
