package check

import (
	"fmt"

	k "github.com/Aqothy/maiD/internal/core/kernel"
)

// invariants are checked in every reachable state.
func invariants(c *Config, n *Node) error {
	if len(n.Violations) > 0 {
		return fmt.Errorf("%s", n.Violations[0])
	}
	for _, s := range []*k.State{&n.K, &n.D} {
		if err := stateInvariants(s); err != nil {
			return err
		}
	}
	for d := 1; d < len(n.Taken); d++ {
		if n.Taken[d] > 1+*at(&n.MaxResends, k.DeliveryID(d)) {
			return fmt.Errorf("exactly-once: provider took d%d %d times with %d person-approved resends",
				d, n.Taken[d], n.MaxResends[d])
		}
	}
	for d := 1; d < len(n.Probes); d++ {
		if n.Probes[d] > 1+*at(&n.MaxResends, k.DeliveryID(d)) {
			return fmt.Errorf("d%d was checked %d times: a cut is checked once", d, n.Probes[d])
		}
	}
	// Handoff: what each provider was given is a prefix of the others' turns in its chat,
	// in order, with nothing skipped and nothing twice (unless a person chose a resend).
	for t, got := range n.WCtx {
		if mayRepeat(n, k.ThreadID(t)) {
			continue
		}
		want := others(&n.D, k.ThreadID(t), len(n.D.Chats[n.D.Threads[t].Chat]))
		for i, id := range got {
			if i >= len(want) || want[i] != id {
				return fmt.Errorf("handoff: t%d was given turns %v, but its chat's other turns are %v", t, got, want)
			}
		}
	}
	return nil
}

// others is the turns of t's chat, up to index hi, made by other participants.
func others(s *k.State, t k.ThreadID, hi int) []k.TurnID {
	var out []k.TurnID
	for _, id := range s.Chats[s.Threads[t].Chat][:hi] {
		if findTurn(s, id).Thread != t {
			out = append(out, id)
		}
	}
	return out
}

// mayRepeat reports whether t's handoff context may legitimately repeat: a person sent a
// message again, or the check couldn't confirm one the agent had in fact taken. Repeating
// context is the safe side of not knowing; skipping it would leave the agent without it.
func mayRepeat(n *Node, t k.ThreadID) bool {
	for d, dl := range n.D.Deliveries {
		id := k.DeliveryID(d)
		unconfirmed := (dl.State == k.DHeld || dl.State == k.DCanceled) && *at(&n.Taken, id) > 0
		if dl.Thread == t && (*at(&n.MaxResends, id) > 0 || unconfirmed) {
			return true
		}
	}
	return false
}

// floorAsserts: a Prompt goes to a chat only when no other participant's turn runs there and
// no other Prompt is on its way in (one turn per conversation).
func floorAsserts(s *k.State, e k.Effect) error {
	chat := s.Threads[e.Thread].Chat
	for u, th := range s.Threads {
		if k.ThreadID(u) != e.Thread && th.Exists && th.Chat == chat && th.Running != 0 {
			return fmt.Errorf("prompt to t%d while t%d's turn runs in the same chat", e.Thread, u)
		}
	}
	for id, d := range s.Deliveries {
		if k.DeliveryID(id) != e.Delivery && d.Thread != e.Thread && d.State == k.DDispatching && s.Threads[d.Thread].Chat == chat {
			return fmt.Errorf("prompt to t%d while t%d's message is on its way in the same chat", e.Thread, d.Thread)
		}
	}
	return nil
}

// StepAsserts are the assertions about one step the kernel can make itself: what it issued
// and created, given the state after the step. before is the delivery count before it. The
// checker and a journal replay run the same ones; the daemon runs them before every commit.
func StepAsserts(s *k.State, before int, b k.Batch) error {
	for _, e := range b.Effects {
		th := s.Threads[e.Thread]
		killing := s.Procs[e.Slot].KillGen == e.Gen
		stopping := s.Procs[e.Slot].StopGen == e.Gen
		switch e.Kind {
		case k.EKill:
			if !killing {
				return fmt.Errorf("kill issued on slot %d gen %d, which no Force stop named", e.Slot, e.Gen)
			}
		case k.EStop:
			if !stopping {
				return fmt.Errorf("stop issued on slot %d gen %d without StopGen", e.Slot, e.Gen)
			}
			for t, o := range s.Threads {
				slot := t
				if s.Shared {
					slot = 0
				}
				if slot == e.Slot && (o.Session != k.SNone || o.Running != 0) {
					return fmt.Errorf("polite stop issued on slot %d while t%d has session %d or turn %d", e.Slot, t, o.Session, o.Running)
				}
			}
		case k.EOpen, k.EPrompt, k.EProbe:
			if killing || stopping {
				return fmt.Errorf("%s sent to slot %d gen %d, which is draining", effectName(e), e.Slot, e.Gen)
			}
			if th.Hold == k.HoldFrozen {
				return fmt.Errorf("%s sent for frozen t%d", effectName(e), e.Thread)
			}
			if e.Kind != k.EPrompt {
				break
			}
			if !s.V1Stop && (th.Hold != k.HoldNone || th.Cut == k.CutTurn || th.Cut == k.CutMessage) {
				return fmt.Errorf("prompt issued on held thread %d", e.Thread)
			}
			if e.Steer {
				tu := findTurn(s, e.Turn)
				if !s.Steer || tu == nil || !tu.Running || tu.Stopping || th.Running != e.Turn {
					return fmt.Errorf("steer into t%d's turn %d, which is being stopped or has ended", e.Thread, e.Turn)
				}
			}
			if err := floorAsserts(s, e); err != nil {
				return err
			}
		case k.EInterrupt:
			if !s.V1Stop && th.Hold != k.HoldStopped && th.Hold != k.HoldFrozen {
				return fmt.Errorf("interrupt issued on t%d, which isn't stopped", e.Thread)
			}
		case k.ERelease:
			if err := releaseAsserts(s, e); err != nil {
				return err
			}
		}
	}
	for d := before; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		switch dl.Kind {
		case k.DReply:
			// A reply carries the child's answer, so it may only appear once the child is quiet.
			ch := s.Threads[dl.From]
			if ch.Hold == k.HoldFrozen {
				break
			}
			busy := ch.Running != 0 || ch.Cut == k.CutTurn || ch.Cut == k.CutMessage
			for _, e := range s.Inflight {
				busy = busy || (e.Thread == dl.From && (e.Kind == k.EPrompt || e.Kind == k.EProbe))
			}
			if len(ch.Queue) > 0 {
				st := s.Deliveries[ch.Queue[0]].State
				busy = busy || st == k.DDispatching || st == k.DUncertain || ch.Hold == k.HoldNone
			}
			if busy {
				return fmt.Errorf("reply from t%d created while it is still working", dl.From)
			}
		case k.DContinue:
			if th := s.Threads[dl.Thread]; th.Hold >= k.HoldStopped {
				return fmt.Errorf("Continue created on t%d, which is stopped or frozen", dl.Thread)
			}
		}
	}
	return nil
}

// releaseAsserts checks an automatic release against the state after the step: the session
// had nothing a release would cut or lose, an idle release only touched an unwatched thread
// quiet for IdleAfter, and pressure took a watched one only when no unwatched one was idle.
func releaseAsserts(s *k.State, e k.Effect) error {
	th := s.Threads[e.Thread]
	switch e.Why {
	case k.WhyPerson:
		return nil
	case k.WhyStale:
		if th.Running != 0 || th.Tasks != 0 {
			return fmt.Errorf("stale session of t%d released under a turn or task", e.Thread)
		}
		return nil
	}
	quiet := func(t int) bool {
		th := s.Threads[t]
		return s.Resumable && th.Running == 0 && len(th.Queue) == 0 && th.Tasks == 0 && th.Cut == k.CutNone
	}
	if !quiet(int(e.Thread)) {
		return fmt.Errorf("released t%d's session while it has work (turn %d, queue %v, tasks %d, resumable %v)",
			e.Thread, th.Running, th.Queue, th.Tasks, s.Resumable)
	}
	if e.Why == k.WhyIdle && (th.Open || s.Now-th.LastActive < s.IdleAfter) {
		return fmt.Errorf("idle release of t%d, which a client shows or was active %d ticks ago", e.Thread, s.Now-th.LastActive)
	}
	if e.Why == k.WhyPressure && th.Open {
		for u, o := range s.Threads {
			if k.ThreadID(u) != e.Thread && o.Exists && !o.Open && o.Session == k.SLive && o.Hold != k.HoldFrozen && quiet(u) {
				return fmt.Errorf("pressure released t%d, which a client shows, while unwatched t%d was idle", e.Thread, u)
			}
		}
	}
	return nil
}

// StateInvariants are the assertions the kernel can make about its own state, without the
// world: what a replay of the repro journal checks after every step.
func StateInvariants(s *k.State) error { return stateInvariants(s) }

func stateInvariants(s *k.State) error {
	for i, th := range s.Threads {
		t := k.ThreadID(i)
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
			s k.SState
			e k.EKind
		}{{k.SOpening, k.EOpen}, {k.SClosing, k.ERelease}} {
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
		seen := map[k.DeliveryID]bool{}
		for i, d := range th.Queue {
			dl := s.Deliveries[d]
			if seen[d] || dl.Thread != t {
				return fmt.Errorf("thread %d: queue %v malformed", t, th.Queue)
			}
			seen[d] = true
			switch dl.State {
			case k.DQueued:
			case k.DDispatching, k.DUncertain:
				if i != 0 {
					return fmt.Errorf("thread %d: d%d is %d but not at the head", t, d, dl.State)
				}
			default:
				return fmt.Errorf("thread %d: d%d in queue with state %d", t, d, dl.State)
			}
		}
		if h := len(th.Queue); th.Hold != k.HoldFrozen {
			uncertain := h > 0 && s.Deliveries[th.Queue[0]].State == k.DUncertain
			if uncertain && th.Cut == k.CutNone {
				return fmt.Errorf("thread %d: d%d is uncertain with no check pending", t, th.Queue[0])
			}
			if (th.Cut == k.CutMessage || th.Cut == k.CutCheckOnly) && !uncertain {
				return fmt.Errorf("thread %d: cut %d with no message on its way in to check", t, th.Cut)
			}
		}
		for d := 1; d < len(s.Deliveries); d++ {
			dl := s.Deliveries[d]
			open := dl.State == k.DQueued || dl.State == k.DDispatching || dl.State == k.DUncertain
			if dl.Thread == t && open && !seen[k.DeliveryID(d)] {
				return fmt.Errorf("thread %d: open d%d missing from queue", t, d)
			}
		}
	}
	for d := 1; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		if (dl.State == k.DHeld) != (dl.Held != k.HeldNo) {
			return fmt.Errorf("d%d: state %d with held reason %d", d, dl.State, dl.Held)
		}
		if dl.State == k.DAccepted && dl.Turn != 0 {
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
			if e.Kind == k.EPrompt && e.Delivery == k.DeliveryID(d) {
				dispatching++
			}
		}
		if dispatching > 1 {
			return fmt.Errorf("d%d has %d prompts in flight", d, dispatching)
		}
	}
	keys, children := map[int]bool{}, map[k.ThreadID]bool{}
	for _, sp := range s.Spawns {
		if keys[sp.Key] || children[sp.Child] {
			return fmt.Errorf("spawn key %d: more than one child, or a child spawned twice (%v)", sp.Key, s.Spawns)
		}
		keys[sp.Key], children[sp.Child] = true, true
	}
	replies := map[k.ThreadID]int{}
	for _, dl := range s.Deliveries {
		if dl.Kind == k.DReply {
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
