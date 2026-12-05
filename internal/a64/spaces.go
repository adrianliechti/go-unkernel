//go:build arm64 || amd64

package a64

// keptSpaces is how many address spaces besides the one that runs an engine
// keeps the entries of its tables of. The kernel switches back to one of
// them and says whether anything of it changed meanwhile (kw_switch_pgd),
// and if nothing did, the engine puts the entries back where they were:
// two programs that take turns, as the two ends of a pipe do, do not look
// each page and each block up again after every turn, one exit from
// translated code at a time.
const keptSpaces = 3

// keptEntries is the most entries of its tables that the engine keeps of
// an address space that it leaves. One that has more is forgotten, as every
// one was before, so that a switch copies little: copying many entries costs
// more than finding again the few that the address space uses until the
// next switch.
const keptEntries = 1024

// A keptSpace is what the engine keeps of an address space that does not run:
// the entries in use of its table of pages and of its executable pages
// when it was left, where they were. Of the table of pages it keeps what
// lets translated code load, not what lets it store: the first store into
// each page after a switch fills that in again, which tells whoever has to
// hear of stores into the page (find, the translators of the guest's other
// CPUs and of the other architecture), as every switch did before. Nor its
// jump cache: that has an entry for each block that ran, many more than
// the next turn needs, which find puts back a page at a time (lead).
type keptSpace struct {
	pgd     uint64 // its page tables, or noPage for none
	changes uint64 // Engine.changes when it was left
	left    uint64 // when that was
	tlb     []keptEntry[tlbEntry]
	x       []keptEntry[xEntry]
	ran     []keptEntry[uint64]
}

// A keptEntry is an entry of a table and its place.
type keptEntry[E any] struct {
	at    uint32
	entry E
}

// keeps is the place in kept of the address space whose page tables are at
// pgd, or -1.
func (e *Engine) keeps(pgd uint64) int {
	for i := range e.kept {
		if e.kept[i].pgd == pgd && pgd != noPage {
			return i
		}
	}
	return -1
}

// use makes the address space whose page tables are at pgd the one that
// runs. The engine keeps the entries in use of the one that ran, and puts
// back those that it kept of the next one: the kernel flushes that before
// it runs code from it again if anything of it changed meanwhile. No entry
// to store through is left anywhere (forget).
func (e *Engine) use(pgd uint64) {
	if pgd == e.PGD {
		return
	}
	e.Stats.Switches++
	next := e.keeps(pgd)
	// One that has nothing in its tables, as one that ended has, takes no
	// place of another's.
	if e.PGD != noPage && len(e.tlbUsed.at)+len(e.xUsed.at) > 0 {
		if at := e.vacant(next); at >= 0 {
			e.save(&e.kept[at])
		}
	}
	e.forget()
	e.PGD = pgd
	if next >= 0 {
		e.Stats.Kept++
		e.restore(&e.kept[next])
		e.kept[next].pgd = noPage
	}
}

// vacant is the place in kept, other than not, for the address space that
// runs: one that keeps none, or the one that has waited longest.
func (e *Engine) vacant(not int) int {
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

// save keeps the entries in use of the address space that runs in sp, but
// for those to store through, if there are few enough: else sp stays as it
// was.
func (e *Engine) save(sp *keptSpace) {
	if len(e.tlbUsed.at)+len(e.xUsed.at) > keptEntries {
		return
	}
	sp.pgd, sp.changes, sp.left = e.PGD, e.changes, e.Stats.Switches
	sp.tlb, sp.x, sp.ran = sp.tlb[:0], sp.x[:0], sp.ran[:0]
	for _, i := range e.tlbUsed.at {
		if t := e.st.tlb[i]; !noTag(t.rtag, uint64(i)) {
			t.wtag = noPage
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
}

// restore puts the entries that sp keeps back in the tables, which are
// empty: those that say where code is only if no code that they may lead to
// changed since.
func (e *Engine) restore(sp *keptSpace) {
	for _, k := range sp.tlb {
		e.st.tlb[k.at] = k.entry
		e.tlbUsed.add(k.at, e.tlbEmpty)
	}
	if sp.changes != e.changes {
		return
	}
	for _, k := range sp.x {
		e.xtab[k.at] = k.entry
		e.xUsed.add(k.at, e.xEmpty)
	}
	for _, k := range sp.ran {
		e.ran[k.at] = k.entry
		e.ranUsed = append(e.ranUsed, uint16(k.at))
	}
}

// forgetAll empties every table, and keeps nothing of any address space.
func (e *Engine) forgetAll() {
	for i := range e.kept {
		e.kept[i].pgd = noPage
	}
	e.forget()
}
