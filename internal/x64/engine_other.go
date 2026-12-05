//go:build !amd64 && !arm64

package x64

// Hosts without a translator run x86-64 guests on the interpreter alone.
type engine struct {
	stats Stats
	timed bool
}

const maxBlock = 64

func newEngine(*CPU) *engine                { return nil }
func (*engine) close()                      {}
func (*engine) flush(uint64, uint64)        {}
func (*engine) stored([]byte) bool          { return false }
func (*engine) changed([]byte) bool         { return false }
func (*engine) shut([]byte)                 {}
func (*engine) usable(*registers) bool      { return false }
func (*engine) space(uint64, uint64)        {}
func (*engine) run(*uint64, *uint32) uint64 { return 1 }

func (*engine) flushSpace(base, pgd, start, end uint64) {}
