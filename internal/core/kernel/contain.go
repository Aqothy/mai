package kernel

import (
	"fmt"
	"slices"
)

// Contained steps in and runs check on the result, as the daemon runs its self-checks
// (State.Asserts) before every commit. If the step panics or check fails, the step is
// undone, the threads it changed are frozen, and the returned batch holds only the freeze:
// everything else carries on. A failure that changed no thread is returned with an empty
// batch: the daemon then stops, and its restart is the cure (a process-level step doesn't
// recur after one).
func (s *State) Contained(in Input, check func(s *State, before int, b Batch) error) (Batch, error) {
	b, changed, err := s.try(in)
	if err == nil {
		err = check(s, s.undo.deliveries.n, b)
	}
	if err == nil {
		return b, nil
	}
	s.rollback(&s.undo)
	s.dirty = dirty{}
	s.begin()
	var fb Batch
	defer func() { s.undo.on = false }()
	changed = slices.DeleteFunc(changed, func(t int) bool { return !s.Threads[t].Exists })
	if len(changed) == 0 {
		return Batch{}, err
	}
	if in.Kind == ICommand && in.Seq == s.Clients[in.Client].LastSeq+1 {
		// The command is used up, with the freeze as its result, so a retry stops.
		s.client(in.Client).LastSeq = in.Seq
		fb.Replies = append(fb.Replies, Reply{in.Client, in.Seq, RFrozen})
	}
	for _, t := range changed {
		s.freeze(ThreadID(t), &fb)
	}
	for _, t := range changed {
		for _, p := range s.Threads[t].Parts {
			s.reconcileProc(s.slot(p), &fb) // a per-session process's kill
		}
	}
	s.changes(&fb)
	return fb, err
}

func (s *State) try(in Input) (b Batch, changed []int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kernel panic: %v", r)
			changed = s.dirty.changed
		}
	}()
	b, changed = s.step(in, false)
	return b, changed, nil
}

// freeze stops a thread the plainest way, with no rule of its own: its turns are interrupted,
// per-session processes are ended, and nothing else about it changes until it is rebuilt.
// Effects it had in flight are dropped, so their outcomes change nothing.
func (s *State) freeze(t ThreadID, b *Batch) {
	th := s.thread(t)
	th.Hold = HoldFrozen
	s.dropInflight(func(e Effect) bool { return e.Thread == t })
	for _, p := range th.Parts {
		pt := s.part(p)
		pt.Cut, pt.AutoContinued = CutNone, false
		if pt.Session == SOpening || pt.Session == SClosing {
			pt.Session = SNone
		}
		proc := s.proc(s.slot(p))
		if proc.State == PUp && pt.Running != 0 {
			e := s.effect(EInterrupt, p)
			e.Turn = pt.Running
			s.issue(b, e)
		}
		if !s.Shared && proc.State != PDown {
			proc.KillGen, pt.ForceGen = proc.Gen, proc.Gen
		}
	}
}

// frozenEvent takes an event for a frozen thread: only what keeps the kernel's own
// bookkeeping true (an effect's outcome, its turn's end) is applied.
func (s *State) frozenEvent(in Input) {
	switch in.Ev {
	case EvDone, EvFailed:
		s.takeInflight(in.Effect, anyEffect)
	case EvTurnEnded:
		if s.Parts[in.Part].Running == in.Turn {
			s.endTurn(in.Part)
		}
	}
}
