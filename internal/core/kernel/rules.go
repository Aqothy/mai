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
		par, to := th.Parent, th.By
		if mut("reply-to-first-agent") {
			to = s.Threads[par].Parts[0]
		}
		s.Deliveries = append(s.Deliveries, Delivery{Thread: par, To: to, State: DQueued, Kind: DReply, From: t,
			Steer: true, Hops: th.Hops + 1})
		s.enqueue(par, DeliveryID(len(s.Deliveries)-1), false)
		s.Threads[par].LastActive = s.Now
		s.touch(par)
		changed = true
	}
	if th.Hold == HoldFrozen {
		return changed // no rule acts on a frozen thread; its parent is still told
	}
	for _, p := range th.Parts {
		if s.reconcilePart(p, b) {
			changed = true
		}
	}
	return s.dispatch(t, b) || changed
}

// reconcilePart runs the rules of one session: Stop, release, and the one check after a cut.
func (s *State) reconcilePart(p ParticipantID, b *Batch) bool {
	pt := &s.Parts[p]
	th := &s.Threads[pt.Thread]
	slot := s.slot(p)
	proc := s.Procs[slot]
	draining := s.draining(slot) && !mut("dispatch-while-draining")
	changed := false

	// Stop: while a thread is stopped, any turn running in it must end. Level-triggered,
	// so a turn that starts after the Stop (the lost-Stop case) is covered the moment
	// the kernel learns of it. No timer: the turn ends when the provider reports it, or
	// when a Force stop ends its process.
	if !s.V1Stop && pt.Running != 0 {
		turn := s.turn(pt.Running)
		if th.Hold == HoldStopped && !turn.Stopping {
			turn.Stopping = true
			changed = true
		}
		if turn.Stopping && !turn.Interrupted && proc.State == PUp && !draining {
			e := s.effect(EInterrupt, p)
			e.Turn = turn.ID
			s.issue(b, e)
			turn.Interrupted = true
			changed = true
		}
	}

	// An archived thread's sessions go once quiet, resumable or not: its person is done
	// with it. Else the idle release: a session nobody watches and nothing uses for IdleAfter.
	if th.Archived && !mut("archive-keeps-session") && s.quiet(p) {
		s.release(b, p, WhyPerson)
		changed = true
	} else if s.IdleAfter > 0 && (!th.Open || mut("release-open-thread")) &&
		s.Now-th.LastActive >= s.IdleAfter && s.idle(p) {
		s.release(b, p, WhyIdle)
		changed = true
	}

	// The one check after a cut. It reads the agent's own record; it opens no session and
	// sends nothing, so it runs on a held thread too, and nothing the agent might start by
	// itself can come of it.
	if pt.Cut != CutNone && proc.State == PUp && !draining &&
		!s.hasInflight(func(e Effect) bool { return e.Kind == EProbe && e.Part == p }) {
		e := s.effect(EProbe, p)
		if h := s.head(pt.Thread); h != 0 && s.Deliveries[h].State == DUncertain && s.Deliveries[h].To == p {
			e.Delivery = h
		}
		s.issue(b, e)
		changed = true
	}
	return changed
}

// dispatch sends t's next message to its participant: one turn at a time per thread, so the
// next speaker waits for the one that has the floor, then is handed what was said.
func (s *State) dispatch(t ThreadID, b *Batch) bool {
	th := &s.Threads[t]
	head := s.head(t)
	if head == 0 || s.held(t) && !mut("dispatch-while-stopped") {
		return false
	}
	d := &s.Deliveries[head]
	if d.State == DUncertain {
		return false // its check decides what goes next
	}
	p := d.To
	pt := &s.Parts[p]
	slot := s.slot(p)
	if s.Procs[slot].State != PUp || s.draining(slot) && !mut("dispatch-while-draining") {
		return false
	}
	if s.running(t) == 0 && s.overHops(head) && !mut("hops-ignored") {
		// Agents went back and forth long enough: the next turn waits for a person.
		s.hold(t, HoldHops)
		return true
	}
	if pt.Stale {
		// Reopen the session before sending: resuming imports the turns that ran outside.
		// A running turn or background task is never cut for it.
		if pt.Session == SLive && pt.Running == 0 && pt.Tasks == 0 &&
			!s.hasInflight(func(e Effect) bool { return e.Part == p }) {
			s.release(b, p, WhyStale)
			return true
		}
		return false
	}
	if pt.Session == SNone && !s.hasInflight(func(e Effect) bool { return e.Kind == EOpen && e.Part == p }) {
		s.issue(b, s.effect(EOpen, p))
		pt.Session = SOpening
		return true
	}
	if pt.Session != SLive || d.State != DQueued {
		return false
	}
	var join TurnID
	switch {
	case pt.Running != 0:
		// A steer joins the running turn, unless the agent can't steer or the turn is
		// being stopped: a message that joined it would end with it, unanswered. It then
		// starts the next turn instead.
		if !d.Steer || !s.Steer || s.turn(pt.Running).Stopping && !mut("steer-into-stopping") {
			return false
		}
		join = pt.Running
	case s.running(t) != 0 && !mut("no-floor"):
		return false // another participant has the floor
	}
	if k := d.Kind; join == 0 && (k == DBrief || k == DReply) && s.MaxRunning > 0 &&
		s.agentLoad(t) >= s.MaxRunning && !mut("running-ignored") {
		return false // the tree runs as many turns agents started as it may
	}
	// Committed as Dispatching before the Prompt can leave (commit, then act). The thread's
	// turns this participant hasn't seen go with it as handoff context.
	if !mut("no-dispatching-state") {
		d.State = DDispatching
	}
	d.Lo, d.Hi = pt.Seen, len(th.Log)
	if mut("seen-at-dispatch") {
		pt.Seen = d.Hi
	}
	th.LastActive = s.Now
	e := s.effect(EPrompt, p)
	e.Delivery, e.Turn, e.Steer, e.Lo, e.Hi = head, join, join != 0, d.Lo, d.Hi
	s.issue(b, e)
	return true
}

// idle reports whether releasing p's session loses nothing: the provider can reopen it,
// and it is quiet.
func (s *State) idle(p ParticipantID) bool {
	return (s.Resumable || mut("release-not-resumable")) && s.quiet(p)
}

// quiet reports whether p's session is open with no turn, message, check, background task
// or effect in motion on it.
func (s *State) quiet(p ParticipantID) bool {
	pt := s.Parts[p]
	return pt.Session == SLive && pt.Running == 0 && len(s.Threads[pt.Thread].Queue) == 0 && pt.Cut == CutNone &&
		(pt.Tasks == 0 || mut("release-ignores-tasks")) && !s.draining(s.slot(p)) &&
		!s.hasInflight(func(e Effect) bool { return e.Part == p && e.Kind != EStart && e.Kind != EKill })
}

// releasable reports whether p's session may go for idleness or memory.
func (s *State) releasable(p ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return th.Exists && th.Hold != HoldFrozen && s.idle(p)
}

// pressure releases one idle session: an unwatched one first, then the least recently
// active. The edge polls the OS level and sends IPressure while it stays high.
func (s *State) pressure(b *Batch) {
	victim := NoPart
	for p := range ParticipantID(len(s.Parts)) {
		if s.releasable(p) && (victim == NoPart || s.lessUsed(p, victim)) {
			victim = p
		}
	}
	if victim != NoPart {
		s.release(b, victim, WhyPressure)
	}
}

// trimWarm releases the least recently active quiet sessions no client shows, past WarmMax.
func (s *State) trimWarm(b *Batch) bool {
	if s.WarmMax == 0 {
		return false
	}
	var warm []ParticipantID
	for p := range ParticipantID(len(s.Parts)) {
		if !s.Threads[s.Parts[p].Thread].Open && s.releasable(p) {
			warm = append(warm, p)
		}
	}
	if len(warm) <= s.WarmMax {
		return false
	}
	slices.SortStableFunc(warm, func(x, y ParticipantID) int {
		if mut("warm-releases-newest") {
			x, y = y, x
		}
		return cmp.Compare(s.Threads[s.Parts[x].Thread].LastActive, s.Threads[s.Parts[y].Thread].LastActive)
	})
	for _, p := range warm[:len(warm)-s.WarmMax] {
		s.release(b, p, WhyWarm)
	}
	return true
}

func (s *State) lessUsed(a, b ParticipantID) bool {
	ta, tb := s.Threads[s.Parts[a].Thread], s.Threads[s.Parts[b].Thread]
	if ta.Open != tb.Open && !mut("pressure-ignores-open") {
		return !ta.Open
	}
	return ta.LastActive < tb.LastActive
}

func (s *State) release(b *Batch, p ParticipantID, why Why) {
	e := s.effect(ERelease, p)
	e.Why = why
	s.issue(b, e)
	s.Parts[p].Session = SClosing
	s.touch(s.Parts[p].Thread)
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
	if !mut("reply-early") && s.running(t) != 0 {
		return false
	}
	if s.checking(t) ||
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
		s.issue(b, s.procEffect(EKill, slot))
		return true
	}
	// A process is wanted for a session with a message to dispatch, or a cut to check.
	wanted := false
	hasSession := false
	for _, q := range s.onSlot(slot) {
		pt := s.Parts[q]
		th := s.Threads[pt.Thread]
		if !th.Exists {
			continue
		}
		if pt.Session != SNone || pt.Running != 0 {
			hasSession = true
		}
		h := s.head(pt.Thread)
		if th.Hold != HoldFrozen && (pt.Cut != CutNone || h != 0 && s.Deliveries[h].To == q && !s.held(pt.Thread)) {
			wanted = true
		}
	}
	if p.State == PUp {
		// Polite shutdown: end a running process once no session or pending check needs it.
		if p.StopGen == 0 && !hasSession && !wanted && !s.hasInflight(func(e Effect) bool { return e.Slot == slot }) {
			p.StopGen = p.Gen
			s.issue(b, s.procEffect(EStop, slot))
			return true
		}
		return false
	}
	if p.State != PDown || !wanted {
		return false
	}
	p.Gen++
	p.State = PStarting
	s.issue(b, s.procEffect(EStart, slot))
	return true
}

func (s *State) anyTurn(slot int) bool {
	return slices.ContainsFunc(s.onSlot(slot), func(p ParticipantID) bool { return s.Parts[p].Running != 0 })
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
	if h := s.head(t); s.running(t) == 0 && h != 0 && s.Deliveries[h].State == DDispatching {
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
		busy := false
		for _, p := range th.Parts {
			if r := s.Parts[p].Running; r != 0 {
				busy = true
				if s.turn(r).ByAgent {
					n++
				}
			}
		}
		if h := s.head(u); !busy && h != 0 {
			if d := s.Deliveries[h]; d.State == DDispatching && (d.Kind == DBrief || d.Kind == DReply) {
				n++
			}
		}
	}
	return n
}
