//go:build arm64 || amd64

package roomette

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/adrianliechti/roomette/internal/host"
	"github.com/adrianliechti/roomette/internal/kernel"
	"github.com/adrianliechti/roomette/internal/x64"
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

// call runs one function with its arguments in s and returns the errno.
// What WASI has of addresses and sizes is 32 bits wide: a kernel with more
// memory than that keeps what it passes below 4 GiB.
func (w *wasi) call(name string, s []uint64) uint32 {
	arg := func(i int) uint32 { return uint32(s[i]) }
	at := func(i int) uint64 { return uint64(arg(i)) }
	switch name {
	case "args_sizes_get":
		size := 0
		for _, a := range w.args {
			size += len(a) + 1
		}
		if !w.mem.WriteUint32Le(at(0), uint32(len(w.args))) || !w.mem.WriteUint32Le(at(1), uint32(size)) {
			return wasiFault
		}
	case "args_get":
		next := arg(1)
		for i, a := range w.args {
			if !w.mem.WriteUint32Le(at(0)+4*uint64(i), next) || !w.mem.Write(uint64(next), append([]byte(a), 0)) {
				return wasiFault
			}
			next += uint32(len(a)) + 1
		}
	case "fd_prestat_get":
		if arg(0) != 3 {
			return wasiBadFile
		}
		// A directory whose name has one byte.
		if !w.mem.Write(at(1), []byte{0, 0, 0, 0, 1, 0, 0, 0}) {
			return wasiFault
		}
	case "path_open":
		path, ok := w.mem.Read(at(2), at(3))
		switch {
		case !ok:
			return wasiFault
		case arg(0) != 3 || string(path) != "initrd":
			return wasiNoEntry
		}
		fd := w.next
		if !w.mem.WriteUint32Le(at(8), fd) {
			return wasiFault
		}
		w.next++
		w.open[fd] = 0
	case "fd_close":
		delete(w.open, arg(0))
	case "fd_filestat_get":
		var stat [64]byte
		if _, ok := w.open[arg(0)]; ok {
			stat[16] = 4 // a regular file
			binary.LittleEndian.PutUint64(stat[32:], uint64(len(w.initrd)))
		} else if arg(0) == 3 {
			stat[16] = 3 // a directory
		} else if arg(0) > 3 {
			return wasiBadFile
		} else {
			stat[16] = 2 // a character device
		}
		if !w.mem.Write(at(1), stat[:]) {
			return wasiFault
		}
	case "fd_read", "fd_write":
		fd := arg(0)
		pos, file := w.open[fd]
		write := name == "fd_write"
		if write && fd != 1 && fd != 2 || !write && fd != 0 && !file {
			return wasiBadFile
		}
		vec, ok := w.mem.records(at(1), at(2), 8)
		result, valid := w.mem.Read(at(3), 4)
		if !ok || !valid {
			return wasiFault
		}
		var total uint32
		for len(vec) > 0 {
			buf, ok := w.mem.Read(uint64(binary.LittleEndian.Uint32(vec)), uint64(binary.LittleEndian.Uint32(vec[4:])))
			vec = vec[8:]
			if !ok {
				if total == 0 {
					return wasiFault
				}
				break
			}
			var done int
			var err error
			switch {
			case write:
				done = len(buf)
				if w.console != nil {
					done, err = w.console.Write(buf)
				}
				if done == 0 && total == 0 && (err != nil || len(buf) != 0) {
					return wasiIO
				}
			case file:
				done = copy(buf, w.initrd[pos:])
				pos += done
				w.open[fd] = pos
			}
			total += uint32(done)
			if done < len(buf) || err != nil {
				break
			}
		}
		binary.LittleEndian.PutUint32(result, total)
	case "random_get":
		buf, ok := w.mem.Read(at(0), at(1))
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
// code (internal/kernel) and serves what it imports: the devices, the clock
// and the switch between Linux tasks.
func Run(parent context.Context, c Config) error {
	size := c.Memory
	if size == 0 {
		size = DefaultMemory
	}
	if size < MinMemory || size > MaxMemory || size%(64<<10) != 0 {
		return fmt.Errorf("roomette: memory of %d bytes: it must be a multiple of 64 KiB from %d MiB to %d GiB", size, MinMemory>>20, MaxMemory>>30)
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	mod, err := kernel.Decode(c.Kernel)
	if err != nil {
		return fmt.Errorf("roomette: %w", err)
	}
	if limit := mod.MaxMemory(); uint64(size) > limit {
		return fmt.Errorf("roomette: memory of %d MiB: this kernel reaches %d MiB", size>>20, limit>>20)
	}
	if !slices.ContainsFunc(mod.Imports, func(i kernel.Import) bool {
		return i.Module == "roomette" && i.Name == "cpu_run" && i.Kind == kernel.KindFunc
	}) {
		return errors.New("kernel is missing the host CPU import")
	}
	initrd, err := Section(c.Kernel, "roomette.initrd")
	if err != nil {
		return err
	}
	disks, err := prepareDisks(c.Disks)
	if err != nil {
		return err
	}
	// The guest's memory is at the start of more address space than it
	// has: the kernel's code is compiled without a check on its accesses,
	// and the space is what none of them leaves. One past the memory
	// faults.
	reserved, err := host.Reserve(mod.Reserve(uint64(size)))
	if err != nil {
		return fmt.Errorf("guest memory: %w", err)
	}
	defer host.Release(reserved)
	if err := host.Commit(reserved[:size]); err != nil {
		return fmt.Errorf("guest memory: %w", err)
	}
	mem := ram(reserved[:size])
	m := &machine{mem: mem, net: c.Network, disks: disks, unsynced: make([]bool, len(disks)), boot: time.Now(), finished: make(chan error, 1)}
	w := &wasi{mem: mem, console: c.Console, args: []string{"vmlinux", "console=hvc0 rdinit=/init quiet"},
		initrd: append(bytes.Clone(initrd), initArchive(c.InitFiles)...), open: map[uint32]int{}, next: 4}

	// ROOMETTE_NATIVE_STATS also says how long the kernel's calls of the
	// host took, by name: the idle loop is poll_oneoff, the disks are
	// wasm_driver_block_submit.
	var spent map[string]*hostTime
	if os.Getenv("ROOMETTE_NATIVE_STATS") != "" {
		spent = map[string]*hostTime{}
		m.diskTime = make([][3]hostTime, len(c.Disks))
		defer reportHostTime(spent, m.diskTime)
	}
	timed := func(name string, h kernel.HostFunc) kernel.HostFunc {
		if spent == nil || h == nil {
			return h
		}
		total := &hostTime{}
		spent[name] = total
		return func(t *kernel.Task, a []uint64) bool {
			start := time.Now()
			defer func() { total.calls, total.d = total.calls+1, total.d+time.Since(start) }()
			return h(t, a)
		}
	}
	// An import sees its arguments in order, the 32-bit ones without
	// whatever else their registers held.
	adapt := func(ft kernel.FuncType, f func(s []uint64)) kernel.HostFunc {
		for _, t := range append(append([]kernel.ValType{}, ft.Params...), ft.Results...) {
			if t != kernel.I32 && t != kernel.I64 {
				return nil
			}
		}
		return func(t *kernel.Task, a []uint64) bool {
			var buf [16]uint64
			s := buf[:max(len(ft.Params), 1)]
			for i, typ := range ft.Params {
				v := uint64(0)
				if i < 8 {
					v = a[i]
				} else {
					v = t.StackArg(i - 8)
				}
				if typ == kernel.I32 {
					v = uint64(uint32(v))
				}
				s[i] = v
			}
			f(s)
			if len(ft.Results) == 1 {
				a[0] = s[0]
				if ft.Results[0] == kernel.I32 {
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
		inst   *kernel.Instance
		fork   int
		parked = map[uint64]*kernel.Task{}
		spare  []*kernel.Task // of tasks that ended: a few stacks for the next that begin
	)
	retire := func(t *kernel.Task) {
		if len(spare) < 16 {
			spare = append(spare, t)
		}
	}
	switchTo := func(t *kernel.Task, a []uint64) bool {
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
			panic(fmt.Sprintf("guest kernel switched to unknown task %#x", next))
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
	tier, err := newTier(mem)
	if err != nil {
		return fmt.Errorf("guest CPU: %w", err)
	}
	defer tier.close()
	var mt *mirrorTier
	if os.Getenv("ROOMETTE_MIRROR") == "1" {
		mt = newMirrorTier(mem)
	}
	imports := func(module, name string, ft kernel.FuncType) kernel.HostFunc {
		if module != "roomette" && module != "wasi_snapshot_preview1" {
			return nil
		}
		if module == "roomette" && mt != nil && strings.HasPrefix(name, "cpu_") {
			g := mt.cpu
			return adapt(ft, func(s []uint64) {
				mt.call(func() {
					switch name {
					case "cpu_run":
						s[0] = uint64(g.Run(s[0], s[1]))
					case "cpu_x64_run":
						s[0] = uint64(g.RunX64(s[0], s[1]))
					case "cpu_x64_isa_supported":
						s[0] = g.X64ISA()
					case "cpu_x64_set_isa":
						s[0] = g.SetX64ISA(s[1])
					case "cpu_x64_load_segment":
						s[0] = g.LoadSegment(s[0], uint32(s[1]), uint32(s[2]))
					case "cpu_flush":
						g.Flush(s[1], s[2])
					case "cpu_clear":
						g.Clear()
					case "cpu_set_isa":
						s[0] = g.SetISA(s[1])
					}
				})
			})
		}
		if module == "roomette" {
			switch name {
			case "cpu_run":
				return adapt(ft, func(s []uint64) { s[0] = tier.run(s[0], s[1]) })
			case "cpu_x64_run":
				return adapt(ft, func(s []uint64) { s[0] = tier.runX64(s[0], s[1]) })
			case "cpu_x64_isa_supported":
				return adapt(ft, func(s []uint64) { s[0] = x64.SupportedISA })
			case "cpu_x64_set_isa":
				return adapt(ft, func(s []uint64) { s[0] = tier.x86.SetISA(s[1]) })
			case "cpu_x64_load_segment":
				return adapt(ft, func(s []uint64) { s[0] = tier.x86.LoadSegment(s[0], uint32(s[1]), uint32(s[2])) })
			case "cpu_flush":
				return adapt(ft, func(s []uint64) { tier.flush(s[1], s[2]) })
			case "cpu_clear":
				return adapt(ft, func(s []uint64) { tier.ref.ClearReservation() })
			case "cpu_set_isa":
				return adapt(ft, func(s []uint64) { s[0] = tier.setISA(s[1]) })
			}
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
				s[0] = uint64(m.poll(ctx, s[0], s[1], s[2], s[3]))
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
				if !mem.WriteUint64Le(s[2], uint64(ns)) {
					s[0] = wasiFault
				}
			})
		}
		return adapt(ft, func(s []uint64) { s[0] = uint64(w.call(name, s)) })
	}

	// The kernel computes CRC32C a byte at a time; the host's processor
	// has instructions for it (crc.go). A kernel whose crc32c is not the
	// function this expects computes its own.
	hooks := map[string]kernel.HookFunc{}
	if e, ok := mod.Exports[crcExport]; ok && e.Kind == kernel.KindFunc && int(e.Index) >= mod.ImportedFuncs && crcType(mod.Types[mod.Funcs[e.Index]]) {
		hooks[crcExport] = kernel.HookFunc{CanReturn: true, Arg: 2, AtLeast: crcHostBytes, Func: func(_ *kernel.Task, a []uint64) bool {
			if a[2] < crcHostBytes {
				return false
			}
			data, ok := mem.Read(a[1], a[2])
			if !ok {
				return false
			}
			a[0] = uint64(crc32c(uint32(a[0]), data))
			return true
		}}
	}

	resolve := func(module, name string, ft kernel.FuncType) kernel.HostFunc {
		return timed(name, imports(module, name, ft))
	}
	inst, err = kernel.Instantiate(mod, kernel.Options{Memory: mem, Import: resolve, Hooks: hooks})
	if err != nil {
		return fmt.Errorf("compile guest kernel: %w", err)
	}
	defer inst.Close()
	start, ok1 := inst.Func("_start")
	fork, ok2 := inst.Func("ret_from_fork")
	irq, ok3 := inst.Global("wasm_host_irqs")
	if !ok1 || !ok2 || !ok3 {
		return errors.New("kernel is missing its scheduler exports")
	}
	// Validate the register and event layouts before Linux starts.
	version, ok := inst.Func("kw_abi_version")
	if !ok {
		return errors.New("kernel does not export kw_abi_version")
	}
	if v, err := inst.NewTask().Call(version); err != nil || (v != 4 && v != 6) {
		return fmt.Errorf("unsupported guest CPU ABI %d (%v)", uint32(v), err)
	}
	m.irq = irq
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
