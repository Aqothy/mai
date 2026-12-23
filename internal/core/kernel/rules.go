package kernel

import (
	"cmp"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

func (s *State) reconcileThread(t model.ThreadID, b *model.Batch) {
	th := s.thread(t)
	// Reply: a child that owes its parent an answer sends it once it settles. Owes is
	// cleared in the same step, so the reply exists exactly once, whatever crashes. It joins the
	// parent's running turn where the agent can steer, as Codex delivers an agent's mail into the
	// running turn.
	if th.Owes && s.settled(t) {
		th.Owes = false
		par, to := th.Parent, th.By
		if s.Parts[to].Removed {
			to = s.Threads[par].Address
		}
		d := s.newDelivery(0, model.Delivery{Thread: par, To: to, State: model.DQueued, Kind: model.DReply, From: t})
		s.enqueue(par, d, len(s.Threads[par].Queue))
		s.noteChanged(t)
		s.touch(par)
	}
	for _, p := range th.Parts {
		s.reconcilePart(p, b)
	}
	s.dispatch(t, b)
}

// reconcilePart runs the rules of one session: Stop, release, open, and what the session is to
// be told.
func (s *State) reconcilePart(p model.ParticipantID, b *model.Batch) {
	if !s.ready(p) {
		return
	}
	pt := s.part(p)
	th := s.Threads[pt.Thread]
	if th.Deleted && s.abandoned(pt.Slot) {
		return // its process is ended
	}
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

	if pt.Session == model.SNone && s.wants(p) {
		s.open(b, p)
	}

	if len(pt.Pending) > 0 && pt.Session == model.SLive && !s.inFlight(model.EConfigure, p) {
		e := s.effect(model.EConfigure, p)
		e.Settings = pt.Pending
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
	id := s.next(t)
	if id == 0 {
		return
	}
	d := s.delivery(id)
	p := d.To
	pt := s.part(p)
	join := pt.Running
	// Committed as Dispatching before the Prompt can leave (commit, then act). The thread's
	// turns this participant hasn't seen go with it as handoff context.
	th := s.thread(t)
	th.Sending, d.State, d.Stopping = id, model.DDispatching, false
	d.Lo, d.Hi = pt.Seen, len(th.Log)
	th.LastActive = s.Now
	e := s.effect(model.EPrompt, p)
	e.Delivery, e.Turn, e.Steer, e.Lo, e.Hi, e.Own = id, join, join != 0, d.Lo, d.Hi, pt.Lost
	s.issue(b, e)
}

// takes reports whether p's session takes a message: it is open, and not to be reopened first, which
// imports the turns that ran outside maiD; and it has been sent every setting its person chose. One
// they changed again before the agent answered goes out after that answer, and what they send next
// after it.
func (s *State) takes(p model.ParticipantID) bool {
	pt := &s.Parts[p]
	return s.reachable(p) && !pt.Stale && (len(pt.Pending) == 0 || s.hasInflight(func(e model.Effect) bool {
		return e.Part == p && slices.Equal(e.Settings, pt.Pending)
	}))
}

// steerable reports whether p runs a turn that a message can join. One that joined a turn being
// stopped would end with it, unanswered.
func (s *State) steerable(p model.ParticipantID) bool {
	r := s.Parts[p].Running
	return r != 0 && s.caps(p).Steer && !s.findTurn(r).Stopping && !s.findTurn(r).NoSteer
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

// waiting reports whether a message is to go to p without its person doing anything more.
func (s *State) waiting(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return th.Hold == model.HoldNone && slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool {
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

// settled reports whether t has nothing left in motion: no turn, no Prompt out, no
// message it will still dispatch, and every child settled with its reply sent: an answer still
// owed to t is work t must take in before it answers. A held thread's queued messages wait for
// a person, so they don't hold its answer back; a message on its way in does. A frozen thread is
// settled: its parent is told, and can act on it. So is a deleted one, whose agent nobody can stop.
func (s *State) settled(t model.ThreadID) bool {
	th := s.Threads[t]
	if th.Hold == model.HoldFrozen || th.Deleted {
		return true
	}
	if s.running(t) != 0 || len(th.Queue) > 0 && (th.Hold == model.HoldNone || th.Sending != 0) {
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
	if s.abandoned(slot) {
		s.kill(slot)
	}
	if p.State == model.PKilling {
		// At once, whatever runs on it: a hung turn, a Prompt nobody answers, an open or a start
		// that never finishes.
		if !s.hasInflight(func(e model.Effect) bool { return e.Kind == model.EKill && e.Slot == slot }) {
			s.issue(b, s.procEffect(model.EKill, slot))
		}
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
	case p.State == model.PUp && !wanted && !used:
		// Polite shutdown: nothing needs the process now.
		p.State = model.PStopping
		s.issue(b, s.procEffect(model.EStop, slot))
	}
}

// abandoned reports whether only deleted threads are left on slot's process: it is ended at once,
// since nobody can stop an agent that hangs there.
func (s *State) abandoned(slot int) bool {
	p := s.Procs[slot]
	on, starting := s.onSlot(slot), p.State == model.PStarting
	if starting {
		on = p.Parts // a session it would open next isn't on record yet
	}
	used := false
	for _, q := range on {
		if s.Parts[q].Slot != slot || !starting && s.Parts[q].Session == model.SNone {
			continue
		}
		if !s.Threads[s.Parts[q].Thread].Deleted {
			return false
		}
		used = true
	}
	return used
}

// wants reports whether p is to have a session: the first message that waits is for it, or its
// thread is an import, so its history shows before anyone sends, or a draft a client shows, so its
// options are live. A fork, like any thread, opens with its first message.
func (s *State) wants(p model.ParticipantID) bool {
	th := &s.Threads[s.Parts[p].Thread]
	return th.Hold == model.HoldNone && (len(th.Queue) > 0 && s.Deliveries[th.Queue[0]].To == p ||
		th.Origin.Kind == model.OriginImport && s.opening(p) ||
		th.Draft && th.Open && !th.Archived && th.Address == p)
}

// opening reports whether p's thread waits to open as a fork or an import, which p's session
// does: Origin belongs to the thread's first participant, whoever is addressed now.
func (s *State) opening(p model.ParticipantID) bool {
	th := s.Threads[s.Parts[p].Thread]
	return th.Origin.Kind != model.OriginNew && th.Origin.Via == model.ViaPending && th.Parts[0] == p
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
