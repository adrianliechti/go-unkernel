//go:build amd64 || arm64

package x64

// keptSpaces is how many address spaces besides the one that runs the
// engine keeps the entries of its tables of: the kernel switches back to
// one of them and says whether anything of it changed meanwhile, and if
// nothing did, the engine puts the entries back where they were (as the
// AArch64 translator does, internal/a64).
const keptSpaces = 3

// keptEntries is the most entries of its tables that the engine keeps of
// an address space that it leaves: one that has more is forgotten, so that
// a switch copies little.
const keptEntries = 1024

// A keptSpace is what the engine keeps of an address space that does not
// run: the entries in use of its table of pages and of its executable
// pages when it was left, where they were. Of the table of pages it keeps
// what lets translated code load, not what lets it store, and not its jump
// cache, which find puts back a page at a time (lead), as the AArch64
// translator does.
type keptSpace struct {
	pgd     uint64 // its page tables, or noPage for none
	changes uint64 // engine.changes when it was left
	left    uint64 // when that was
	tlb     []keptEntry[tlbEntry]
	x       []keptEntry[xEntry]
	ran     []keptEntry[uint64]
	tailed  []keptEntry[uint64]
}

// A keptEntry is an entry of a table and its place.
type keptEntry[E any] struct {
	at    uint32
	entry E
}

// keeps is the place in kept of the address space whose page tables are at
// pgd, or -1.
func (e *engine) keeps(pgd uint64) int {
	for i := range e.kept {
		if e.kept[i].pgd == pgd && pgd != noPage {
			return i
		}
	}
	return -1
}

// use makes the address space whose page tables are at pgd, in the same
// physical memory, the one that runs. The engine keeps the entries in use of
// the one that ran, and puts back those that it kept of the next one: the
// kernel flushes that before it runs code from it again if anything of it
// changed meanwhile. No entry to store through is left anywhere (forget).
func (e *engine) use(pgd uint64) {
	e.stats.Switches++
	next := e.keeps(pgd)
	// One that has nothing in its tables, as one that ended has, takes no
	// place of another's.
	if e.pgd != noPage && len(e.tlbUsed.at)+len(e.xUsed.at) > 0 {
		if at := e.vacant(next); at >= 0 {
			e.stash(&e.kept[at])
		}
	}
	e.forget()
	e.pgd = pgd
	if next >= 0 {
		e.stats.Kept++
		e.unstash(&e.kept[next])
		e.kept[next].pgd = noPage
	}
}

// vacant is the place in kept, other than not, for the address space that
// runs: one that keeps none, or the one that has waited longest.
func (e *engine) vacant(not int) int {
	at := -1
	for i := range e.kept {
		switch {
		case i == not:
		case e.kept[i].pgd == noPage:
			return i
		case at < 0 || e.kept[i].left < e.kept[at].left:
			at = i
		}
	}
	return at
}

// stash keeps the entries in use of the address space that runs in sp, but
// for those to store through, if there are few enough: else sp stays as it
// was.
func (e *engine) stash(sp *keptSpace) {
	if len(e.tlbUsed.at)+len(e.xUsed.at) > keptEntries {
		return
	}
	sp.pgd, sp.changes, sp.left = e.pgd, e.changes, e.stats.Switches
	sp.tlb, sp.x, sp.ran, sp.tailed = sp.tlb[:0], sp.x[:0], sp.ran[:0], sp.tailed[:0]
	for _, i := range e.tlbUsed.at {
		if t, empty := e.st.tlb[i], emptyTag(uint64(i)); t.rtag != empty {
			t.wtag = empty
			sp.tlb = append(sp.tlb, keptEntry[tlbEntry]{i, t})
		}
	}
	for _, i := range e.xUsed.at {
		if x := e.xtab[i]; x.vpn != noPage {
			sp.x = append(sp.x, keptEntry[xEntry]{i, x})
		}
	}
	for _, w := range e.ranUsed {
		if e.ran[w] != 0 {
			sp.ran = append(sp.ran, keptEntry[uint64]{uint32(w), e.ran[w]})
		}
	}
	for _, w := range e.tailedUsed {
		if e.tailed[w] != 0 {
			sp.tailed = append(sp.tailed, keptEntry[uint64]{uint32(w), e.tailed[w]})
		}
	}
}

// unstash puts the entries that sp keeps back in the tables, which are
// empty: those that say where code is only if no code that they may lead to
// changed since.
func (e *engine) unstash(sp *keptSpace) {
	for _, k := range sp.tlb {
		e.st.tlb[k.at] = k.entry
		e.tlbUsed.add(k.at, func(i uint32) bool {
			t, empty := &e.st.tlb[i], emptyTag(uint64(i))
			return t.rtag == empty && t.wtag == empty
		})
	}
	if sp.changes != e.changes {
		return
	}
	for _, k := range sp.x {
		e.xtab[k.at] = k.entry
		e.xUsed.add(k.at, func(i uint32) bool { return e.xtab[i].vpn == noPage })
	}
	for _, k := range sp.ran {
		e.ran[k.at] = k.entry
		e.ranUsed = append(e.ranUsed, uint16(k.at))
	}
	for _, k := range sp.tailed {
		e.tailed[k.at] = k.entry
		e.tailedUsed = append(e.tailedUsed, uint16(k.at))
	}
}

// forgetAll empties every table, and keeps nothing of any address space.
func (e *engine) forgetAll() {
	for i := range e.kept {
		e.kept[i].pgd = noPage
	}
	e.forget()
}
