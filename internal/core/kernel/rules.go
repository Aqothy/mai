package kernel

import (
	"cmp"
	"slices"
)

func (s *State) reconcileThread(t ThreadID, b *Batch) bool {
	th := &s.Threads[t]
	if !th.Exists {
		return false
	}
	changed := false

	// Reply: a child that owes its parent an answer sends it once it settles. Owes is
	// cleared in the same step, so the reply exists exactly once, whatever crashes. It is a
	// steer: it joins the parent's running turn where the agent can steer, as Codex delivers
	// an agent's mail into the running turn.
	if th.Owes && s.settled(t) {
		th.Owes = false
		par := th.Parent
		s.Deliveries = append(s.Deliveries, Delivery{Thread: par, State: DQueued, Kind: DReply, From: t, Steer: true, Hops: th.Hops + 1})
		s.enqueue(par, DeliveryID(len(s.Deliveries)-1), false)
		s.Threads[par].LastActive = s.Now
		s.touch(par)
		changed = true
	}
	if th.Hold == HoldFrozen {
		return changed // no rule acts on a frozen thread; its parent is still told
	}

	slot := s.slot(t)
	p := s.Procs[slot]
	draining := s.draining(slot) && !mut("dispatch-while-draining")

	// Stop: while a thread is stopped, any turn running in it must end. Level-triggered,
	// so a turn that starts after the Stop (the lost-Stop case) is covered the moment
	// the kernel learns of it. No timer: the turn ends when the provider reports it, or
	// when a Force stop ends its process.
	if !s.V1Stop && th.Running != 0 {
		turn := s.turn(th.Running)
		if th.Hold == HoldStopped && !turn.Stopping {
			turn.Stopping = true
			changed = true
		}
		if turn.Stopping && !turn.Interrupted && p.State == PUp && !draining {
			s.issue(b, Effect{Kind: EInterrupt, Slot: slot, Gen: p.Gen, Thread: t, Turn: turn.ID})
			turn.Interrupted = true
			changed = true
		}
	}

	// An archived thread's session goes once quiet, resumable or not: its person is done
	// with it. Else the idle release: a session nobody watches and nothing uses for IdleAfter.
	if th.Archived && !mut("archive-keeps-session") && s.quiet(t) {
		s.release(b, t, WhyPerson)
		changed = true
	} else if s.IdleAfter > 0 && (!th.Open || mut("release-open-thread")) &&
		s.Now-th.LastActive >= s.IdleAfter && s.idle(t) {
		s.release(b, t, WhyIdle)
		changed = true
	}

	if p.State != PUp || draining {
		return changed
	}
	// The one check after a cut. It reads the agent's own record; it opens no session and
	// sends nothing, so it runs on a held thread too, and nothing the agent might start by
	// itself can come of it.
	if th.Cut != CutNone {
		if !s.hasInflight(func(e Effect) bool { return e.Kind == EProbe && e.Thread == t }) {
			var d DeliveryID
			if h := s.head(t); h != 0 && s.Deliveries[h].State == DUncertain {
				d = h
			}
			s.issue(b, Effect{Kind: EProbe, Slot: slot, Gen: p.Gen, Thread: t, Delivery: d})
			changed = true
		}
		return changed
	}
	head := s.head(t)
	if head == 0 || s.held(t) && !mut("dispatch-while-stopped") {
		return changed
	}
	if th.Running == 0 && s.overHops(head) && !mut("hops-ignored") {
		// Agents went back and forth long enough: the next turn waits for a person.
		s.hold(t, HoldHops)
		return true
	}
	if th.Stale {
		// Reopen the session before sending: resuming imports the turns that ran outside.
		// A running turn or background task is never cut for it.
		if th.Session == SLive && th.Running == 0 && th.Tasks == 0 &&
			!s.hasInflight(func(e Effect) bool { return e.Thread == t }) {
			s.release(b, t, WhyStale)
			return true
		}
		return changed
	}
	if th.Session == SNone && !s.hasInflight(func(e Effect) bool { return e.Kind == EOpen && e.Thread == t }) {
		s.issue(b, Effect{Kind: EOpen, Slot: slot, Gen: p.Gen, Thread: t})
		th.Session = SOpening
		return true
	}
	d := &s.Deliveries[head]
	if th.Session != SLive || d.State != DQueued || s.floorTaken(t) {
		return changed
	}
	var join TurnID
	if th.Running != 0 {
		// A steer joins the running turn, unless the agent can't steer or the turn is
		// being stopped: a message that joined it would end with it, unanswered. It then
		// starts the next turn instead.
		if !d.Steer || !s.Steer || s.turn(th.Running).Stopping && !mut("steer-into-stopping") {
			return changed
		}
		join = th.Running
	}
	if k := d.Kind; join == 0 && (k == DBrief || k == DReply) && s.MaxRunning > 0 &&
		s.agentLoad(t) >= s.MaxRunning && !mut("running-ignored") {
		return changed // the tree runs as many turns agents started as it may
	}
	// Committed as Dispatching before the Prompt can leave (commit, then act). The chat
	// turns this participant hasn't seen go with it as handoff context.
	if !mut("no-dispatching-state") {
		d.State = DDispatching
	}
	d.Lo, d.Hi = th.Seen, len(s.Chats[th.Chat])
	if mut("seen-at-dispatch") {
		th.Seen = d.Hi
	}
	th.LastActive = s.Now
	s.issue(b, Effect{Kind: EPrompt, Slot: slot, Gen: p.Gen, Thread: t, Delivery: head,
		Turn: join, Steer: join != 0, Lo: d.Lo, Hi: d.Hi})
	return true
}

// idle reports whether releasing t's session loses nothing: the provider can reopen it,
// and it is quiet.
func (s *State) idle(t ThreadID) bool {
	return (s.Resumable || mut("release-not-resumable")) && s.quiet(t)
}

// quiet reports whether t's session is open with no turn, message, check, background task
// or effect in motion on it.
func (s *State) quiet(t ThreadID) bool {
	th := s.Threads[t]
	return th.Session == SLive && th.Running == 0 && len(th.Queue) == 0 && th.Cut == CutNone && (th.Tasks == 0 || mut("release-ignores-tasks")) &&
		!s.draining(s.slot(t)) &&
		!s.hasInflight(func(e Effect) bool { return e.Thread == t && e.Kind != EStart && e.Kind != EKill })
}

// pressure releases one idle session: an unwatched one first, then the least recently
// active. The edge polls the OS level and sends IPressure while it stays high.
func (s *State) pressure(b *Batch) {
	victim := NoThread
	for t := range ThreadID(len(s.Threads)) {
		if !s.Threads[t].Exists || s.Threads[t].Hold == HoldFrozen || !s.idle(t) {
			continue
		}
		if victim == NoThread || s.lessUsed(t, victim) {
			victim = t
		}
	}
	if victim != NoThread {
		s.release(b, victim, WhyPressure)
	}
}

// trimWarm releases the least recently active quiet sessions no client shows, past WarmMax.
func (s *State) trimWarm(b *Batch) bool {
	if s.WarmMax == 0 {
		return false
	}
	var warm []ThreadID
	for t := range ThreadID(len(s.Threads)) {
		if th := s.Threads[t]; th.Exists && !th.Open && th.Hold != HoldFrozen && s.idle(t) {
			warm = append(warm, t)
		}
	}
	if len(warm) <= s.WarmMax {
		return false
	}
	slices.SortStableFunc(warm, func(x, y ThreadID) int {
		if mut("warm-releases-newest") {
			x, y = y, x
		}
		return cmp.Compare(s.Threads[x].LastActive, s.Threads[y].LastActive)
	})
	for _, t := range warm[:len(warm)-s.WarmMax] {
		s.release(b, t, WhyWarm)
	}
	return true
}

func (s *State) lessUsed(a, b ThreadID) bool {
	ta, tb := s.Threads[a], s.Threads[b]
	if ta.Open != tb.Open && !mut("pressure-ignores-open") {
		return !ta.Open
	}
	return ta.LastActive < tb.LastActive
}

func (s *State) release(b *Batch, t ThreadID, why Why) {
	slot := s.slot(t)
	s.issue(b, Effect{Kind: ERelease, Slot: slot, Gen: s.Procs[slot].Gen, Thread: t, Why: why})
	s.Threads[t].Session = SClosing
	s.touch(t)
}

// settled reports whether t has nothing left in motion: no turn, no Prompt or check out,
// no cut awaiting its check, no message it will still dispatch, and every child settled
// with its reply sent: an answer still owed to t is work t must take in before it answers.
// A held thread's queued messages wait for a person, so they don't hold its answer back; a
// message on its way in or being checked does. A frozen thread is settled: its parent is
// told, and can act on it.
func (s *State) settled(t ThreadID) bool {
	th := s.Threads[t]
	if th.Hold == HoldFrozen {
		return true
	}
	if !mut("reply-early") && th.Running != 0 {
		return false
	}
	if th.Cut == CutTurn || th.Cut == CutMessage ||
		s.hasInflight(func(e Effect) bool { return e.Thread == t && (e.Kind == EPrompt || e.Kind == EProbe) }) {
		return false
	}
	if h := s.head(t); h != 0 {
		st := s.Deliveries[h].State
		if !s.held(t) || st == DDispatching || st == DUncertain {
			return false
		}
	}
	for c := range ThreadID(len(s.Threads)) {
		ch := s.Threads[c]
		if ch.Exists && ch.Parent == t && (ch.Owes && !mut("reply-before-grandchild") || !s.settled(c)) {
			return false
		}
	}
	return true
}

func (s *State) reconcileProc(slot int, b *Batch) bool {
	p := &s.Procs[slot]
	if p.State != PDown && p.KillGen == p.Gen {
		// Force stop: end the generation it named, at once, whatever runs on it: a hung
		// turn, a Prompt nobody answers, an open or a start that never finishes.
		if s.hasInflight(func(e Effect) bool { return e.Kind == EKill && e.Slot == slot }) {
			return false
		}
		if mut("force-waits-for-turn") && !s.anyTurn(slot) {
			return false
		}
		s.issue(b, Effect{Kind: EKill, Slot: slot, Gen: p.Gen})
		return true
	}
	// A process is wanted for a thread with a message to dispatch, or a cut to check.
	wanted := false
	hasSession := false
	for t := range ThreadID(len(s.Threads)) {
		th := s.Threads[t]
		if s.slot(t) != slot || !th.Exists {
			continue
		}
		if th.Session != SNone || th.Running != 0 {
			hasSession = true
		}
		if th.Hold != HoldFrozen && (th.Cut != CutNone || s.head(t) != 0 && !s.held(t)) {
			wanted = true
		}
	}
	if p.State == PUp {
		// Polite shutdown: end a running process once no session or pending check needs it.
		if p.StopGen == 0 && !hasSession && !wanted && !s.hasInflight(func(e Effect) bool { return e.Slot == slot }) {
			p.StopGen = p.Gen
			s.issue(b, Effect{Kind: EStop, Slot: slot, Gen: p.Gen})
			return true
		}
		return false
	}
	if p.State != PDown || !wanted {
		return false
	}
	p.Gen++
	p.State = PStarting
	s.issue(b, Effect{Kind: EStart, Slot: slot, Gen: p.Gen})
	return true
}

func (s *State) anyTurn(slot int) bool {
	for t := range ThreadID(len(s.Threads)) {
		if s.slot(t) == slot && s.Threads[t].Running != 0 {
			return true
		}
	}
	return false
}

// overHops reports whether d is an agent's or maiD's message that would start a turn past
// the hop limit.
func (s *State) overHops(d DeliveryID) bool {
	dl := s.Deliveries[d]
	return s.HopLimit > 0 && dl.Kind != DPerson && dl.Hops > s.HopLimit
}

// turnHops is the hops of the turn t's agent works in. An agent's call can reach the kernel
// before the acceptance of the message that started its turn (they come from different
// sources), so while that message is on its way in, the turn is its.
func (s *State) turnHops(t ThreadID) int {
	if h := s.head(t); s.Threads[t].Running == 0 && h != 0 && s.Deliveries[h].State == DDispatching {
		return s.Deliveries[h].Hops
	}
	return s.Threads[t].Hops
}

// agentLoad counts the turns agents started that run in t's tree, and agents' messages on
// their way in to start one.
func (s *State) agentLoad(t ThreadID) int {
	root, n := s.root(t), 0
	for u := range ThreadID(len(s.Threads)) {
		th := s.Threads[u]
		if !th.Exists || s.root(u) != root {
			continue
		}
		if th.Running != 0 && s.turn(th.Running).ByAgent {
			n++
		} else if h := s.head(u); th.Running == 0 && h != 0 {
			if d := s.Deliveries[h]; d.State == DDispatching && (d.Kind == DBrief || d.Kind == DReply) {
				n++
			}
		}
	}
	return n
}

// floorTaken reports whether another participant of t's chat has the floor: its turn runs, or
// a message is on its way into its live process. One turn per conversation: the
// next speaker waits, then is handed what was said. A message whose process died (uncertain)
// holds nothing: its turn, if any, died with the process.
func (s *State) floorTaken(t ThreadID) bool {
	if mut("no-floor") {
		return false
	}
	chat := s.Threads[t].Chat
	for u := range ThreadID(len(s.Threads)) {
		if u != t && s.Threads[u].Exists && s.Threads[u].Chat == chat && s.Threads[u].Running != 0 {
			return true
		}
	}
	for _, d := range s.Deliveries {
		if d.Thread != t && d.State == DDispatching && s.Threads[d.Thread].Chat == chat {
			return true
		}
	}
	return false
}
