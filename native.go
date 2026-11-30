//go:build arm64 || amd64

package unkernel

import (
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/adrianliechti/go-unkernel/internal/a64"
)

// Both execution paths use the register frame and event record owned by Linux.
type native struct {
	ram     []byte
	fast    *a64.Engine
	ref     *a64.Interpreter
	fullISA bool
	steps   uint64
	timed   bool
	guest   time.Duration
	began   time.Time
}

func nativeAvailable() bool { return a64.Available() }

func newTier(ram []byte) (*native, error) {
	n := &native{ram: ram, fullISA: true, timed: os.Getenv("UNKERNEL_NATIVE_STATS") != "", began: time.Now()}
	if os.Getenv("UNKERNEL_NATIVE") != "0" && nativeAvailable() {
		size := a64.CodeSize
		if mib, err := strconv.Atoi(os.Getenv("UNKERNEL_NATIVE_CODE")); err == nil {
			size = mib << 20
		}
		var err error
		n.fast, err = a64.New(ram, size)
		if err != nil {
			return nil, err
		}
		n.fast.Timed = n.timed
		if os.Getenv("UNKERNEL_NATIVE_STATS") == "2" {
			n.fast.Stats.StepWords = map[uint32]uint64{}
		}
	}
	n.ref = a64.NewInterpreter(ram, n.fast)
	return n, nil
}

func (n *native) close() {
	if n.fast != nil {
		if n.timed {
			reportNative(n.fast)
		}
		n.fast.Close()
	}
	if n.timed {
		fmt.Fprintf(os.Stderr, "native: %d interpreted instructions, %.2f s in guest execution, %.2f s in kernel and host\n", n.steps, n.guest.Seconds(), (time.Since(n.began) - n.guest).Seconds())
	}
}

func (n *native) setISA(mask uint64) uint64 {
	mask = n.ref.SetISA(mask)
	n.fullISA = mask == a64.SupportedISA
	return mask
}

func (n *native) run(cpu, regs uint32) uint64 {
	if n.timed {
		start := time.Now()
		defer func() { n.guest += time.Since(start) }()
	}
	c := n.ram[uint64(cpu):][:64]
	budget := func() uint64 { return binary.LittleEndian.Uint64(c[24:]) }
	irq := binary.LittleEndian.Uint64(c[16:])
	for {
		limit := budget()
		if n.fast != nil && n.fullISA && limit != 0 && limit <= 1<<63-1 && (irq == 0 || binary.LittleEndian.Uint32(n.ram[irq:]) == 0) {
			steps, event := n.fast.Run(cpu, regs, false)
			if event >= 0 {
				return uint64(event)
			}
			limit = steps
		}
		before := budget()
		event := n.ref.Run(cpu, regs, limit)
		n.steps += before - budget()
		if event != 0 || budget() == 0 {
			return uint64(event)
		}
	}
}
