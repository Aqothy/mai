package kernel

import (
	"fmt"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Contained steps in and runs check on the result, as the daemon runs its self-checks
// (State.Asserts) before every commit. If the step panics or check fails, the step is
// undone, the threads it changed are frozen, and the returned batch holds only the freeze:
// everything else carries on. A failure that changed no thread is returned with an empty
// batch: the daemon then stops, and its restart is the cure (a process-level step doesn't
// recur after one).
func (s *State) Contained(in model.Input, check func(s *State, b model.Batch) error) (model.Batch, error) {
	b, changed, err := s.try(in)
	if err == nil {
		err = check(s, b)
	}
	if err == nil {
		return b, nil
	}
	s.rollback(&s.undo)
	s.dirty = dirty{}
	s.begin()
	var fb model.Batch
	defer func() { s.undo.on = false }()
	// A thread the step made is gone with it.
	changed = slices.DeleteFunc(changed, func(t int) bool { return t >= len(s.Threads) || !s.Threads[t].Exists })
	if len(changed) == 0 {
		return model.Batch{}, err
	}
	if in.Kind == model.ICommand && in.Seq == s.Clients[in.Client].LastSeq+1 {
		// The command is used up, with the freeze as its result, so a retry stops.
		s.client(in.Client).LastSeq = in.Seq
		fb.Replies = append(fb.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: model.RFrozen})
	}
	for _, t := range changed {
		s.freeze(model.ThreadID(t), &fb)
	}
	for _, t := range changed {
		for _, p := range s.Threads[t].Parts {
			s.reconcileProc(s.slot(p), &fb) // a per-session process's kill
		}
	}
	s.changes(&fb)
	return fb, err
}

func (s *State) try(in model.Input) (b model.Batch, changed []int, err error) {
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
func (s *State) freeze(t model.ThreadID, b *model.Batch) {
	th := s.thread(t)
	th.Hold = model.HoldFrozen
	s.dropInflight(func(e model.Effect) bool { return e.Thread == t })
	for _, p := range th.Parts {
		pt := s.part(p)
		pt.Cut, pt.AutoContinued = model.CutNone, false
		if pt.Session == model.SOpening || pt.Session == model.SClosing {
			pt.Session = model.SNone
		}
		proc := s.proc(s.slot(p))
		if proc.State == model.PUp && pt.Running != 0 {
			e := s.effect(model.EInterrupt, p)
			e.Turn = pt.Running
			s.issue(b, e)
		}
		if s.perSession(p) && proc.State != model.PDown {
			proc.KillGen, pt.ForceGen = proc.Gen, proc.Gen
		}
	}
}

// frozenEvent takes an event for a frozen thread: only what keeps the kernel's own
// bookkeeping true (an effect's outcome, its turn's end) is applied.
func (s *State) frozenEvent(in model.Input) {
	switch in.Ev {
	case model.EvDone, model.EvFailed:
		s.takeInflight(in.Effect, anyEffect)
	case model.EvTurnEnded:
		if s.Parts[in.Part].Running == in.Turn {
			s.endTurn(in.Part)
		}
	}
}
