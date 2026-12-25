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
	again       bool  // something was touched since the round began
	warm        bool  // a thread changed since the warm set was last trimmed
	cur         int
	threads     []int // this round's, ascending
	procs       []int
	nextThreads []int
	starts      []int // slots whose start a deleted thread may have been the last to wait for
}

func (d *dirty) reset(all bool) {
	d.all, d.warm, d.cur = all, false, -1
	d.changed, d.threads, d.procs, d.nextThreads, d.starts = d.changed[:0], d.threads[:0], d.procs[:0], d.nextThreads[:0], d.starts[:0]
}

func insert[T cmp.Ordered](s []T, x T) []T {
	if i, found := slices.BinarySearch(s, x); !found {
		return slices.Insert(s, i, x)
	}
	return s
}

func (d *dirty) thread(t int) {
	if t > d.cur {
		d.threads = insert(d.threads, t)
	} else {
		d.nextThreads = insert(d.nextThreads, t)
	}
}

// noteChanged records that the step changed t, for Contained, without running any rule: what
// changed is read by none.
func (s *State) noteChanged(t model.ThreadID) {
	s.dirty.changed = insert(s.dirty.changed, int(t))
}

// touch marks t changed: its own rules, its sessions' slots (which read its sessions, queue
// and effects) and its ancestors' (whether they settled).
func (s *State) touch(t model.ThreadID) {
	s.noteChanged(t)
	s.dirty.again = true
	if s.dirty.all {
		return
	}
	s.dirty.warm = true
	s.dirty.thread(int(t))
	x := s.index()
	for _, p := range s.Threads[t].Parts {
		x.live = insert(x.live, p)
		s.dirty.procs = insert(s.dirty.procs, s.Parts[p].Slot)
	}
	for p := s.Threads[t].Parent; p != model.NoThread; p = s.Threads[p].Parent {
		s.dirty.thread(int(p))
	}
}

// touchProc marks a process slot changed, and with it the threads of the sessions on it. A
// thread the change alters is touched by the caller.
func (s *State) touchProc(slot int) {
	if s.dirty.all {
		return
	}
	s.dirty.procs = insert(s.dirty.procs, slot)
	for _, p := range s.onSlot(slot) {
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
		if round > MaxRounds+len(s.Threads) {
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
		d.again = false
		d.cur = -1
		for len(d.threads) > 0 {
			d.cur, d.threads = d.threads[0], d.threads[1:]
			s.reconcileThread(model.ThreadID(d.cur), b)
		}
		for len(d.procs) > 0 {
			var slot int
			slot, d.procs = d.procs[0], d.procs[1:]
			s.reconcileProc(slot, b)
		}
		// These look across threads, so they wait until the rest have settled: a reply still to come makes
		// its thread active, and may need the process that starts.
		for ; len(d.starts) > 0 && !d.again; d.starts = d.starts[1:] {
			// A start that hangs has no session yet to end it by (abandoned).
			if slot := d.starts[0]; s.Procs[slot].State == model.PStarting && !slices.ContainsFunc(s.Procs[slot].Parts, s.wants) {
				s.kill(slot)
				d.procs, d.again = insert(d.procs, slot), true
			}
		}
		if (d.all || d.warm) && !d.again {
			d.warm = false
			s.trimWarm(b)
		}
		if !d.again {
			return
		}
		d.threads, d.nextThreads = d.nextThreads, d.threads[:0]
	}
}
