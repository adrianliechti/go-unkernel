//go:build arm64 || amd64

package unkernel

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"sort"
	"time"

	"github.com/adrianliechti/go-unkernel/internal/jitmem"
	"github.com/adrianliechti/go-unkernel/internal/wasm"
)

// The guest has 3 GiB of memory at the start of 8 GiB of address space. The
// kernel's code is compiled without a check on its accesses: an address is
// 32 bits and so is the constant added to it, so none leaves the 8 GiB, and
// one past the memory faults.
const (
	guestBytes   = 49152 << 16
	guestReserve = 8 << 30
)

// The part of WASI that the kernel uses: its command line, its console, a
// source of random numbers and one file, the initramfs, in the directory
// that is open as descriptor 3.
type wasi struct {
	mem     ram
	console io.Writer
	args    []string
	initrd  []byte
	open    map[uint32]int // descriptor to position in the initramfs
	next    uint32
}

const (
	wasiBadFile = 8
	wasiFault   = 21
	wasiInvalid = 28
	wasiNoEntry = 44
)

// call runs one function with its arguments in s and returns the errno.
func (w *wasi) call(name string, s []uint64) uint32 {
	arg := func(i int) uint32 { return uint32(s[i]) }
	switch name {
	case "args_sizes_get":
		size := 0
		for _, a := range w.args {
			size += len(a) + 1
		}
		if !w.mem.WriteUint32Le(arg(0), uint32(len(w.args))) || !w.mem.WriteUint32Le(arg(1), uint32(size)) {
			return wasiFault
		}
	case "args_get":
		at := arg(1)
		for i, a := range w.args {
			if !w.mem.WriteUint32Le(arg(0)+4*uint32(i), at) || !w.mem.Write(at, append([]byte(a), 0)) {
				return wasiFault
			}
			at += uint32(len(a)) + 1
		}
	case "fd_prestat_get":
		if arg(0) != 3 {
			return wasiBadFile
		}
		// A directory whose name has one byte.
		if !w.mem.Write(arg(1), []byte{0, 0, 0, 0, 1, 0, 0, 0}) {
			return wasiFault
		}
	case "path_open":
		path, ok := w.mem.Read(arg(2), arg(3))
		switch {
		case !ok:
			return wasiFault
		case arg(0) != 3 || string(path) != "initrd":
			return wasiNoEntry
		}
		fd := w.next
		w.next++
		w.open[fd] = 0
		if !w.mem.WriteUint32Le(arg(8), fd) {
			return wasiFault
		}
	case "fd_close":
		delete(w.open, arg(0))
	case "fd_filestat_get":
		var stat [64]byte
		if _, ok := w.open[arg(0)]; ok {
			stat[16] = 4 // a regular file
			binary.LittleEndian.PutUint64(stat[32:], uint64(len(w.initrd)))
		} else if arg(0) > 3 {
			return wasiBadFile
		} else {
			stat[16] = 2 // a character device
		}
		if !w.mem.Write(arg(1), stat[:]) {
			return wasiFault
		}
	case "fd_read", "fd_write":
		total := uint32(0)
		for i := range arg(2) {
			at, ok1 := w.mem.ReadUint32Le(arg(1) + 8*i)
			n, ok2 := w.mem.ReadUint32Le(arg(1) + 8*i + 4)
			buf, ok3 := w.mem.Read(at, n)
			if !ok1 || !ok2 || !ok3 {
				return wasiFault
			}
			pos, file := w.open[arg(0)]
			switch {
			case name == "fd_write" && (arg(0) == 1 || arg(0) == 2):
				if w.console != nil {
					w.console.Write(buf)
				}
				total += n
			case name == "fd_read" && file:
				done := copy(buf, w.initrd[min(pos, len(w.initrd)):])
				w.open[arg(0)] = pos + done
				total += uint32(done)
			case name == "fd_read" && arg(0) == 0:
				// Nothing to read.
			default:
				return wasiBadFile
			}
		}
		if !w.mem.WriteUint32Le(arg(3), total) {
			return wasiFault
		}
	case "random_get":
		buf, ok := w.mem.Read(arg(0), arg(1))
		if !ok {
			return wasiFault
		}
		rand.Read(buf)
	default:
		return wasiInvalid
	}
	return 0
}

// Run boots the guest and blocks until it powers off or the context is
// cancelled. It returns an error if the guest halts instead, which is how a
// guest reports failure.
//
// The kernel is a WebAssembly module. Run compiles it to the host's machine
// code (internal/wasm) and serves what it imports: the devices, the clock
// and the switch between Linux tasks.
func Run(parent context.Context, c Config) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	mod, err := wasm.Decode(c.Kernel)
	if err != nil {
		return fmt.Errorf("unkernel: %w", err)
	}
	initrd, err := Section(c.Kernel, "unkernel.initrd")
	if err != nil {
		return err
	}
	reserved, err := jitmem.Reserve(guestReserve)
	if err != nil {
		return fmt.Errorf("guest memory: %w", err)
	}
	defer jitmem.Release(reserved)
	if err := jitmem.Commit(reserved[:guestBytes]); err != nil {
		return fmt.Errorf("guest memory: %w", err)
	}
	mem := ram(reserved[:guestBytes])
	m := &machine{mem: mem, net: c.Network, disks: c.Disks, unsynced: make([]bool, len(c.Disks)), boot: time.Now(), finished: make(chan error, 1)}
	w := &wasi{mem: mem, console: c.Console, args: []string{"vmlinux", "console=hvc0 rdinit=/init quiet"},
		initrd: append(bytes.Clone(initrd), initArchive(c.InitFiles)...), open: map[uint32]int{}, next: 4}

	// UNKERNEL_NATIVE_STATS also says how long the kernel's calls of the
	// host took, by name: the idle loop is poll_oneoff, the disks are
	// wasm_driver_block_submit.
	var spent map[string]*hostTime
	if os.Getenv("UNKERNEL_NATIVE_STATS") != "" {
		spent = map[string]*hostTime{}
		m.diskTime = make([][3]hostTime, len(c.Disks))
		defer reportHostTime(spent, m.diskTime)
	}
	timed := func(name string, h wasm.HostFunc) wasm.HostFunc {
		if spent == nil || h == nil {
			return h
		}
		total := &hostTime{}
		spent[name] = total
		return func(t *wasm.Task, a []uint64) bool {
			start := time.Now()
			defer func() { total.calls, total.d = total.calls+1, total.d+time.Since(start) }()
			return h(t, a)
		}
	}
	// An import sees its arguments in order, the 32-bit ones without
	// whatever else their registers held.
	adapt := func(ft wasm.FuncType, f func(s []uint64)) wasm.HostFunc {
		for _, t := range append(append([]wasm.ValType{}, ft.Params...), ft.Results...) {
			if t != wasm.I32 && t != wasm.I64 {
				return nil
			}
		}
		return func(t *wasm.Task, a []uint64) bool {
			var buf [16]uint64
			s := buf[:max(len(ft.Params), 1)]
			for i, typ := range ft.Params {
				v := uint64(0)
				if i < 8 {
					v = a[i]
				} else {
					v = t.StackArg(i - 8)
				}
				if typ == wasm.I32 {
					v = uint64(uint32(v))
				}
				s[i] = v
			}
			f(s)
			if len(ft.Results) == 1 {
				a[0] = s[0]
				if ft.Results[0] == wasm.I32 {
					a[0] = uint64(uint32(s[0]))
				}
			}
			return false
		}
	}
	// Every Linux task has a stack of compiled code of its own, and all of
	// them run on one goroutine: the kernel's switch from one to another,
	// wasm_switch_to(prev, next, fresh, dead), is a switch of stacks. The
	// task that comes back from it gets the task that switched to it.
	var (
		inst   *wasm.Instance
		fork   int
		parked = map[uint64]*wasm.Task{}
		spare  []*wasm.Task // of tasks that ended: a few stacks for the next that begin
	)
	retire := func(t *wasm.Task) {
		if len(spare) < 16 {
			spare = append(spare, t)
		}
	}
	switchTo := func(t *wasm.Task, a []uint64) bool {
		if ctx.Err() != nil {
			runtime.Goexit()
		}
		prev, next := a[0], a[1]
		to := parked[next]
		delete(parked, next)
		if uint32(a[2]) != 0 {
			// A task of that name that never ran again has ended.
			if to != nil {
				retire(to)
			}
			if n := len(spare); n > 0 {
				to, spare = spare[n-1], spare[:n-1]
			} else {
				to = inst.NewTask()
			}
			if err := to.Go(fork, prev, next); err != nil {
				panic(err)
			}
		} else if to == nil {
			panic(fmt.Sprintf("unkernel switched to unknown task %#x", next))
		}
		// The stack that this runs on is free only once the other runs.
		if uint32(a[3]) == 0 {
			parked[prev] = t
		} else {
			retire(t)
		}
		t.Switch(to, prev)
		return false
	}
	var imports func(module, name string, ft wasm.FuncType) wasm.HostFunc
	resolve := func(module, name string, ft wasm.FuncType) wasm.HostFunc {
		return timed(name, imports(module, name, ft))
	}
	imports = func(module, name string, ft wasm.FuncType) wasm.HostFunc {
		if module != "unkernel" && module != "wasi_snapshot_preview1" {
			return nil
		}
		if module == "unkernel" {
			if !knownDevice(name) {
				return nil
			}
			if name == "wasm_switch_to" {
				return switchTo
			}
			return adapt(ft, func(s []uint64) { m.device(name, s) })
		}
		switch name {
		case "poll_oneoff":
			return adapt(ft, func(s []uint64) {
				s[0] = uint64(m.poll(ctx, uint32(s[0]), uint32(s[1]), uint32(s[2]), uint32(s[3])))
			})
		case "sched_yield":
			return adapt(ft, func(s []uint64) {
				if ctx.Err() != nil {
					runtime.Goexit()
				}
				m.raiseNetworkIRQ()
				runtime.Gosched()
				s[0] = 0
			})
		case "proc_exit":
			return adapt(ft, func(s []uint64) {
				var err error
				if code := uint32(s[0]); code != 0 {
					err = fmt.Errorf("guest exited with code %d", code)
				}
				select {
				case m.finished <- err:
				case <-ctx.Done():
				}
				runtime.Goexit()
			})
		case "clock_time_get":
			return adapt(ft, func(s []uint64) {
				if ctx.Err() != nil {
					runtime.Goexit()
				}
				m.raiseNetworkIRQ()
				var ns int64
				switch uint32(s[0]) {
				case 0:
					ns = time.Now().UnixNano()
				case 1, 2, 3:
					ns = time.Since(m.boot).Nanoseconds()
				default:
					s[0] = wasiInvalid
					return
				}
				s[0] = 0
				if !mem.WriteUint64Le(uint32(s[2]), uint64(ns)) {
					s[0] = wasiFault
				}
			})
		}
		return adapt(ft, func(s []uint64) { s[0] = uint64(w.call(name, s)) })
	}

	// The host translates guest code itself (native.go): the kernel's
	// kw_run asks it before kwemu, the emulator in the kernel, and it
	// hears of every change to an address space. Without it kwemu
	// interprets everything.
	hooks := map[string]wasm.HookFunc{}
	export := func(name string) (int, bool) {
		e, ok := mod.Exports[name]
		return int(e.Index), ok && e.Kind == wasm.KindFunc
	}
	if nativeWanted() {
		kwRun, ok := export("kw_run")
		if !ok {
			return errors.New("kernel does not export kw_run")
		}
		tier, err := newTier(m, mem)
		if err != nil {
			return fmt.Errorf("native tier: %w", err)
		}
		defer tier.close()
		m.native = tier
		kwFlushAll, ok := export("kw_flush_tlb_all")
		if !ok {
			return errors.New("kernel does not export kw_flush_tlb_all")
		}
		// kwemu keeps what it decoded of the guest's code and learns
		// that code changed from the stores and the IC IVAU that it
		// runs itself, and from flushes. The translator runs most of
		// those without it, and says when one of them concerned code
		// (stale). A flush of everything, which is the host's own
		// then and not the kernel's, makes kwemu compare all it
		// decoded with the guest's memory before it runs it again.
		quiet := false
		refresh := func(t *wasm.Task, cpu uint32) {
			if !tier.engine.stale() {
				return
			}
			quiet = true
			_, err := t.Call(kwFlushAll, uint64(cpu))
			quiet = false
			if err != nil {
				panic(err)
			}
		}
		hooks["kw_run"] = wasm.HookFunc{CanReturn: true, Func: func(t *wasm.Task, a []uint64) bool {
			v := tier.user(uint32(a[0]), uint32(a[1]), func(cpu, regs uint32) uint32 {
				refresh(t, cpu)
				event, err := t.Call(kwRun, uint64(cpu), uint64(regs))
				if err != nil {
					panic(err)
				}
				return uint32(event)
			})
			if v == declined {
				refresh(t, uint32(a[0]))
				return false
			}
			a[0] = v
			return true
		}}
		hooks["kw_set_pgd"] = wasm.HookFunc{Func: func(_ *wasm.Task, a []uint64) bool { tier.engine.setPGD(a[1]); return false }}
		hooks["kw_flush_tlb_all"] = wasm.HookFunc{Func: func(*wasm.Task, []uint64) bool {
			if !quiet {
				tier.engine.flush(0, 0)
			}
			return false
		}}
		hooks["kw_flush_tlb_range"] = wasm.HookFunc{Func: func(_ *wasm.Task, a []uint64) bool { tier.engine.flush(a[1], a[2]); return false }}
	}
	// The kernel computes CRC32C a byte at a time; the host's processor
	// has instructions for it (crc.go). A kernel whose crc32c is not the
	// function this expects computes its own.
	if fn, ok := export(crcExport); ok && fn >= mod.ImportedFuncs && crcType(mod.Types[mod.Funcs[fn]]) {
		hooks[crcExport] = wasm.HookFunc{CanReturn: true, Arg: 2, AtLeast: crcHostBytes, Func: func(_ *wasm.Task, a []uint64) bool {
			if a[2] < crcHostBytes || a[1] > math.MaxUint32 || a[2] > math.MaxUint32 {
				return false
			}
			data, ok := mem.Read(uint32(a[1]), uint32(a[2]))
			if !ok {
				return false
			}
			a[0] = uint64(crc32c(uint32(a[0]), data))
			return true
		}}
	}

	inst, err = wasm.Instantiate(mod, wasm.Options{Memory: mem, Import: resolve, Hooks: hooks})
	if err != nil {
		return fmt.Errorf("compile unkernel: %w", err)
	}
	defer inst.Close()
	start, ok1 := inst.Func("_start")
	fork, ok2 := inst.Func("ret_from_fork")
	irq, ok3 := inst.Global("wasm_host_irqs")
	if !ok1 || !ok2 || !ok3 {
		return errors.New("kernel is missing its scheduler exports")
	}
	if m.native != nil {
		// The layouts of struct kw_cpu and struct kw_regs are the ABI's.
		version, ok := inst.Func("kw_abi_version")
		if !ok {
			return errors.New("kernel does not export kw_abi_version")
		}
		if v, err := inst.NewTask().Call(version); err != nil || uint32(v) != 3 && uint32(v) != 4 {
			return fmt.Errorf("kwemu ABI %d is not one this host knows (%v)", uint32(v), err)
		}
	}
	m.irq = uint32(irq)
	first := inst.NewTask()
	if err := first.Go(start); err != nil {
		return err
	}
	// The kernel runs until it turns the machine off (proc_exit) or the
	// context ends: either ends the goroutine from inside an import. The
	// imports that the kernel calls while it runs guest code and while it
	// is idle look at the context.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, err := inst.Run(first)
		if err == nil {
			err = errors.New("kernel task returned unexpectedly")
		}
		select {
		case m.finished <- err:
		case <-ctx.Done():
		}
	}()
	select {
	case err = <-m.finished:
	case <-parent.Done():
		err = parent.Err()
	}
	cancel()
	<-stopped
	return err
}

// hostTime is how often the kernel called one function of the host and how
// long that took in all.
type hostTime struct {
	calls int
	bytes uint64
	d     time.Duration
}

func reportHostTime(spent map[string]*hostTime, disks [][3]hostTime) {
	for i, d := range disks {
		fmt.Fprintf(os.Stderr, "native: disk %d: %.3f s in %d reads of %d KiB, %.3f s in %d writes of %d KiB, %.3f s in %d flushes\n", i,
			d[0].d.Seconds(), d[0].calls, d[0].bytes>>10, d[1].d.Seconds(), d[1].calls, d[1].bytes>>10, d[2].d.Seconds(), d[2].calls)
	}
	var names []string
	for name, t := range spent {
		if t.calls > 0 {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool { return spent[names[i]].d > spent[names[j]].d })
	for _, name := range names[:min(len(names), 6)] {
		fmt.Fprintf(os.Stderr, "native: %.3f s in %d calls of %s\n", spent[name].d.Seconds(), spent[name].calls, name)
	}
}
