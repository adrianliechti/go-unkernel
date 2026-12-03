//go:build amd64 || arm64

package a64

import (
	"sync"

	"golang.org/x/arch/arm64/arm64asm"
)

// A vectorOp is an instruction of AdvSIMD or floating point as a mnemonic
// and its operands, as decodeExtension gives the ones that x/arch does not
// decode.
type vectorOp struct {
	word uint32
	name string
	args [5]operand
	need uint64 // the guest features that it needs
}

// An operand is a general register ('x'), a V register as a scalar or a
// vector ('v'), an element of one ('l') or an immediate ('i').
type operand struct {
	kind               byte
	reg                uint32
	size, count, index int
	imm                uint64
}

// decoderMu serializes x/arch's decoder, which records the coverage of its
// tables in a shared slice.
var decoderMu sync.Mutex

// decodeInstruction decodes i with x/arch.
func decodeInstruction(i uint32) (arm64asm.Inst, error) {
	var raw [4]byte
	le.PutUint32(raw[:], i)
	decoderMu.Lock()
	defer decoderMu.Unlock()
	return arm64asm.Decode(raw[:])
}
