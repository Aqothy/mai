package kernel

import (
	"cmp"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

func (s *State) reconcileThread(t model.ThreadID, b *model.Batch) {
	th := s.thread(t)
	// Reply: a child that owes its parent an answer sends it once it settles. Owes is
	// cleared in the same step, so the reply exists exactly once, whatever crashes. It is a
	// steer: it joins the parent's running turn where the agent can steer, ahead of messages
	// meant for after that turn, as Codex delivers an agent's mail into the running turn.
	if th.Owes && s.settled(t) {
		th.Owes = false
		par, to := th.Parent, th.By
		if s.Parts[to].Removed {
			to = s.Threads[par].Address
		}
		d := s.newDelivery(0, model.Delivery{Thread: par, To: to, State: model.DQueued, Kind: model.DReply, From: t,
			Steer: true, Hops: th.Hops + 1})
		s.enqueue(par, d, s.steerable(to))
		s.noteChanged(t)
		s.touch(par)
	}
	for _, p := range th.Parts {
		s.reconcilePart(p, b)
	}
	s.dispatch(t, b)
}

// reconcilePart runs the rules of one session: Stop, release, open, what the session is to be
// told, and the one check after a cut.
func (s *State) reconcilePart(p model.ParticipantID, b *model.Batch) {
	if !s.ready(p) {
		return
	}
	pt := s.part(p)
	th := s.Threads[pt.Thread]
	s.endWork(p, b)
	if th.Deleted && s.free(p) {
		s.release(b, p, model.WhyPerson) // whatever waits in it, since nobody can reach it anymore
	}
	if th.Hold == model.HoldFrozen {
		return // nothing else is sent for a frozen thread
	}

	// A person's rename reaches the session whenever it is live, also after a reopen or a
	// restart, so the provider's title never deviates from maiD's.
	if pt.PendingTitle && pt.Session == model.SLive && !s.inFlight(model.ETitle, p) {
		e := s.effect(model.ETitle, p)
		e.Text = th.Title
		s.issue(b, e)
	}

	switch {
	case (th.Archived || pt.Removed) && s.quiet(p):
		// Its person is done with it, so its session goes, resumable or not.
		s.release(b, p, model.WhyPerson)
	case pt.Stale && s.free(p):
		// Changed outside maiD, or rebuilt after a freeze: the next open imports the changes.
		s.release(b, p, model.WhyStale)
	}

	// An import opens at once, so its history shows before anyone sends, and a draft a client
	// shows does, so its options are live; a fork, like any thread, opens with its first message.
	if s.eager(p) {
		s.open(b, p)
	}

	if len(pt.Pending) > 0 && pt.Session == model.SLive && !s.inFlight(model.EConfigure, p) {
		e := s.effect(model.EConfigure, p)
		e.Settings = pt.Pending
		s.issue(b, e)
	}

	// The one check after a cut. It reads the agent's own record; it opens no session and
	// sends nothing, so it runs on a held thread too, and nothing the agent might start by
	// itself can come of it.
	if pt.Cut != model.CutNone && !s.inFlight(model.EProbe, p) {
		e := s.effect(model.EProbe, p)
		if h := s.head(pt.Thread); s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p {
			e.Delivery = h
		}
		s.issue(b, e)
	}
}

// endWork ends p's turn if a Stop applies to it. Its interrupt goes out once: the provider
// reports the turn's end, however long that takes, or a Force stop ends its process. The
// requests the turn waits on are answered cancelled, since an agent waiting on an answer can't
// end its turn.
func (s *State) endWork(p model.ParticipantID, b *model.Batch) {
	r := s.Parts[p].Running
	if r == 0 || !s.findTurn(r).Stopping {
		return
	}
	if !s.findTurn(r).Interrupted {
		e := s.effect(model.EInterrupt, p)
		e.Turn = r
		s.issue(b, e)
		s.turn(r).Interrupted = true
	}
	for _, q := range s.Asking {
		if rq := s.Requests[q]; rq.Turn == r && rq.State == model.ReqOpen {
			s.answer(b, q, model.Cancelled)
		}
	}
}

// answer sends the answer to request r, which waits for one.
func (s *State) answer(b *model.Batch, r model.RequestID, text string) {
	rq := s.request(r)
	rq.State, rq.Answer = model.ReqAnswering, text
	e := s.effect(model.ERespond, rq.Part)
	e.Request = r
	s.issue(b, e)
}

// dispatch sends t's next message to its participant: one turn at a time per thread, so the
// next speaker waits for the one that has the floor, then is handed what was said.
func (s *State) dispatch(t model.ThreadID, b *model.Batch) {
	head := s.head(t)
	if th := s.thread(t); th.Hold == model.HoldHops && !s.overHops(head) {
		th.Hold = model.HoldNone // its person canceled the message that went too far, or moved one ahead
	}
	if s.held(t) || s.Deliveries[head].State != model.DQueued {
		return // a message on its way in, or being checked, decides what goes next
	}
	d := s.delivery(head)
	p := d.To
	pt := s.part(p)
	if !s.ready(p) {
		return
	}
	if s.running(t) == 0 && s.overHops(head) {
		// Agents went back and forth long enough: the next turn waits for a person.
		s.hold(t, model.HoldHops)
		s.touch(t)
		return
	}
	if pt.Session == model.SNone {
		s.open(b, p)
		return
	}
	if pt.Session != model.SLive || pt.Stale {
		return // a stale session is reopened first, which imports the turns that ran outside
	}
	var join model.TurnID
	switch {
	case pt.Running != 0:
		// A steer joins the running turn, unless the agent can't steer or the turn is
		// being stopped: a message that joined it would end with it, unanswered. It then
		// starts the next turn instead.
		if !d.Steer || !s.steerable(p) {
			return
		}
		join = pt.Running
	case s.running(t) != 0:
		return // another participant has the floor
	}
	if join == 0 && byAgent(d.Kind) && s.MaxRunning > 0 {
		root := s.root(t)
		if s.dirty.full == root || s.agentLoad(root) >= s.MaxRunning {
			s.dirty.full = root // no rule frees any, so the others that wait needn't count again
			return
		}
	}
	if d.Kind == model.DContinue && !s.mayContinue(p) {
		// Its thread was archived, or the daemon was down for long, before it could go.
		s.cancel(t, head)
		s.hold(t, model.HoldCut)
		s.touch(t)
		return
	}
	// Committed as Dispatching before the Prompt can leave (commit, then act). The thread's
	// turns this participant hasn't seen go with it as handoff context.
	d.State, d.Stopping = model.DDispatching, false
	th := s.thread(t)
	d.Lo, d.Hi = pt.Seen, len(th.Log)
	th.LastActive = s.Now
	if join == 0 {
		th.Hops = d.Hops
	}
	e := s.effect(model.EPrompt, p)
	e.Delivery, e.Turn, e.Steer, e.Lo, e.Hi, e.Own = head, join, join != 0, d.Lo, d.Hi, pt.Lost
	s.issue(b, e)
}

// steerable reports whether p runs a turn that a message can join.
func (s *State) steerable(p model.ParticipantID) bool {
	r := s.Parts[p].Running
	return r != 0 && s.caps(p).Steer && !s.findTurn(r).Stopping
}

// free reports whether p's session is open with no turn, background task or effect in motion
// on it, so releasing it cuts nothing. Deleting a thread ends its tasks.
func (s *State) free(p model.ParticipantID) bool {
	pt := s.Parts[p]
	return s.reachable(p) && !pt.Refused && pt.Running == 0 && (pt.Tasks == 0 || s.Threads[pt.Thread].Deleted) && !s.busy(p)
}

// quiet reports whether p's session is free, and nothing waits for it either: no message
// or request.
func (s *State) quiet(p model.ParticipantID) bool {
	return s.free(p) && !s.waiting(p) &&
		!slices.ContainsFunc(s.Asking, func(r model.RequestID) bool { return s.Requests[r].Part == p })
}

// idle reports whether releasing p's session loses nothing: it is quiet, and the provider can
// reopen it, or it is a draft's.
func (s *State) idle(p model.ParticipantID) bool {
	return (s.caps(p).Resumable || s.Threads[s.Parts[p].Thread].Draft) && s.quiet(p)
}

func (s *State) waiting(p model.ParticipantID) bool {
	return slices.ContainsFunc(s.Threads[s.Parts[p].Thread].Queue, func(d model.DeliveryID) bool {
		return s.Deliveries[d].To == p
	})
}

// releasable reports whether p's session may go for idleness or memory.
func (s *State) releasable(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return th.Hold != model.HoldFrozen && !th.Deleted && s.idle(p)
}

// pressure releases one idle session: an unwatched one first, then the least recently
// active. The edge polls the OS level and sends IPressure while it stays high.
func (s *State) pressure(b *model.Batch) {
	victim := model.NoPart
	for _, p := range s.live() {
		if th := s.Threads[s.Parts[p].Thread]; th.Draft && th.Open {
			continue // it would open again at once
		}
		if s.releasable(p) && (victim == model.NoPart || s.lessUsed(p, victim)) {
			victim = p
		}
	}
	if victim != model.NoPart {
		s.release(b, victim, model.WhyPressure)
	}
}

// trimWarm releases the least recently active quiet sessions no client shows, past WarmMax.
func (s *State) trimWarm(b *model.Batch) {
	if s.WarmMax == 0 {
		return
	}
	quiet := func(p model.ParticipantID) bool { return !s.Threads[s.Parts[p].Thread].Open && s.releasable(p) }
	count := 0
	for _, p := range s.live() {
		if quiet(p) {
			count++
		}
	}
	if count <= s.WarmMax { // nearly every step ends here, without allocating
		return
	}
	warm := slices.DeleteFunc(slices.Clone(s.live()), func(p model.ParticipantID) bool { return !quiet(p) })
	slices.SortStableFunc(warm, func(x, y model.ParticipantID) int {
		return cmp.Compare(s.Threads[s.Parts[x].Thread].LastActive, s.Threads[s.Parts[y].Thread].LastActive)
	})
	for _, p := range warm[:len(warm)-s.WarmMax] {
		s.release(b, p, model.WhyWarm)
	}
}

func (s *State) lessUsed(a, b model.ParticipantID) bool {
	ta, tb := s.Threads[s.Parts[a].Thread], s.Threads[s.Parts[b].Thread]
	if ta.Open != tb.Open {
		return !ta.Open
	}
	return ta.LastActive < tb.LastActive
}

func (s *State) release(b *model.Batch, p model.ParticipantID, why model.Why) {
	e := s.effect(model.ERelease, p)
	e.Why = why
	s.issue(b, e)
	s.part(p).Session = model.SClosing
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
	if s.running(t) != 0 || s.checking(t) || len(th.Queue) > 0 && (!s.held(t) || s.taken(th.Queue) > 0) {
		return false
	}
	for _, c := range th.Children {
		if s.Threads[c].Owes || !s.settled(c) {
			return false
		}
	}
	return true
}

func (s *State) reconcileProc(slot int, b *model.Batch) {
	p := s.proc(slot)
	if p.State != model.PDown && p.KillGen == p.Gen {
		// Force stop: end the generation it named, at once, whatever runs on it: a hung
		// turn, a Prompt nobody answers, an open or a start that never finishes.
		if s.hasInflight(func(e model.Effect) bool { return e.Kind == model.EKill && e.Slot == slot }) {
			return
		}
		s.issue(b, s.procEffect(model.EKill, slot))
		return
	}
	wanted, used := false, false
	for _, q := range s.onSlot(slot) {
		if s.Parts[q].Slot == slot {
			wanted = wanted || s.wants(q)
			used = used || s.Parts[q].Session != model.SNone
		}
	}
	switch {
	case p.State == model.PDown && wanted:
		p.Gen++
		p.State = model.PStarting
		s.issue(b, s.procEffect(model.EStart, slot))
	case p.State == model.PUp && p.StopGen == 0 && !wanted && !used:
		// Polite shutdown: nothing needs the process now.
		p.StopGen = p.Gen
		s.issue(b, s.procEffect(model.EStop, slot))
	}
}

// wants reports whether p needs a process: for a message to dispatch, a cut to check, or an
// import or shown draft to open.
func (s *State) wants(p model.ParticipantID) bool {
	pt := s.Parts[p]
	h := s.head(pt.Thread)
	return s.Threads[pt.Thread].Hold != model.HoldFrozen &&
		(pt.Cut != model.CutNone || h != 0 && s.Deliveries[h].To == p && !s.held(pt.Thread) || s.eager(p))
}

// overHops reports whether d would start a turn past the hop limit. A person's message is at
// hop 0.
func (s *State) overHops(d model.DeliveryID) bool {
	dl := s.Deliveries[d]
	return s.HopLimit > 0 && dl.Hops > s.HopLimit
}

// agentLoad counts the turns agents started that run in root's tree, and agents' messages on
// their way in to start one.
func (s *State) agentLoad(root model.ThreadID) int {
	n := 0
	for _, u := range s.subtree(root) {
		for _, p := range s.Threads[u].Parts {
			if r := s.Parts[p].Running; r != 0 && s.findTurn(r).ByAgent {
				n++
			}
		}
	}
	for _, e := range s.Inflight {
		if e.Kind == model.EPrompt && !e.Steer && byAgent(s.Deliveries[e.Delivery].Kind) && s.root(e.Thread) == root {
			n++
		}
	}
	return n
}

// opening reports whether p's thread waits to open as a fork or an import, which p's session
// does: Origin belongs to the thread's first participant, whoever is addressed now.
func (s *State) opening(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return th.Origin.Kind != model.OriginNew && th.Origin.Via == model.ViaPending && !th.Deleted && th.Parts[0] == p
}

// eager reports whether p's session opens before any message: an import's, so its history
// shows, or that of a draft a client shows, so its options are live.
func (s *State) eager(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return s.Parts[p].Session == model.SNone && (th.Origin.Kind == model.OriginImport && s.opening(p) && !s.stopped(s.Parts[p].Thread) ||
		th.Draft && th.Open && !th.Archived && th.Hold == model.HoldNone && th.Address == p)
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
		if th.Origin.Kind == model.OriginFork && (!s.caps(p).Fork || s.gap(th) ||
			s.Instances[s.Parts[th.Origin.From].Instance].Provider != s.Instances[pt.Instance].Provider) {
			th.Origin.Via, e.Origin = model.ViaHistory, model.Origin{}
		}
	}
	s.issue(b, e)
	pt.Session = model.SOpening
}

// gap reports whether the session t forks lacks a turn t copied: another agent's, that ended
// before the turn forked at but was never given to that turn's agent.
func (s *State) gap(t *model.Thread) bool {
	at := s.findTurn(t.Origin.At)
	return slices.ContainsFunc(t.Log[at.Seen:slices.Index(t.Log, at.ID)], func(id model.TurnID) bool { return s.findTurn(id).Part != at.Part })
}
