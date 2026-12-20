package kernel

import (
	"cmp"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

func (s *State) reconcileThread(t model.ThreadID, b *model.Batch) bool {
	th := s.thread(t)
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
		if mut("reply-to-first-agent") || s.Parts[to].Removed {
			to = s.Threads[par].Address
		}
		d := s.newDelivery(0, model.Delivery{Thread: par, To: to, State: model.DQueued, Kind: model.DReply, From: t,
			Steer: true, Hops: th.Hops + 1})
		s.enqueue(par, d, false)
		s.thread(par).LastActive = s.Now
		s.touch(par)
		changed = true
	}
	if th.Hold == model.HoldFrozen {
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
func (s *State) reconcilePart(p model.ParticipantID, b *model.Batch) bool {
	pt := s.part(p)
	th := s.thread(pt.Thread)
	slot := s.slot(p)
	proc := s.Procs[slot]
	draining := s.draining(slot) && !mut("dispatch-while-draining")
	changed := false

	// Stop: while a thread is stopped, any turn running in it must end. Level-triggered,
	// so a turn that starts after the Stop (the lost-Stop case) is covered the moment
	// the kernel learns of it. No timer: the turn ends when the provider reports it, or
	// when a Force stop ends its process.
	if pt.Running != 0 {
		turn := s.turn(pt.Running)
		if th.Hold == model.HoldStopped && !turn.Stopping && !mut("stop-edge-triggered") {
			turn.Stopping = true
			changed = true
		}
		if turn.Stopping && !turn.Interrupted && proc.State == model.PUp && !draining {
			e := s.effect(model.EInterrupt, p)
			e.Turn = turn.ID
			s.issue(b, e)
			turn.Interrupted = true
			changed = true
		}
	}

	// Sync a person's rename to the session whenever it is live, including after a reopen
	// or a shared process restart, so the provider's title never deviates from maiD's.
	if pt.PendingTitle && pt.Session == model.SLive && proc.State == model.PUp &&
		(!draining || mut("title-while-draining")) && !s.inFlight(model.ETitle, p) {
		e := s.effect(model.ETitle, p)
		e.Text = th.Title
		s.issue(b, e)
		changed = true
	}

	// An archived thread's sessions, or a removed participant's, go once quiet, resumable or
	// not: its person is done with it. A stale session (changed outside maiD, or rebuilt after
	// a freeze) releases once its running turn and tasks end. Else the idle release: a session
	// nobody watches and nothing uses for IdleAfter.
	if (th.Archived && !mut("archive-keeps-session") || pt.Removed) && s.quiet(p) {
		s.release(b, p, model.WhyPerson)
		changed = true
	} else if pt.Stale && pt.Session == model.SLive && !pt.Refused && pt.Running == 0 && pt.Tasks == 0 &&
		!draining && !s.hasInflight(func(e model.Effect) bool { return e.Part == p }) {
		s.release(b, p, model.WhyStale)
		changed = true
	} else if s.IdleAfter > 0 && (!th.Open || mut("release-open-thread")) &&
		s.Now-th.LastActive >= s.IdleAfter && s.idle(p) {
		s.release(b, p, model.WhyIdle)
		changed = true
	}

	// An import opens at once, so its history shows before anyone sends, and a draft a client
	// shows does, so its options are live; a fork, like any thread, opens with its first message.
	if s.eager(p) && proc.State == model.PUp && !draining &&
		!s.inFlight(model.EOpen, p) {
		s.open(b, p)
		changed = true
	}

	// Answers: the person's, or, while the thread is stopped, cancelled, so a turn waiting on
	// its person can end.
	for _, r := range s.Asking {
		rq := s.Requests[r]
		if rq.Part != p || rq.State != model.ReqOpen || proc.State != model.PUp || draining {
			continue
		}
		if rq.Answer == "" && th.Hold == model.HoldStopped && !mut("stop-leaves-requests") {
			s.request(r).Answer = model.Cancelled
		}
		if s.Requests[r].Answer == "" {
			continue
		}
		e := s.effect(model.ERespond, p)
		e.Request = r
		s.issue(b, e)
		s.request(r).State = model.ReqAnswering
		changed = true
	}

	if len(pt.Pending) > 0 && pt.Session == model.SLive && proc.State == model.PUp && !draining &&
		!s.inFlight(model.EConfigure, p) {
		e := s.effect(model.EConfigure, p)
		e.Settings = pt.Pending
		s.issue(b, e)
		changed = true
	}

	// The one check after a cut. It reads the agent's own record; it opens no session and
	// sends nothing, so it runs on a held thread too, and nothing the agent might start by
	// itself can come of it.
	if pt.Cut != model.CutNone && proc.State == model.PUp && !draining &&
		!s.inFlight(model.EProbe, p) {
		e := s.effect(model.EProbe, p)
		if h := s.head(pt.Thread); h != 0 && s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p {
			e.Delivery = h
		}
		s.issue(b, e)
		changed = true
	}
	return changed
}

// dispatch sends t's next message to its participant: one turn at a time per thread, so the
// next speaker waits for the one that has the floor, then is handed what was said.
func (s *State) dispatch(t model.ThreadID, b *model.Batch) bool {
	head := s.head(t)
	if head == 0 || s.held(t) && !mut("dispatch-while-stopped") {
		return false
	}
	d := s.delivery(head)
	if d.State == model.DUncertain {
		return false // its check decides what goes next
	}
	p := d.To
	pt := s.part(p)
	slot := s.slot(p)
	if s.Procs[slot].State != model.PUp || s.draining(slot) && !mut("dispatch-while-draining") {
		return false
	}
	if s.running(t) == 0 && s.overHops(head) && !mut("hops-ignored") {
		// Agents went back and forth long enough: the next turn waits for a person.
		s.hold(t, model.HoldHops)
		return true
	}
	if pt.Stale {
		// Reopen the session before sending: resuming imports the turns that ran outside.
		// A running turn or background task is never cut for it.
		if pt.Session == model.SLive && !pt.Refused && pt.Running == 0 && pt.Tasks == 0 &&
			!s.hasInflight(func(e model.Effect) bool { return e.Part == p }) {
			s.release(b, p, model.WhyStale)
			return true
		}
		return false
	}
	if pt.Session == model.SNone && !s.inFlight(model.EOpen, p) {
		s.open(b, p)
		return true
	}
	if pt.Session != model.SLive || d.State != model.DQueued {
		return false
	}
	var join model.TurnID
	switch {
	case pt.Running != 0:
		// A steer joins the running turn, unless the agent can't steer or the turn is
		// being stopped: a message that joined it would end with it, unanswered. It then
		// starts the next turn instead.
		if !d.Steer || !s.caps(p).Steer || s.turn(pt.Running).Stopping && !mut("steer-into-stopping") {
			return false
		}
		join = pt.Running
	case s.running(t) != 0 && !mut("no-floor"):
		return false // another participant has the floor
	}
	if k := d.Kind; join == 0 && (k == model.DBrief || k == model.DReply) && s.MaxRunning > 0 &&
		s.agentLoad(t) >= s.MaxRunning && !mut("running-ignored") {
		return false // the tree runs as many turns agents started as it may
	}
	// Committed as Dispatching before the Prompt can leave (commit, then act). The thread's
	// turns this participant hasn't seen go with it as handoff context.
	if !mut("no-dispatching-state") {
		d.State = model.DDispatching
	}
	th := s.thread(t)
	d.Lo, d.Hi = pt.Seen, len(th.Log)
	if mut("seen-at-dispatch") {
		pt.Seen = d.Hi
	}
	th.LastActive = s.Now
	e := s.effect(model.EPrompt, p)
	e.Delivery, e.Turn, e.Steer, e.Lo, e.Hi = head, join, join != 0, d.Lo, d.Hi
	e.All = pt.Lost && !mut("lost-skips-own")
	s.issue(b, e)
	return true
}

// idle reports whether releasing p's session loses nothing: the provider can reopen it, or
// it is a draft's, and it is quiet.
func (s *State) idle(p model.ParticipantID) bool {
	return (s.caps(p).Resumable || s.Threads[s.Parts[p].Thread].Draft && !mut("draft-kept") ||
		mut("release-not-resumable")) && s.quiet(p)
}

// quiet reports whether p's session is open with no turn, message, check, background task,
// pending rename or effect in motion on it.
func (s *State) quiet(p model.ParticipantID) bool {
	pt := s.Parts[p]
	return pt.Session == model.SLive && !pt.Refused && !pt.PendingTitle && pt.Running == 0 && !s.waiting(p) && pt.Cut == model.CutNone &&
		!slices.ContainsFunc(s.Asking, func(r model.RequestID) bool { return s.Requests[r].Part == p }) &&
		(pt.Tasks == 0 || mut("release-ignores-tasks")) && !s.draining(s.slot(p)) &&
		!s.hasInflight(func(e model.Effect) bool { return e.Part == p && e.Kind != model.EStart && e.Kind != model.EKill })
}

// waiting reports whether a message for p is in its thread's queue.
func (s *State) waiting(p model.ParticipantID) bool {
	return slices.ContainsFunc(s.Threads[s.Parts[p].Thread].Queue, func(d model.DeliveryID) bool {
		return s.Deliveries[d].To == p
	})
}

// releasable reports whether p's session may go for idleness or memory.
func (s *State) releasable(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return th.Exists && th.Hold != model.HoldFrozen && s.idle(p)
}

// pressure releases one idle session: an unwatched one first, then the least recently
// active. The edge polls the OS level and sends IPressure while it stays high.
func (s *State) pressure(b *model.Batch) {
	victim := model.NoPart
	s.forLive(func(p model.ParticipantID) {
		if s.releasable(p) && (victim == model.NoPart || s.lessUsed(p, victim)) {
			victim = p
		}
	})
	if victim != model.NoPart {
		s.release(b, victim, model.WhyPressure)
	}
}

// trimWarm releases the least recently active quiet sessions no client shows, past WarmMax.
func (s *State) trimWarm(b *model.Batch) bool {
	if s.WarmMax == 0 {
		return false
	}
	count := 0
	s.forLive(func(p model.ParticipantID) {
		if !s.Threads[s.Parts[p].Thread].Open && s.releasable(p) {
			count++
		}
	})
	if count <= s.WarmMax {
		return false
	}
	warm := make([]model.ParticipantID, 0, count)
	s.forLive(func(p model.ParticipantID) {
		if !s.Threads[s.Parts[p].Thread].Open && s.releasable(p) {
			warm = append(warm, p)
		}
	})
	slices.SortStableFunc(warm, func(x, y model.ParticipantID) int {
		if mut("warm-releases-newest") {
			x, y = y, x
		}
		return cmp.Compare(s.Threads[s.Parts[x].Thread].LastActive, s.Threads[s.Parts[y].Thread].LastActive)
	})
	for _, p := range warm[:len(warm)-s.WarmMax] {
		s.release(b, p, model.WhyWarm)
	}
	return true
}

func (s *State) lessUsed(a, b model.ParticipantID) bool {
	ta, tb := s.Threads[s.Parts[a].Thread], s.Threads[s.Parts[b].Thread]
	if ta.Open != tb.Open && !mut("pressure-ignores-open") {
		return !ta.Open
	}
	return ta.LastActive < tb.LastActive
}

func (s *State) release(b *model.Batch, p model.ParticipantID, why model.Why) {
	e := s.effect(model.ERelease, p)
	e.Why = why
	s.issue(b, e)
	s.part(p).Session = model.SClosing
	s.touch(s.Parts[p].Thread)
}

// settled reports whether t has nothing left in motion: no turn, no Prompt or check out,
// no cut awaiting its check, no message it will still dispatch, and every child settled
// with its reply sent: an answer still owed to t is work t must take in before it answers.
// A held thread's queued messages wait for a person, so they don't hold its answer back; a
// message on its way in or being checked does. A frozen thread is settled: its parent is
// told, and can act on it.
func (s *State) settled(t model.ThreadID) bool {
	th := s.Threads[t]
	if th.Hold == model.HoldFrozen {
		return true
	}
	if !mut("reply-early") && s.running(t) != 0 {
		return false
	}
	if s.checking(t) ||
		s.hasInflight(func(e model.Effect) bool { return e.Thread == t && (e.Kind == model.EPrompt || e.Kind == model.EProbe) }) {
		return false
	}
	if h := s.head(t); h != 0 {
		st := s.Deliveries[h].State
		if !s.held(t) || st == model.DDispatching || st == model.DUncertain {
			return false
		}
	}
	for _, c := range th.Children {
		if s.Threads[c].Owes && !mut("reply-before-grandchild") || !s.settled(c) {
			return false
		}
	}
	return true
}

func (s *State) reconcileProc(slot int, b *model.Batch) bool {
	p := s.proc(slot)
	if p.State != model.PDown && p.KillGen == p.Gen {
		// Force stop: end the generation it named, at once, whatever runs on it: a hung
		// turn, a Prompt nobody answers, an open or a start that never finishes.
		if s.hasInflight(func(e model.Effect) bool { return e.Kind == model.EKill && e.Slot == slot }) {
			return false
		}
		if mut("force-waits-for-turn") && !s.anyTurn(slot) {
			return false
		}
		s.issue(b, s.procEffect(model.EKill, slot))
		return true
	}
	// A process is wanted for a session with a message to dispatch, a cut to check, or an
	// import or shown draft to open.
	wanted := false
	hasSession := false
	for _, q := range s.slotView(slot) {
		pt := s.Parts[q]
		if pt.Slot != slot {
			continue
		}
		th := s.Threads[pt.Thread]
		if !th.Exists {
			continue
		}
		if pt.Session != model.SNone || pt.Running != 0 {
			hasSession = true
		}
		h := s.head(pt.Thread)
		if th.Hold != model.HoldFrozen && (pt.Cut != model.CutNone || h != 0 && s.Deliveries[h].To == q && !s.held(pt.Thread) ||
			s.eager(q) && !mut("op-not-wanted")) {
			wanted = true
		}
	}
	if p.State == model.PUp {
		// Polite shutdown: end a running process once no session or pending check needs it.
		if p.StopGen == 0 && !hasSession && !wanted && !s.hasInflight(func(e model.Effect) bool { return e.Slot == slot }) {
			p.StopGen = p.Gen
			s.issue(b, s.procEffect(model.EStop, slot))
			return true
		}
		return false
	}
	if p.State != model.PDown || !wanted {
		return false
	}
	p.Gen++
	p.State = model.PStarting
	s.issue(b, s.procEffect(model.EStart, slot))
	return true
}

func (s *State) anyTurn(slot int) bool {
	return slices.ContainsFunc(s.onSlot(slot), func(p model.ParticipantID) bool { return s.Parts[p].Running != 0 })
}

// overHops reports whether d is an agent's or maiD's message that would start a turn past
// the hop limit.
func (s *State) overHops(d model.DeliveryID) bool {
	dl := s.Deliveries[d]
	return s.HopLimit > 0 && dl.Kind != model.DPerson && dl.Hops > s.HopLimit
}

// turnHops is the hops of the turn t's agent works in. An agent's call can reach the kernel
// before the acceptance of the message that started its turn (they come from different
// sources), so while that message is on its way in, the turn is its.
func (s *State) turnHops(t model.ThreadID) int {
	if h := s.head(t); s.running(t) == 0 && h != 0 && s.Deliveries[h].State == model.DDispatching {
		return s.Deliveries[h].Hops
	}
	return s.Threads[t].Hops
}

// agentLoad counts the turns agents started that run in t's tree, and agents' messages on
// their way in to start one.
func (s *State) agentLoad(t model.ThreadID) int {
	n := 0
	for _, u := range s.subtree(s.root(t)) {
		busy := false
		for _, p := range s.Threads[u].Parts {
			if r := s.Parts[p].Running; r != 0 {
				busy = true
				if s.findTurn(r).ByAgent {
					n++
				}
			}
		}
		if h := s.head(u); !busy && h != 0 {
			if d := s.Deliveries[h]; d.State == model.DDispatching && (d.Kind == model.DBrief || d.Kind == model.DReply) {
				n++
			}
		}
	}
	return n
}

// opening reports whether p's session has yet to open as its new thread's fork or import.
// Origin belongs to the thread's initial participant, not the mutable default addressee.
func (s *State) opening(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return th.Origin.Kind != model.OriginNew && th.Origin.Via == model.ViaPending && !th.Deleted &&
		len(th.Parts) > 0 && th.Parts[0] == p && s.Parts[p].Session == model.SNone
}

// eager reports whether p's session opens before any message: an import's, so its history
// shows, or that of a draft a client shows, so its options are live.
func (s *State) eager(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	if s.opening(p) {
		return th.Origin.Kind == model.OriginImport
	}
	return th.Draft && th.Exists && th.Open && (!th.Archived || mut("draft-archived-opens")) &&
		th.Hold == model.HoldNone && th.Address == p && !s.Parts[p].Removed &&
		s.Parts[p].Session == model.SNone && !mut("draft-not-opened")
}

// open opens p's session with the person's settings: as its thread's fork or import while that
// is pending, natively when the provider can, and otherwise new, which a fork's copied turns
// then reach as handoff.
func (s *State) open(b *model.Batch, p model.ParticipantID) {
	pt := s.part(p)
	e := s.effect(model.EOpen, p)
	e.Settings = merge(pt.Settings, pt.Pending)
	if s.opening(p) {
		th := s.thread(pt.Thread)
		e.Origin = th.Origin
		if th.Origin.Kind == model.OriginFork && !mut("fork-ignores-caps") && (!s.caps(p).Fork ||
			s.Instances[s.Parts[th.Origin.From].Instance].Provider != s.Instances[pt.Instance].Provider) {
			th.Origin.Via, e.Origin = model.ViaHistory, model.Origin{}
		}
	}
	s.issue(b, e)
	pt.Session = model.SOpening
}
