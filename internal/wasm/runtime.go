//go:build arm64 || amd64

package wasm

import (
	"errors"
	"fmt"
	"math"
	"unsafe"

	"github.com/adrianliechti/roomette/internal/jitmem"
)

// swap runs compiled code, starting at resume, until it leaves for the host.
func swap(resume uintptr, ctx unsafe.Pointer)

// A HostFunc is an imported function or the host's side of a hook. args has
// the first eight general arguments, then the first eight floating-point
// ones; more general ones are read with Task.StackArg. An import leaves its
// result in args[0]. A hook that answers for its function does too, and
// returns true.
type HostFunc func(t *Task, args []uint64) bool

// Options are what an instance needs besides its module.
type Options struct {
	// Memory is the module's memory, at least as large as the module
	// asks for and a whole number of pages. Compiled code does not check
	// its accesses: the 8 GiB from the start of Memory on must be the
	// instance's, so that a wrong one faults.
	Memory []byte
	// Import returns the host's function for an import, or nil.
	Import func(module, name string, ft FuncType) HostFunc
	// Hooks are functions of the module, by the name they are exported
	// under, that ask the host before they run.
	Hooks map[string]HookFunc
	// StackSize is how much stack a task gets, 512 KiB if it is 0.
	StackSize int
}

// A HookFunc is the host's side of a hook. With CanReturn it may answer for
// the function. With AtLeast the function asks only if its parameter Arg is
// that much or more, as an unsigned number: the compiled code checks, so a
// call that the host would only decline costs nothing.
type HookFunc struct {
	Func      HostFunc
	CanReturn bool
	Arg       int
	AtLeast   uint64
}

type tableEntry struct{ code, typeID uint64 }

// An Instance is a compiled module with its state.
type Instance struct {
	Module *Module
	mem    []byte
	code   []byte
	ctx    []uint64
	table  []tableEntry
	starts []uintptr // the address of every function
	resume uintptr
	task   uintptr
	host   []HostFunc // of the imports
	hooks  []HostFunc
	stack  int
	next   *Task // what a host function switched to
}

// A Task is a thread of control in an instance, with a stack of its own.
// Only one task of an instance runs at a time: the one that Run was called
// with, until a host function switches to another.
type Task struct {
	inst   *Instance
	stack  []byte
	sp     uintptr    // while the task is not in compiled code
	skip   int        // words between the saved registers and the arguments
	target uint64     // the function it starts with
	args   [16]uint64 // what it finds when it runs next: its arguments, or its import's result
	parked bool       // it waits in an import for a switch back to it
}

const (
	pageSize     = 1 << 16
	stackReserve = 16 << 10 // room for entry and exit stubs below the compiled stack
)

// Instantiate compiles m and gives it its state.
func Instantiate(m *Module, o Options) (result *Instance, err error) {
	if len(m.Mems) != 1 || len(m.Tables) > 1 || m.ImportedGlobals != 0 {
		return nil, errors.New("wasm: a module with other than one memory, at most one table and its own globals")
	}
	if len(o.Memory)%pageSize != 0 || uint64(len(o.Memory)/pageSize) < m.Mems[0].Min {
		return nil, errors.New("wasm: memory smaller than the module needs")
	}
	if cap(o.Memory) == 0 {
		return nil, errors.New("wasm: zero-page memory needs a reserved address range")
	}
	// Check all active segments before writing to the caller's memory.
	for _, d := range m.Datas {
		if _, ok := d.Offset.offset(len(d.Bytes), len(o.Memory)); !d.Passive && !ok {
			return nil, errors.New("wasm: data outside the memory")
		}
	}
	if p := hostProblem(); p != "" {
		return nil, errors.New("wasm: " + p)
	}
	inst := &Instance{Module: m, mem: o.Memory, stack: o.StackSize}
	if inst.stack == 0 {
		inst.stack = 512 << 10
	} else if inst.stack < 0 {
		return nil, errors.New("wasm: negative task stack size")
	}
	c := &compiler{m: m, hooks: map[int]Hook{}}
	// Types with the same signature share a number, which is what an
	// indirect call compares.
	for i, t := range m.Types {
		id := uint32(i)
		for j := range i {
			if m.Types[j].equal(t) {
				id = c.typeIDs[j]
				break
			}
		}
		c.typeIDs = append(c.typeIDs, id)
	}
	for name, h := range o.Hooks {
		e, ok := m.Exports[name]
		if !ok || e.Kind != KindFunc || int(e.Index) < m.ImportedFuncs {
			return nil, fmt.Errorf("wasm: no function %q to hook", name)
		}
		c.hooks[int(e.Index)] = Hook{ID: len(inst.hooks), CanReturn: h.CanReturn, Arg: h.Arg, AtLeast: h.AtLeast}
		inst.hooks = append(inst.hooks, h.Func)
	}
	for _, im := range m.Imports {
		if im.Kind != KindFunc {
			continue
		}
		var h HostFunc
		if o.Import != nil {
			h = o.Import(im.Module, im.Name, m.Types[im.Type])
		}
		if h == nil {
			return nil, fmt.Errorf("wasm: nothing for import %s.%s", im.Module, im.Name)
		}
		inst.host = append(inst.host, h)
	}

	st := c.preamble(m.ImportedFuncs)
	c.starts = append(c.starts, st.imports...)
	for fn := m.ImportedFuncs; fn < len(m.Funcs); fn++ {
		c.starts = append(c.starts, c.pos())
		if c.function(fn); c.err != nil {
			return nil, c.err
		}
	}
	if p := c.problem(); p != "" {
		return nil, errors.New("wasm: " + p)
	}
	for _, f := range c.calls {
		switch f.target {
		case stubCopy:
			c.link(f.pos, st.copy)
		case stubFill:
			c.link(f.pos, st.fill)
		default:
			c.link(f.pos, c.starts[f.target])
		}
	}
	code, unit := c.bytes()
	mapped, err := jitmem.Map((len(code) + 1<<16) &^ (1<<16 - 1))
	if err != nil {
		return nil, err
	}
	jitmem.BeginWrite()
	copy(mapped, code)
	jitmem.EndWrite(unsafe.Pointer(&mapped[0]), len(code))
	inst.code = mapped
	defer func() {
		if result == nil {
			inst.Close()
		}
	}()
	base := uintptr(unsafe.Pointer(&mapped[0]))
	for _, s := range c.starts {
		inst.starts = append(inst.starts, base+uintptr(s*unit))
	}
	inst.resume, inst.task = base+uintptr(st.resume*unit), base+uintptr(st.task*unit)

	inst.ctx = make([]uint64, ctxGlobals+len(m.Globals))
	inst.ctx[ctxMem] = uint64(uintptr(unsafe.Pointer(unsafe.SliceData(o.Memory))))
	inst.ctx[ctxMemBytes] = uint64(len(o.Memory))
	inst.ctx[ctxMemPages] = uint64(len(o.Memory) / pageSize)
	for i, g := range m.Globals {
		v, err := inst.constant(g.Init)
		if err != nil {
			return nil, err
		}
		inst.ctx[ctxGlobals+i] = v
	}
	if len(m.Tables) == 1 {
		inst.table = make([]tableEntry, m.Tables[0].Min)
		for i := range inst.table {
			inst.table[i].typeID = math.MaxUint64
		}
		inst.ctx[ctxTable] = uint64(uintptr(unsafe.Pointer(unsafe.SliceData(inst.table))))
		inst.ctx[ctxTableLen] = uint64(len(inst.table))
	}
	for _, e := range m.Elems {
		if e.Passive {
			continue
		}
		at, ok := e.Offset.offset(len(e.Funcs), len(inst.table))
		if !ok {
			return nil, errors.New("wasm: elements outside the table")
		}
		for i, fn := range e.Funcs {
			if int(fn) >= len(m.Funcs) {
				return nil, errors.New("wasm: element that is no function")
			}
			inst.table[at+i] = tableEntry{uint64(inst.starts[fn]), uint64(c.typeIDs[m.Funcs[fn]])}
		}
	}
	for _, d := range m.Datas {
		if !d.Passive {
			copy(o.Memory[d.Offset.Value:], d.Bytes)
		}
	}
	if m.Start >= 0 {
		if _, err := inst.NewTask().Call(m.Start); err != nil {
			return nil, err
		}
	}
	return inst, nil
}

// With no imported globals, an active segment's offset must be an i32.const.
func (c Const) offset(size, limit int) (int, bool) {
	return int(c.Value), c.Op == 0x41 && size <= limit && c.Value <= uint64(limit-size)
}

func (inst *Instance) constant(c Const) (uint64, error) {
	switch c.Op {
	case 0x41, 0x42, 0x43, 0x44:
		return c.Value, nil
	case 0xd2:
		if int(c.Value) < len(inst.starts) {
			return uint64(inst.starts[c.Value]), nil
		}
	case 0xd0:
		return 0, nil
	}
	return 0, errors.New("wasm: constant that depends on an import")
}

// Close gives the code's memory back. No task may be running.
func (inst *Instance) Close() {
	if inst.code != nil {
		jitmem.Unmap(inst.code)
		inst.code = nil
	}
}

// Func returns the index of an exported function.
func (inst *Instance) Func(name string) (int, bool) {
	e, ok := inst.Module.Exports[name]
	return int(e.Index), ok && e.Kind == KindFunc
}

// Global returns the value of an exported global.
func (inst *Instance) Global(name string) (uint64, bool) {
	e, ok := inst.Module.Exports[name]
	if !ok || e.Kind != KindGlobal || int(e.Index) >= len(inst.Module.Globals) {
		return 0, false
	}
	return inst.ctx[ctxGlobals+int(e.Index)], true
}

// NewTask makes a task.
func (inst *Instance) NewTask() *Task {
	t := &Task{inst: inst, stack: make([]byte, inst.stack)}
	t.sp = t.top()
	return t
}

func (t *Task) top() uintptr {
	return (uintptr(unsafe.Pointer(&t.stack[0])) + uintptr(len(t.stack))) &^ 15
}

// StackArg returns general argument 8+i of the import that the host is
// running for the task.
func (t *Task) StackArg(i int) uint64 {
	return t.words(t.sp + savedFrame + 8*uintptr(i+stackArgSkip+t.skip))[0]
}

// words is the task's stack from address at on.
func (t *Task) words(at uintptr) []uint64 {
	b := t.stack[at-uintptr(unsafe.Pointer(&t.stack[0])):]
	return unsafe.Slice((*uint64)(unsafe.Pointer(&b[0])), len(b)/8)
}

// A Trap is a fault of the module's code.
type Trap struct{ Code int }

func (t *Trap) Error() string {
	if t.Code < len(trapNames) {
		return "wasm: " + trapNames[t.Code]
	}
	return "wasm: trap"
}

// begin puts the frame of a call of fn below sp: the task's saved registers,
// all zero, and the place where a task begins as the address to return to.
func (t *Task) begin(sp uintptr, fn int, args []uint64) (uintptr, error) {
	if fn < 0 || fn >= len(t.inst.starts) || len(args) > 8 {
		return 0, errors.New("wasm: no such function, or too many arguments")
	}
	if sp < uintptr(unsafe.Pointer(&t.stack[0]))+stackReserve+savedFrame {
		return 0, &Trap{trapStack}
	}
	sp -= savedFrame
	frame := t.words(sp)[:savedFrame/8]
	clear(frame)
	frame[savedReturn] = uint64(t.inst.task)
	return sp, nil
}

// Call runs function fn on the task until it returns. Imports and hooks run
// on the calling goroutine in between; they may call the task again, or
// keep the task waiting for as long as they like, or never return.
func (t *Task) Call(fn int, args ...uint64) (uint64, error) {
	outer := t.sp
	sp, err := t.begin(outer, fn, args)
	if err != nil {
		return 0, err
	}
	t.sp = sp
	defer func() { t.sp = outer }()
	var a [16]uint64
	copy(a[:], args)
	return t.inst.run(t, uint64(t.inst.starts[fn]), a, false)
}

// Go makes the task start over: it runs fn(args) on an empty stack when it
// runs next, which is when Run is called with it or another task switches
// to it.
func (t *Task) Go(fn int, args ...uint64) error {
	sp, err := t.begin(t.top(), fn, args)
	if err != nil {
		return err
	}
	t.sp, t.skip, t.parked = sp, 0, false
	t.target = uint64(t.inst.starts[fn])
	t.args = [16]uint64{}
	copy(t.args[:], args)
	return nil
}

// Switch is for an import of the running task t: it leaves t waiting in the
// import and has next run instead. When a task later switches back to t, the
// import returns the value of that switch. A task that waits in no import
// begins its function, and the value is not used.
func (t *Task) Switch(next *Task, value uint64) {
	if next == t {
		return
	}
	if next.parked {
		next.args = [16]uint64{value}
	}
	t.inst.next = next
}

// Run runs task t, which Go prepared, and whatever tasks the host functions
// switch to, until the function of one of them returns or one traps.
func (inst *Instance) Run(t *Task) (uint64, error) {
	return inst.run(t, t.target, t.args, true)
}

// run runs t, beginning or continuing with a in the argument registers,
// until a function called by a task stub returns: the task's own, or the one
// that Call put on top of the stack. Only at the top may tasks switch.
func (inst *Instance) run(t *Task, target uint64, a [16]uint64, top bool) (uint64, error) {
	ctx := inst.ctx
	for {
		copy(ctx[ctxArgs:ctxArgs+16], a[:])
		ctx[ctxTarget] = target
		ctx[ctxSP] = uint64(t.sp)
		ctx[ctxLimit] = uint64(uintptr(unsafe.Pointer(&t.stack[0]))) + stackReserve
		swap(inst.resume, unsafe.Pointer(&ctx[0]))
		t.sp = uintptr(ctx[ctxSP])
		kind, which := ctx[ctxExit], ctx[ctxExitArg]
		copy(a[:], ctx[ctxArgs:ctxArgs+16])
		ctx[ctxExitArg] = 0
		switch kind {
		case exitDone:
			return a[0], nil
		case exitImport:
			skip := t.skip
			t.skip = 0
			inst.host[which](t, a[:])
			t.skip = skip
			if next := inst.next; next != nil {
				if !top {
					panic("wasm: a switch of tasks inside a call")
				}
				inst.next = nil
				t.parked, next.parked = true, false
				t, target, a = next, next.target, next.args
			}
		case exitHook:
			skip := t.skip
			t.skip = hookArgSkip
			answered := inst.hooks[which](t, a[:])
			t.skip = skip
			if answered {
				ctx[ctxExitArg] = 1
			}
		default:
			return 0, &Trap{int(which)}
		}
	}
}
