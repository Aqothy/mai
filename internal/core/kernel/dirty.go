package kernel

import "slices"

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

func insert(s []int, x int) []int {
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

// touch marks t changed: its own rules, its slot's (which read its session, queue and
// effects), its ancestors' (whether they settled), its chat's (who has the floor) and, under
// MaxRunning, its tree's.
func (s *State) touch(t ThreadID) {
	s.dirty.changed = insert(s.dirty.changed, int(t))
	if s.dirty.all {
		return
	}
	s.dirty.warm = true
	s.dirty.thread(int(t))
	s.dirty.proc(s.slot(t))
	for p := s.Threads[t].Parent; p != NoThread && !mut("dirty-skips-ancestors"); p = s.Threads[p].Parent {
		s.dirty.thread(int(p))
	}
	// The chat's floor, and the tree's count of turns agents run (MaxRunning).
	chat, root := s.Threads[t].Chat, s.root(t)
	for u := range ThreadID(len(s.Threads)) {
		if u != t && (s.Threads[u].Chat == chat && !mut("dirty-skips-chat") || s.MaxRunning > 0 && s.root(u) == root) {
			s.dirty.thread(int(u))
		}
	}
}

// touchProc marks a process slot changed, and with it every thread on it. A thread the
// change alters is touched by the caller.
func (s *State) touchProc(slot int) {
	if s.dirty.all {
		return
	}
	s.dirty.proc(slot)
	if !s.Shared {
		s.dirty.thread(slot)
		return
	}
	for t := range s.Threads {
		s.dirty.thread(t)
	}
}

// reconcile runs the rules of the dirty threads and slots, then the warm set's, until
// nothing changes.
func (s *State) reconcile(b *Batch) {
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
			if s.reconcileThread(ThreadID(d.cur), b) {
				changed = true
				s.touch(ThreadID(d.cur))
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
		d.threads, d.nextThreads = d.nextThreads, nil
		d.procs, d.nextProcs = d.nextProcs, nil
	}
}
