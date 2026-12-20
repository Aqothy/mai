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
	changed = slices.Clone(changed)
	s.rollback(&s.undo)
	s.dirty.reset(false)
	s.begin()
	var fb model.Batch
	defer func() {
		s.undo.on = false
	}()
	// A thread the step made is gone with it.
	changed = slices.DeleteFunc(changed, func(t int) bool { return t >= len(s.Threads) || !s.Threads[t].Exists })
	if len(changed) == 0 {
		return model.Batch{}, err
	}
	if in.Kind == model.ICommand && in.Client >= 0 {
		grow(&s.Clients, in.Client)
		if in.Seq == s.Clients[in.Client].LastSeq+1 {
			// The command is used up, with the freeze as its result, so a retry stops.
			s.client(in.Client).LastSeq = in.Seq
			s.recordClientResult(in.Client, in.Seq, model.RFrozen)
			fb.Replies = append(fb.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: model.RFrozen})
		}
	}
	for _, t := range changed {
		s.freeze(model.ThreadID(t), &fb)
		s.touch(model.ThreadID(t))
	}
	// Reconcile the frozen threads and their parents/slots: a frozen child that owes a reply
	// notifies its parent, and a per-session process's kill goes out.
	s.reconcile(&fb)
	if s.idx != nil {
		s.idx.live = slices.DeleteFunc(s.idx.live, s.dormant)
	}
	s.changes(&fb)
	if s.idx != nil {
		s.idx.wakeValid = false
	}
	fb.Wake = s.cachedWake()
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

// freeze stops a thread the plainest way, with no rule of its own: per-session processes are
// ended, shared-process turns are interrupted and their open requests cancelled so they can
// finish, and nothing else about it changes until it is rebuilt or deleted. Effects it had in
// flight are dropped, so their outcomes change nothing.
func (s *State) freeze(t model.ThreadID, b *model.Batch) {
	th := s.thread(t)
	th.Hold = model.HoldFrozen
	// Keep in-flight ERespond effects on shared processes so their outcomes still close the
	// request; everything else in flight for t is dropped.
	s.dropInflight(func(e model.Effect) bool {
		return e.Thread == t && (e.Kind != model.ERespond || e.Part == model.NoPart || s.perSession(e.Part))
	})
	for _, p := range th.Parts {
		pt := s.part(p)
		pt.Cut, pt.AutoContinued = model.CutNone, false
		if pt.Session == model.SOpening || pt.Session == model.SClosing {
			pt.Session = model.SNone
		}
		slot := s.slot(p)
		proc := s.proc(slot)
		if s.perSession(p) {
			if proc.State != model.PDown {
				proc.KillGen, pt.ForceGen = proc.Gen, proc.Gen
			}
			continue
		}
		if proc.State != model.PUp || s.draining(slot) {
			continue
		}
		if pt.Running != 0 {
			turn := s.turn(pt.Running)
			turn.Stopping = true
			if !turn.Interrupted {
				turn.Interrupted = true
				e := s.effect(model.EInterrupt, p)
				e.Turn = pt.Running
				s.issue(b, e)
			}
		}
		for _, r := range s.Asking {
			rq := s.Requests[r]
			if rq.Part != p || rq.State != model.ReqOpen {
				continue
			}
			if rq.Answer == "" {
				s.request(r).Answer = model.Cancelled
			}
			s.request(r).State = model.ReqAnswering
			e := s.effect(model.ERespond, p)
			e.Request = r
			s.issue(b, e)
		}
	}
}

// frozenEvent takes an event for a frozen thread: only what keeps the kernel's own
// bookkeeping true (an effect's outcome, a request closing, its turn's end) is applied.
func (s *State) frozenEvent(in model.Input) {
	switch in.Ev {
	case model.EvDone, model.EvFailed:
		if e, ok := s.takeInflight(in.Effect, anyEffect); ok && e.Kind == model.ERespond {
			s.closeRequest(e.Request)
		}
	case model.EvRequestClosed:
		s.closeRequest(in.Request)
	case model.EvTurnEnded:
		if s.Parts[in.Part].Running == in.Turn {
			s.endTurn(in.Part)
		}
	}
}
