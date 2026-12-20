package kernel

import (
	"cmp"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// dirty is a step's dirty set: the threads and process slots whose rules may fire because
// the step changed something they read. Rules run in the order a full pass takes them
// (threads, then slots, each ascending; what a rule dirties behind the cursor waits for the
// next round), so reconciling only the dirty ones gives the full pass's state and batch.
// The checker asserts that against StepAll on every step.
type dirty struct {
	all         bool  // StepAll: every thread and slot, every round
	changed     []int // threads the step changed, ascending
	procPhase   bool
	warm        bool // a thread changed since the warm set was last trimmed
	cur         int
	threads     []int // this round's, ascending
	procs       []int
	nextThreads []int
	nextProcs   []int
}

func (d *dirty) reset(all bool) {
	d.all = all
	d.procPhase = false
	d.warm = false
	d.cur = -1
	d.changed = d.changed[:0]
	d.threads = d.threads[:0]
	d.procs = d.procs[:0]
	d.nextThreads = d.nextThreads[:0]
	d.nextProcs = d.nextProcs[:0]
}

// insert adds x to the ascending s, once.
func insert[T cmp.Ordered](s []T, x T) []T {
	if i, found := slices.BinarySearch(s, x); !found {
		return slices.Insert(s, i, x)
	}
	return s
}

func (d *dirty) thread(t int) {
	if !d.procPhase && t > d.cur {
		d.threads = insert(d.threads, t)
	} else {
		d.nextThreads = insert(d.nextThreads, t)
	}
}

func (d *dirty) proc(slot int) {
	if !d.procPhase || slot > d.cur {
		d.procs = insert(d.procs, slot)
	} else {
		d.nextProcs = insert(d.nextProcs, slot)
	}
}

// noteChanged records that the step changed t, for Contained, without running any rule: what
// changed is read by none.
func (s *State) noteChanged(t model.ThreadID) {
	s.dirty.changed = insert(s.dirty.changed, int(t))
}

// touch marks t changed: its own rules, its sessions' slots (which read its sessions, queue
// and effects), its ancestors' (whether they settled) and, under MaxRunning, its tree's.
func (s *State) touch(t model.ThreadID) {
	s.noteChanged(t)
	if s.dirty.all {
		return
	}
	s.dirty.warm = true
	s.dirty.thread(int(t))
	s.alive(t)
	for _, p := range s.Threads[t].Parts {
		if !mut("dirty-skips-slots") {
			s.dirty.proc(s.slot(p))
		}
	}
	for p := s.Threads[t].Parent; p != model.NoThread && !mut("dirty-skips-ancestors"); p = s.Threads[p].Parent {
		s.dirty.thread(int(p))
	}
	if s.MaxRunning > 0 && (s.Threads[t].Parent != model.NoThread || len(s.Threads[t].Children) > 0) {
		for _, u := range s.subtree(s.root(t)) {
			if u != t {
				s.dirty.thread(int(u))
			}
		}
	}
}

// touchProc marks a process slot changed, and with it the threads of the sessions on it. A
// thread the change alters is touched by the caller.
func (s *State) touchProc(slot int) {
	if s.dirty.all {
		return
	}
	s.dirty.proc(slot)
	for _, p := range s.slotView(slot) {
		if s.Parts[p].Slot == slot {
			s.dirty.thread(int(s.Parts[p].Thread))
		}
	}
}

// reconcile runs the rules of the dirty threads and slots, then the warm set's, until
// nothing changes.
func (s *State) reconcile(b *model.Batch) {
	d := &s.dirty
	for round := 0; ; round++ {
		if round > MaxRounds {
			panic("kernel: rules did not reach a fixpoint")
		}
		if d.all {
			d.threads, d.procs = d.threads[:0], d.procs[:0]
			for t := range s.Threads {
				d.threads = append(d.threads, t)
			}
			for slot := range s.Procs {
				d.procs = append(d.procs, slot)
			}
		}
		changed := false
		d.procPhase, d.cur = false, -1
		for len(d.threads) > 0 {
			d.cur, d.threads = d.threads[0], d.threads[1:]
			if s.reconcileThread(model.ThreadID(d.cur), b) {
				changed = true
				s.touch(model.ThreadID(d.cur))
			}
		}
		d.procPhase, d.cur = true, -1
		for len(d.procs) > 0 {
			d.cur, d.procs = d.procs[0], d.procs[1:]
			if s.reconcileProc(d.cur, b) {
				changed = true
				s.touchProc(d.cur)
			}
		}
		// The warm set is one rule over every thread, so it runs once a round, after the rest.
		if d.all || d.warm {
			d.warm = false
			if s.trimWarm(b) {
				changed = true
			}
		}
		if !changed {
			return
		}
		d.threads, d.nextThreads = d.nextThreads, d.threads[:0]
		d.procs, d.nextProcs = d.nextProcs, d.procs[:0]
	}
}
