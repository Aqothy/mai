package kernel

import (
	"fmt"
	"reflect"
	"slices"
)

// Contained steps in and runs check on the result, as the daemon runs its self-checks before
// every commit. If the step panics or check fails, the step is undone, the
// threads it touched are frozen, and the returned batch holds only the freeze: everything
// else carries on. A failure that touched no thread is returned with a nil batch: the daemon
// then stops, and its restart is the cure (a process-level step doesn't recur after one).
func (s *State) Contained(in Input, check func(*State, Batch) error) (Batch, error) {
	before := s.Clone()
	b, err := s.try(in)
	if err == nil && check != nil {
		err = check(s, b)
	}
	if err == nil {
		return b, nil
	}
	touched := touched(&before, s, in)
	*s = before
	if len(touched) == 0 {
		return Batch{}, err
	}
	var fb Batch
	if in.Kind == ICommand && in.Seq == s.Clients[in.Client].LastSeq+1 {
		// The command is used up, with the freeze as its result, so a retry stops.
		s.Clients[in.Client].LastSeq = in.Seq
		fb.Replies = append(fb.Replies, Reply{in.Client, in.Seq, RFrozen})
	}
	for _, t := range touched {
		s.freeze(t, &fb)
	}
	for _, t := range touched {
		s.reconcileProc(s.slot(t), &fb) // a per-session process's kill
	}
	return fb, err
}

func (s *State) try(in Input) (b Batch, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kernel panic: %v", r)
		}
	}()
	return s.Step(in), nil
}

// freeze stops a thread the plainest way, with no rule of its own: its turn is interrupted, a
// per-session process is ended, and nothing else about it changes until it is rebuilt. Effects
// it had in flight are dropped, so their outcomes change nothing.
func (s *State) freeze(t ThreadID, b *Batch) {
	th := &s.Threads[t]
	th.Hold, th.Cut, th.AutoContinued = HoldFrozen, CutNone, false
	s.dropInflight(func(e Effect) bool { return e.Thread == t })
	if th.Session == SOpening || th.Session == SClosing {
		th.Session = SNone
	}
	slot := s.slot(t)
	p := &s.Procs[slot]
	if p.State == PUp && th.Running != 0 {
		s.issue(b, Effect{Kind: EInterrupt, Slot: slot, Gen: p.Gen, Thread: t, Turn: th.Running})
	}
	if !s.Shared && p.State != PDown {
		p.KillGen, th.ForceGen = p.Gen, p.Gen
	}
}

// frozenEvent takes an event for a frozen thread: only what keeps the kernel's own
// bookkeeping true (an effect's outcome, its turn's end) is applied.
func (s *State) frozenEvent(in Input) {
	switch in.Ev {
	case EvDone, EvFailed:
		s.takeInflight(in.Effect, anyEffect)
	case EvTurnEnded:
		if s.Threads[in.Thread].Running == in.Turn {
			s.endTurn(in.Thread)
		}
	}
}

// touched lists the threads a step changed, or that its input names. The daemon keeps this
// as the step's dirty set; here it compares the states.
func touched(before, after *State, in Input) []ThreadID {
	set := map[ThreadID]bool{}
	switch in.Kind {
	case ICommand, IAgent, IEvent, IView:
		t := in.Thread
		if in.Kind == ICommand && (in.Cmd == CSendNow || in.Cmd == CCancel) {
			t = before.Deliveries[in.Delivery].Thread
		}
		set[t] = true
	}
	for t := range after.Threads {
		a, b := before.Threads[t], after.Threads[t]
		if !slices.Equal(a.Queue, b.Queue) {
			set[ThreadID(t)] = true
		}
		a.Queue, b.Queue = nil, nil
		if !reflect.DeepEqual(a, b) {
			set[ThreadID(t)] = true
		}
	}
	for d := range after.Deliveries {
		if d >= len(before.Deliveries) || before.Deliveries[d] != after.Deliveries[d] {
			set[after.Deliveries[d].Thread] = true
		}
	}
	for i := range after.Turns {
		if i >= len(before.Turns) || before.Turns[i] != after.Turns[i] {
			set[after.Turns[i].Thread] = true
		}
	}
	var out []ThreadID
	for t := range ThreadID(len(after.Threads)) {
		if set[t] && before.Threads[t].Exists {
			out = append(out, t)
		}
	}
	return out
}
