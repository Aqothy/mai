package kernel

import "slices"

// hold raises t's hold to h. A lower hold never replaces a higher one: a crash during a
// Stop leaves the thread stopped, and nothing but Rebuild unfreezes it.
func (s *State) hold(t ThreadID, h Hold) {
	if th := &s.Threads[t]; h > th.Hold {
		th.Hold = h
	}
}

// held reports whether t's queue waits: for its person (a hold), or for the one check of a
// cut, whose answer decides whether maiD continues by itself.
func (s *State) held(t ThreadID) bool {
	return s.Threads[t].Hold != HoldNone || s.checking(t)
}

// checking reports whether one of t's sessions has cut work whose check decides what's next.
func (s *State) checking(t ThreadID) bool {
	for _, p := range s.Threads[t].Parts {
		if c := s.Parts[p].Cut; c == CutTurn || c == CutMessage {
			return true
		}
	}
	return false
}

// proceed is a person's go-ahead on t (a message, or sending one now): it clears every hold
// but a freeze. A check still pending runs, but continues and holds nothing: the person has
// taken over. A pending kill is the process's, so it still happens.
func (s *State) proceed(t ThreadID) {
	th := &s.Threads[t]
	if th.Hold != HoldFrozen {
		th.Hold = HoldNone
	}
	th.Force = false
	if !mut("hops-kept-after-person") {
		// What agents queued here goes on as the person's: its hops start again.
		for _, d := range th.Queue {
			s.Deliveries[d].Hops = 0
		}
	}
	// The person acted after the cut, so nothing is continued; a message cut on its way in is
	// still checked, so it is neither lost nor sent twice.
	h := s.head(t)
	for _, p := range th.Parts {
		pt := &s.Parts[p]
		pt.AutoContinued, pt.Cut = false, CutNone
		if h != 0 && s.Deliveries[h].State == DUncertain && s.Deliveries[h].To == p {
			pt.Cut = CutCheckOnly
		}
	}
}

// enqueue adds d to t's queue: at the back, or, for a steer, at the front, behind a message
// already on its way in or being checked.
func (s *State) enqueue(t ThreadID, d DeliveryID, front bool) {
	th := &s.Threads[t]
	if !front {
		th.Queue = append(th.Queue, d)
		return
	}
	pos := 0
	if len(th.Queue) > 0 && s.Deliveries[th.Queue[0]].State != DQueued {
		pos = 1
	}
	th.Queue = slices.Insert(th.Queue, pos, d)
}

func (s *State) unqueue(t ThreadID, d DeliveryID) {
	th := &s.Threads[t]
	th.Queue = slices.DeleteFunc(slices.Clone(th.Queue), func(x DeliveryID) bool { return x == d })
}

func (s *State) root(t ThreadID) ThreadID {
	for s.Threads[t].Parent != NoThread {
		t = s.Threads[t].Parent
	}
	return t
}

func (s *State) depth(t ThreadID) int {
	n := 0
	for ; s.Threads[t].Parent != NoThread; t = s.Threads[t].Parent {
		n++
	}
	return n
}

// inTree reports whether u is t or one of its descendants.
func (s *State) inTree(u, t ThreadID) bool {
	for ; u != NoThread; u = s.Threads[u].Parent {
		if u == t {
			return true
		}
	}
	return false
}

func (s *State) slot(p ParticipantID) int {
	if s.Shared {
		return 0
	}
	return int(p)
}

// onSlot lists the participants whose sessions run on slot.
func (s *State) onSlot(slot int) []ParticipantID {
	if !s.Shared {
		return []ParticipantID{ParticipantID(slot)}
	}
	ps := make([]ParticipantID, len(s.Parts))
	for i := range ps {
		ps[i] = ParticipantID(i)
	}
	return ps
}

// effect makes an effect for p's session, on its process's current generation.
func (s *State) effect(kind EKind, p ParticipantID) Effect {
	slot := s.slot(p)
	return Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: p, Thread: s.Parts[p].Thread}
}

// procEffect makes an effect for a process itself.
func (s *State) procEffect(kind EKind, slot int) Effect {
	return Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: NoPart, Thread: NoThread}
}

// draining reports whether the slot's current process is ending (by Force stop or polite
// shutdown). Nothing new is sent to a draining process: no open, prompt or check.
func (s *State) draining(slot int) bool {
	p := s.Procs[slot]
	return p.State != PDown && (p.KillGen == p.Gen || p.StopGen == p.Gen)
}

func (s *State) issue(b *Batch, e Effect) {
	s.NextEffect++
	e.ID = s.NextEffect
	s.Inflight = append(s.Inflight, e)
	b.Effects = append(b.Effects, e)
}

func (s *State) hasInflight(match func(Effect) bool) bool {
	return slices.ContainsFunc(s.Inflight, match)
}

// anyEffect makes takeInflight match an effect of any kind.
const anyEffect EKind = 255

func (s *State) takeInflight(id EffectID, kind EKind) (Effect, bool) {
	for i, e := range s.Inflight {
		if e.ID == id && (kind == anyEffect || e.Kind == kind) {
			s.Inflight = append(s.Inflight[:i:i], s.Inflight[i+1:]...)
			if e.Thread != NoThread {
				s.touch(e.Thread)
			}
			return e, true
		}
	}
	return Effect{}, false
}

func (s *State) dropInflight(match func(Effect) bool) {
	s.Inflight = slices.DeleteFunc(slices.Clone(s.Inflight), match)
}

func (s *State) head(t ThreadID) DeliveryID {
	if q := s.Threads[t].Queue; len(q) > 0 {
		return q[0]
	}
	return 0
}

func (s *State) popHead(t ThreadID, d DeliveryID) {
	q := s.Threads[t].Queue
	if len(q) == 0 || q[0] != d {
		panic("kernel: resolved delivery is not the head of its queue")
	}
	s.Threads[t].Queue = append(q[:0:0], q[1:]...)
}

func (s *State) turn(id TurnID) *Turn {
	for i := range s.Turns {
		if s.Turns[i].ID == id {
			return &s.Turns[i]
		}
	}
	return nil
}

// running returns a turn running in t, if any.
func (s *State) running(t ThreadID) TurnID {
	for _, p := range s.Threads[t].Parts {
		if r := s.Parts[p].Running; r != 0 {
			return r
		}
	}
	return 0
}

func (s *State) startTurn(p ParticipantID, id TurnID) {
	pt := &s.Parts[p]
	s.Turns = append(s.Turns, Turn{ID: id, Thread: pt.Thread, Part: p, Running: true})
	pt.Running = id
	s.Threads[pt.Thread].LastActive = s.Now
}

func (s *State) endTurn(p ParticipantID) {
	pt := &s.Parts[p]
	if turn := s.turn(pt.Running); turn != nil {
		turn.Running = false
	}
	id := pt.Running
	pt.Running = 0
	th := &s.Threads[pt.Thread]
	th.LastActive = s.Now
	if id != 0 {
		th.Log = append(th.Log, id)
	}
}
