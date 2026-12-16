package kernel

import "fmt"

// floorAsserts: a Prompt goes to a chat only when no other participant's turn runs there and
// no other Prompt is on its way in (one turn per conversation).
func (s *State) floorAsserts(e Effect) error {
	chat := s.Threads[e.Thread].Chat
	for u, th := range s.Threads {
		if ThreadID(u) != e.Thread && th.Exists && th.Chat == chat && th.Running != 0 {
			return fmt.Errorf("prompt to t%d while t%d's turn runs in the same chat", e.Thread, u)
		}
	}
	for id, d := range s.Deliveries {
		if DeliveryID(id) != e.Delivery && d.Thread != e.Thread && d.State == DDispatching && s.Threads[d.Thread].Chat == chat {
			return fmt.Errorf("prompt to t%d while t%d's message is on its way in the same chat", e.Thread, d.Thread)
		}
	}
	return nil
}

// Asserts are the kernel's self-checks on one step: what it issued and created, given the
// state after the step, and its state's invariants. before is the delivery count before the
// step. The daemon runs them before every commit (Contained); the checker and a journal
// replay run the same ones.
func (s *State) Asserts(before int, b Batch) error {
	for _, e := range b.Effects {
		th := s.Threads[e.Thread]
		killing := s.Procs[e.Slot].KillGen == e.Gen
		stopping := s.Procs[e.Slot].StopGen == e.Gen
		switch e.Kind {
		case EKill:
			if !killing {
				return fmt.Errorf("kill issued on slot %d gen %d, which no Force stop named", e.Slot, e.Gen)
			}
		case EStop:
			if !stopping {
				return fmt.Errorf("stop issued on slot %d gen %d without StopGen", e.Slot, e.Gen)
			}
			for t, o := range s.Threads {
				slot := t
				if s.Shared {
					slot = 0
				}
				if slot == e.Slot && (o.Session != SNone || o.Running != 0) {
					return fmt.Errorf("polite stop issued on slot %d while t%d has session %d or turn %d", e.Slot, t, o.Session, o.Running)
				}
			}
		case EOpen, EPrompt, EProbe:
			if killing || stopping {
				return fmt.Errorf("%v sent to slot %d gen %d, which is draining", e.Kind, e.Slot, e.Gen)
			}
			if th.Hold == HoldFrozen {
				return fmt.Errorf("%v sent for frozen t%d", e.Kind, e.Thread)
			}
			if e.Kind != EPrompt {
				break
			}
			if !s.V1Stop && (th.Hold != HoldNone || th.Cut == CutTurn || th.Cut == CutMessage) {
				return fmt.Errorf("prompt issued on held thread %d", e.Thread)
			}
			if e.Steer {
				tu := s.turn(e.Turn)
				if !s.Steer || tu == nil || !tu.Running || tu.Stopping || th.Running != e.Turn {
					return fmt.Errorf("steer into t%d's turn %d, which is being stopped or has ended", e.Thread, e.Turn)
				}
			}
			if err := s.floorAsserts(e); err != nil {
				return err
			}
			if k := s.Deliveries[e.Delivery].Kind; !e.Steer && (k == DBrief || k == DReply) &&
				s.MaxRunning > 0 && s.agentLoad(e.Thread) > s.MaxRunning {
				return fmt.Errorf("prompt to t%d past its tree's MaxRunning", e.Thread)
			}
			if !e.Steer && s.overHops(e.Delivery) {
				return fmt.Errorf("prompt to t%d past the hop limit", e.Thread)
			}
		case EInterrupt:
			if !s.V1Stop && th.Hold != HoldStopped && th.Hold != HoldFrozen {
				return fmt.Errorf("interrupt issued on t%d, which isn't stopped", e.Thread)
			}
		case ERelease:
			if err := s.releaseAsserts(e); err != nil {
				return err
			}
		}
	}
	for d := before; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		switch dl.Kind {
		case DReply:
			// A reply carries the child's answer, so it may only appear once the child is quiet.
			ch := s.Threads[dl.From]
			if ch.Hold == HoldFrozen {
				break
			}
			busy := ch.Running != 0 || ch.Cut == CutTurn || ch.Cut == CutMessage
			for _, e := range s.Inflight {
				busy = busy || (e.Thread == dl.From && (e.Kind == EPrompt || e.Kind == EProbe))
			}
			if len(ch.Queue) > 0 {
				st := s.Deliveries[ch.Queue[0]].State
				busy = busy || st == DDispatching || st == DUncertain || ch.Hold == HoldNone
			}
			if busy {
				return fmt.Errorf("reply from t%d created while it is still working", dl.From)
			}
		case DContinue:
			if th := s.Threads[dl.Thread]; th.Hold >= HoldStopped {
				return fmt.Errorf("Continue created on t%d, which is stopped or frozen", dl.Thread)
			}
		}
	}
	return s.Invariants()
}

// releaseAsserts checks an automatic release against the state after the step: the session
// had nothing a release would cut or lose, an idle release only touched an unwatched thread
// quiet for IdleAfter, and pressure took a watched one only when no unwatched one was idle.
func (s *State) releaseAsserts(e Effect) error {
	th := s.Threads[e.Thread]
	switch e.Why {
	case WhyPerson:
		return nil
	case WhyStale:
		if th.Running != 0 || th.Tasks != 0 {
			return fmt.Errorf("stale session of t%d released under a turn or task", e.Thread)
		}
		return nil
	}
	quiet := func(t int) bool {
		th := s.Threads[t]
		return s.Resumable && th.Running == 0 && len(th.Queue) == 0 && th.Tasks == 0 && th.Cut == CutNone
	}
	if !quiet(int(e.Thread)) {
		return fmt.Errorf("released t%d's session while it has work (turn %d, queue %v, tasks %d, resumable %v)",
			e.Thread, th.Running, th.Queue, th.Tasks, s.Resumable)
	}
	if e.Why == WhyIdle && (th.Open || s.Now-th.LastActive < s.IdleAfter) {
		return fmt.Errorf("idle release of t%d, which a client shows or was active %d ticks ago", e.Thread, s.Now-th.LastActive)
	}
	if e.Why == WhyWarm {
		if th.Open {
			return fmt.Errorf("warm set released t%d, which a client shows", e.Thread)
		}
		for u, o := range s.Threads {
			if o.Exists && !o.Open && o.Session == SLive && o.Hold != HoldFrozen && quiet(u) && o.LastActive < th.LastActive {
				return fmt.Errorf("warm set released t%d before the less recently active t%d", e.Thread, u)
			}
		}
	}
	if e.Why == WhyPressure && th.Open {
		for u, o := range s.Threads {
			if ThreadID(u) != e.Thread && o.Exists && !o.Open && o.Session == SLive && o.Hold != HoldFrozen && quiet(u) {
				return fmt.Errorf("pressure released t%d, which a client shows, while unwatched t%d was idle", e.Thread, u)
			}
		}
	}
	return nil
}

// Invariants are the assertions the kernel can make about its own state, without the world.
func (s *State) Invariants() error {
	for i, th := range s.Threads {
		t := ThreadID(i)
		running := 0
		for _, tu := range s.Turns {
			if tu.Thread == t && tu.Running {
				running++
				if th.Running != tu.ID {
					return fmt.Errorf("thread %d: turn %d runs but thread names %d", t, tu.ID, th.Running)
				}
			}
		}
		if running > 1 {
			return fmt.Errorf("thread %d: %d turns running", t, running)
		}
		if th.Running != 0 && running == 0 {
			return fmt.Errorf("thread %d names turn %d, which is not running", t, th.Running)
		}
		for _, st := range []struct {
			s SState
			e EKind
		}{{SOpening, EOpen}, {SClosing, ERelease}} {
			if th.Session != st.s {
				continue
			}
			found := false
			for _, e := range s.Inflight {
				found = found || (e.Kind == st.e && e.Thread == t)
			}
			if !found {
				return fmt.Errorf("thread %d is in session state %d with no effect for it in flight", t, th.Session)
			}
		}
		seen := map[DeliveryID]bool{}
		for i, d := range th.Queue {
			dl := s.Deliveries[d]
			if seen[d] || dl.Thread != t {
				return fmt.Errorf("thread %d: queue %v malformed", t, th.Queue)
			}
			seen[d] = true
			switch dl.State {
			case DQueued:
			case DDispatching, DUncertain:
				if i != 0 {
					return fmt.Errorf("thread %d: d%d is %d but not at the head", t, d, dl.State)
				}
			default:
				return fmt.Errorf("thread %d: d%d in queue with state %d", t, d, dl.State)
			}
		}
		if h := len(th.Queue); th.Hold != HoldFrozen {
			uncertain := h > 0 && s.Deliveries[th.Queue[0]].State == DUncertain
			if uncertain && th.Cut == CutNone {
				return fmt.Errorf("thread %d: d%d is uncertain with no check pending", t, th.Queue[0])
			}
			if (th.Cut == CutMessage || th.Cut == CutCheckOnly) && !uncertain {
				return fmt.Errorf("thread %d: cut %d with no message on its way in to check", t, th.Cut)
			}
		}
		for d := 1; d < len(s.Deliveries); d++ {
			dl := s.Deliveries[d]
			open := dl.State == DQueued || dl.State == DDispatching || dl.State == DUncertain
			if dl.Thread == t && open && !seen[DeliveryID(d)] {
				return fmt.Errorf("thread %d: open d%d missing from queue", t, d)
			}
		}
	}
	for d := 1; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		if (dl.State == DHeld) != (dl.Held != HeldNo) {
			return fmt.Errorf("d%d: state %d with held reason %d", d, dl.State, dl.Held)
		}
		if dl.State == DAccepted && dl.Turn != 0 {
			found := false
			for _, tu := range s.Turns {
				found = found || (tu.ID == dl.Turn && tu.Thread == dl.Thread)
			}
			if !found {
				return fmt.Errorf("d%d accepted into unknown turn %d", d, dl.Turn)
			}
		}
		dispatching := 0
		for _, e := range s.Inflight {
			if e.Kind == EPrompt && e.Delivery == DeliveryID(d) {
				dispatching++
			}
		}
		if dispatching > 1 {
			return fmt.Errorf("d%d has %d prompts in flight", d, dispatching)
		}
	}
	keys, children := map[int]bool{}, map[ThreadID]bool{}
	for _, sp := range s.Spawns {
		if keys[sp.Key] || children[sp.Child] {
			return fmt.Errorf("spawn key %d: more than one child, or a child spawned twice (%v)", sp.Key, s.Spawns)
		}
		keys[sp.Key], children[sp.Child] = true, true
	}
	replies := map[ThreadID]int{}
	for _, dl := range s.Deliveries {
		if dl.Kind == DReply {
			replies[dl.From]++
			if replies[dl.From] > 1 {
				return fmt.Errorf("t%d replied %d times", dl.From, replies[dl.From])
			}
		}
	}
	for _, e := range s.Inflight {
		if e.Gen != s.Procs[e.Slot].Gen {
			return fmt.Errorf("effect %d targets gen %d but slot %d is gen %d", e.ID, e.Gen, e.Slot, s.Procs[e.Slot].Gen)
		}
	}
	return nil
}
