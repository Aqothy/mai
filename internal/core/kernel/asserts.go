package kernel

import (
	"fmt"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// floorAsserts: a Prompt starts a turn in a thread only when no other participant's turn
// runs there (one turn per thread).
func (s *State) floorAsserts(e model.Effect) error {
	for _, p := range s.Threads[e.Thread].Parts {
		if p != e.Part && s.Parts[p].Running != 0 {
			return fmt.Errorf("prompt to p%d while p%d's turn runs in t%d", e.Part, p, e.Thread)
		}
	}
	return nil
}

// Asserts are the kernel's self-checks on one step: what it issued and created, given the
// state after the step, and its state's invariants. before is the delivery count before the
// step. The daemon runs them before every commit (Contained); the checker and a journal
// replay run the same ones.
func (s *State) Asserts(before int, b model.Batch) error {
	for _, e := range b.Effects {
		killing := s.Procs[e.Slot].KillGen == e.Gen
		stopping := s.Procs[e.Slot].StopGen == e.Gen
		switch e.Kind {
		case model.EKill:
			if !killing {
				return fmt.Errorf("kill issued on slot %d gen %d, which no Force stop named", e.Slot, e.Gen)
			}
		case model.EStop:
			if !stopping {
				return fmt.Errorf("stop issued on slot %d gen %d without StopGen", e.Slot, e.Gen)
			}
			for _, p := range s.onSlot(e.Slot) {
				if o := s.Parts[p]; o.Session != model.SNone || o.Running != 0 {
					return fmt.Errorf("polite stop issued on slot %d while p%d has session %d or turn %d", e.Slot, p, o.Session, o.Running)
				}
			}
		case model.EOpen, model.EPrompt, model.EProbe, model.EStopTask, model.ERespond, model.EConfigure:
			th := s.Threads[e.Thread]
			if killing || stopping {
				return fmt.Errorf("%v sent to slot %d gen %d, which is draining", e.Kind, e.Slot, e.Gen)
			}
			if th.Hold == model.HoldFrozen {
				return fmt.Errorf("%v sent for frozen t%d", e.Kind, e.Thread)
			}
			if e.Kind == model.ERespond {
				if rq := s.Requests[e.Request]; rq.State != model.ReqAnswering || rq.Answer == "" {
					return fmt.Errorf("request %d answered in state %d with answer %q", e.Request, rq.State, rq.Answer)
				}
			}
			if e.Kind != model.EPrompt {
				break
			}
			if !s.V1Stop && s.held(e.Thread) {
				return fmt.Errorf("prompt issued on held thread %d", e.Thread)
			}
			if e.Steer {
				tu := s.turn(e.Turn)
				if !s.Steer || tu == nil || !tu.Running || tu.Stopping || s.Parts[e.Part].Running != e.Turn {
					return fmt.Errorf("steer into t%d's turn %d, which is being stopped or has ended", e.Thread, e.Turn)
				}
			}
			if err := s.floorAsserts(e); err != nil {
				return err
			}
			if k := s.Deliveries[e.Delivery].Kind; !e.Steer && (k == model.DBrief || k == model.DReply) &&
				s.MaxRunning > 0 && s.agentLoad(e.Thread) > s.MaxRunning {
				return fmt.Errorf("prompt to t%d past its tree's MaxRunning", e.Thread)
			}
			if !e.Steer && s.overHops(e.Delivery) {
				return fmt.Errorf("prompt to t%d past the hop limit", e.Thread)
			}
		case model.EInterrupt:
			if h := s.Threads[e.Thread].Hold; !s.V1Stop && h != model.HoldStopped && h != model.HoldFrozen {
				return fmt.Errorf("interrupt issued on t%d, which isn't stopped", e.Thread)
			}
		case model.ERelease:
			if err := s.releaseAsserts(e); err != nil {
				return err
			}
		}
	}
	for d := before; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		switch dl.Kind {
		case model.DReply:
			// A reply carries the child's answer, so it may only appear once the child is quiet.
			ch := s.Threads[dl.From]
			if ch.Hold == model.HoldFrozen {
				break
			}
			busy := s.running(dl.From) != 0 || s.checking(dl.From)
			for _, e := range s.Inflight {
				busy = busy || (e.Thread == dl.From && (e.Kind == model.EPrompt || e.Kind == model.EProbe))
			}
			if len(ch.Queue) > 0 {
				st := s.Deliveries[ch.Queue[0]].State
				busy = busy || st == model.DDispatching || st == model.DUncertain || ch.Hold == model.HoldNone
			}
			if busy {
				return fmt.Errorf("reply from t%d created while it is still working", dl.From)
			}
		case model.DContinue:
			if th := s.Threads[dl.Thread]; th.Hold >= model.HoldStopped {
				return fmt.Errorf("Continue created on t%d, which is stopped or frozen", dl.Thread)
			}
		}
	}
	return s.Invariants()
}

// releaseAsserts checks an automatic release against the state after the step: the session
// had nothing a release would cut or lose, an idle release only touched an unwatched thread
// quiet for IdleAfter, and pressure took a watched one only when no unwatched one was idle.
func (s *State) releaseAsserts(e model.Effect) error {
	pt, th := s.Parts[e.Part], s.Threads[e.Thread]
	switch e.Why {
	case model.WhyPerson:
		return nil
	case model.WhyStale:
		if pt.Running != 0 || pt.Tasks != 0 {
			return fmt.Errorf("stale session of p%d released under a turn or task", e.Part)
		}
		return nil
	}
	quiet := func(p model.ParticipantID) bool {
		pt := s.Parts[p]
		return s.Resumable && pt.Running == 0 && !s.waiting(p) && pt.Tasks == 0 && pt.Cut == model.CutNone
	}
	// another reports whether a session the rule should have taken first is warm: open, quiet,
	// unwatched, and matching better.
	another := func(better func(o model.Thread) bool) (model.ParticipantID, bool) {
		for p, o := range s.Parts {
			ot := s.Threads[o.Thread]
			if model.ParticipantID(p) != e.Part && ot.Exists && !ot.Open && o.Session == model.SLive && ot.Hold != model.HoldFrozen &&
				quiet(model.ParticipantID(p)) && better(ot) {
				return model.ParticipantID(p), true
			}
		}
		return 0, false
	}
	if !quiet(e.Part) {
		return fmt.Errorf("released p%d's session while it has work (turn %d, queue %v, tasks %d, resumable %v)",
			e.Part, pt.Running, th.Queue, pt.Tasks, s.Resumable)
	}
	switch e.Why {
	case model.WhyIdle:
		if th.Open || s.Now-th.LastActive < s.IdleAfter {
			return fmt.Errorf("idle release of p%d, which a client shows or was active %d ticks ago", e.Part, s.Now-th.LastActive)
		}
	case model.WhyWarm:
		if th.Open {
			return fmt.Errorf("warm set released p%d, which a client shows", e.Part)
		}
		if p, ok := another(func(o model.Thread) bool { return o.LastActive < th.LastActive }); ok {
			return fmt.Errorf("warm set released p%d before the less recently active p%d", e.Part, p)
		}
	case model.WhyPressure:
		if p, ok := another(func(model.Thread) bool { return true }); th.Open && ok {
			return fmt.Errorf("pressure released p%d, which a client shows, while unwatched p%d was idle", e.Part, p)
		}
	}
	return nil
}

// Invariants are the assertions the kernel can make about its own state, without the world.
func (s *State) Invariants() error {
	for i, pt := range s.Parts {
		p := model.ParticipantID(i)
		running := 0
		for _, tu := range s.Turns {
			if tu.Part == p && tu.Running {
				running++
				if pt.Running != tu.ID {
					return fmt.Errorf("p%d: turn %d runs but the participant names %d", p, tu.ID, pt.Running)
				}
			}
		}
		if running > 1 {
			return fmt.Errorf("p%d: %d turns running", p, running)
		}
		if pt.Running != 0 && running == 0 {
			return fmt.Errorf("p%d names turn %d, which is not running", p, pt.Running)
		}
		for _, st := range []struct {
			s model.SState
			e model.EKind
		}{{model.SOpening, model.EOpen}, {model.SClosing, model.ERelease}} {
			if pt.Session == st.s && !s.hasInflight(func(e model.Effect) bool { return e.Kind == st.e && e.Part == p }) {
				return fmt.Errorf("p%d is in session state %d with no effect for it in flight", p, pt.Session)
			}
		}
		h := s.head(pt.Thread)
		uncertain := h != 0 && s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p
		if (pt.Cut == model.CutMessage || pt.Cut == model.CutCheckOnly) && !uncertain && s.Threads[pt.Thread].Hold != model.HoldFrozen {
			return fmt.Errorf("p%d: cut %d with no message of its on its way in to check", p, pt.Cut)
		}
	}
	for i, th := range s.Threads {
		t := model.ThreadID(i)
		seen := map[model.DeliveryID]bool{}
		for i, d := range th.Queue {
			dl := s.Deliveries[d]
			if seen[d] || dl.Thread != t || s.Parts[dl.To].Thread != t {
				return fmt.Errorf("thread %d: queue %v malformed", t, th.Queue)
			}
			seen[d] = true
			switch dl.State {
			case model.DQueued:
			case model.DDispatching, model.DUncertain:
				if i != 0 {
					return fmt.Errorf("thread %d: d%d is %d but not at the head", t, d, dl.State)
				}
			default:
				return fmt.Errorf("thread %d: d%d in queue with state %d", t, d, dl.State)
			}
		}
		if h := s.head(t); h != 0 && th.Hold != model.HoldFrozen {
			if dl := s.Deliveries[h]; dl.State == model.DUncertain && s.Parts[dl.To].Cut == model.CutNone {
				return fmt.Errorf("thread %d: d%d is uncertain with no check pending", t, h)
			}
		}
		for d := 1; d < len(s.Deliveries); d++ {
			dl := s.Deliveries[d]
			open := dl.State == model.DQueued || dl.State == model.DDispatching || dl.State == model.DUncertain
			if dl.Thread == t && open && !seen[model.DeliveryID(d)] {
				return fmt.Errorf("thread %d: open d%d missing from queue", t, d)
			}
		}
	}
	for d := 1; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		if (dl.State == model.DHeld) != (dl.Held != model.HeldNo) {
			return fmt.Errorf("d%d: state %d with held reason %d", d, dl.State, dl.Held)
		}
		if dl.State == model.DAccepted && dl.Turn != 0 {
			found := false
			for _, tu := range s.Turns {
				found = found || (tu.ID == dl.Turn && tu.Part == dl.To)
			}
			if !found {
				return fmt.Errorf("d%d accepted into unknown turn %d", d, dl.Turn)
			}
		}
		dispatching := 0
		for _, e := range s.Inflight {
			if e.Kind == model.EPrompt && e.Delivery == model.DeliveryID(d) {
				dispatching++
			}
		}
		if dispatching > 1 {
			return fmt.Errorf("d%d has %d prompts in flight", d, dispatching)
		}
	}
	for i, it := range s.Items {
		n := 0
		for _, seg := range it.Segs {
			n += len(seg)
		}
		if it.Exists && (s.Parts[it.Part].Thread != it.Thread || n != it.Len) {
			return fmt.Errorf("item %d: thread %d, participant %d's thread %d, length %d of %d", i, it.Thread, it.Part,
				s.Parts[it.Part].Thread, it.Len, n)
		}
	}
	for t, th := range s.Threads {
		if o := s.Ops[th.Op]; th.Op != 0 && (o.Thread != model.ThreadID(t) || o.State == model.OpDone) {
			return fmt.Errorf("thread %d waits on operation %d of thread %d, state %d", t, th.Op, o.Thread, o.State)
		}
	}
	asking := 0
	for r, rq := range s.Requests {
		if rq.Exists && rq.State != model.ReqClosed {
			asking++
			if !slices.Contains(s.Asking, model.RequestID(r)) {
				return fmt.Errorf("request %d is open but not in %v", r, s.Asking)
			}
		}
	}
	if asking != len(s.Asking) {
		return fmt.Errorf("asking %v, but %d requests are open", s.Asking, asking)
	}
	keys, children := map[int]bool{}, map[model.ThreadID]bool{}
	for _, sp := range s.Spawns {
		if keys[sp.Key] || children[sp.Child] {
			return fmt.Errorf("spawn key %d: more than one child, or a child spawned twice (%v)", sp.Key, s.Spawns)
		}
		keys[sp.Key], children[sp.Child] = true, true
	}
	replies := map[model.ThreadID]int{}
	for _, dl := range s.Deliveries {
		if dl.Kind == model.DReply {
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
