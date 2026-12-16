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
	th := s.Threads[t]
	return th.Hold != HoldNone || th.Cut == CutTurn || th.Cut == CutMessage
}

// proceed is a person's go-ahead on t (a message, or sending one now): it clears every hold
// but a freeze. A check still pending runs, but continues and holds nothing: the person has
// taken over. A pending kill is the process's, so it still happens.
func (s *State) proceed(t ThreadID) {
	th := &s.Threads[t]
	if th.Hold != HoldFrozen {
		th.Hold = HoldNone
	}
	th.Force, th.AutoContinued = false, false
	if !mut("hops-kept-after-person") {
		// What agents queued here goes on as the person's: its hops start again.
		for _, d := range th.Queue {
			s.Deliveries[d].Hops = 0
		}
	}
	// The person acted after the cut, so nothing is continued; a message cut on its way in is
	// still checked, so it is neither lost nor sent twice.
	if h := s.head(t); h != 0 && s.Deliveries[h].State == DUncertain {
		th.Cut = CutCheckOnly
	} else {
		th.Cut = CutNone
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

func (s *State) slot(t ThreadID) int {
	if s.Shared {
		return 0
	}
	return int(t)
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
			s.touch(e.Thread)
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

func (s *State) startTurn(t ThreadID, id TurnID) {
	s.Turns = append(s.Turns, Turn{ID: id, Thread: t, Running: true})
	s.Threads[t].Running = id
	s.Threads[t].LastActive = s.Now
}

func (s *State) endTurn(t ThreadID) {
	th := &s.Threads[t]
	if turn := s.turn(th.Running); turn != nil {
		turn.Running = false
	}
	id := th.Running
	th.Running = 0
	th.LastActive = s.Now
	if id != 0 {
		s.Chats[th.Chat] = append(s.Chats[th.Chat], id)
	}
}
