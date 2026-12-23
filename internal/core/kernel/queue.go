package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// hold raises t's hold to h. A lower hold never replaces a higher one: a crash during a
// Stop leaves the thread stopped, and nothing but a rebuild or a delete unfreezes it.
func (s *State) hold(t model.ThreadID, h model.Hold) {
	if th := s.thread(t); h > th.Hold {
		th.Hold = h
	}
}

// held reports whether t's queue waits: for its person (a hold), or for the one check of a
// cut, whose answer decides whether maiD continues by itself. A hold for hops is over once
// another message is next.
func (s *State) held(t model.ThreadID) bool {
	h := s.Threads[t].Hold
	return h != model.HoldNone && (h != model.HoldHops || s.overHops(s.head(t))) || s.checking(t)
}

// stopped reports whether whatever runs in t is to end. A failed import's thread is deleted with
// a hold that says why, not a Stop.
func (s *State) stopped(t model.ThreadID) bool {
	th := s.Threads[t]
	return th.Hold >= model.HoldStopped || th.Deleted
}

// checking reports whether one of t's sessions has a cut turn whose check decides what's next.
// A cut message holds the queue by itself, at its head.
func (s *State) checking(t model.ThreadID) bool {
	return slices.ContainsFunc(s.Threads[t].Parts, func(p model.ParticipantID) bool { return s.Parts[p].Cut == model.CutTurn })
}

// proceed is a person's go-ahead on t (a message, or sending one now): it clears its hold and
// unarchives it, and what agents queued there goes on as the person's, so its hops start
// again. It replaces maiD's own Continue. A pending kill is the process's, so it still happens.
func (s *State) proceed(t model.ThreadID) {
	th := s.thread(t)
	th.Hold, th.Archived, th.Hops = model.HoldNone, false, 0
	th.LastActive = s.Now
	for _, d := range th.Queue {
		s.delivery(d).Hops = 0
		if s.Deliveries[d].Kind == model.DContinue {
			s.delivery(d).Replaced = true
			s.cancel(t, d)
		}
	}
	for _, p := range th.Parts {
		s.part(p).Refused = false // a session to reopen before the message goes is asked again
	}
	s.settleOnly(t)
}

// settleOnly records that the person acted after a cut in t, so nothing is continued or held
// for it. A message cut on its way in is still checked, so it is neither lost nor sent twice.
func (s *State) settleOnly(t model.ThreadID) {
	h := s.head(t)
	for _, p := range s.Threads[t].Parts {
		pt := s.part(p)
		pt.AutoContinued, pt.Cut = false, model.CutNone
		if s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p {
			pt.Cut = model.CutCheckOnly
		}
	}
}

// enqueue adds d to t's queue: at the back, or, for a steer, at the front, behind a message
// already on its way in or being checked.
func (s *State) enqueue(t model.ThreadID, d model.DeliveryID, front bool) {
	th := s.thread(t)
	at := len(th.Queue)
	if front {
		at = s.taken(th.Queue)
	}
	th.Queue = slices.Insert(slices.Clone(th.Queue), at, d)
}

func (s *State) unqueue(t model.ThreadID, d model.DeliveryID) {
	th := s.thread(t)
	th.Queue = slices.DeleteFunc(slices.Clone(th.Queue), func(x model.DeliveryID) bool { return x == d })
}

// taken counts the messages at q's front that have left it for their agent: at most one.
func (s *State) taken(q []model.DeliveryID) int {
	if len(q) > 0 && s.Deliveries[q[0]].State != model.DQueued {
		return 1
	}
	return 0
}

// settle takes the message at t's head, which was on its way in, out of the queue.
func (s *State) settle(t model.ThreadID, st model.DState, why model.HeldWhy) {
	th := s.thread(t)
	d := s.delivery(th.Queue[0])
	d.State, d.Held = st, why
	th.Queue = slices.Clone(th.Queue[1:])
}

func (s *State) root(t model.ThreadID) model.ThreadID {
	for s.Threads[t].Parent != model.NoThread {
		t = s.Threads[t].Parent
	}
	return t
}

func (s *State) depth(t model.ThreadID) int {
	n := 0
	for ; s.Threads[t].Parent != model.NoThread; t = s.Threads[t].Parent {
		n++
	}
	return n
}

func (s *State) slot(p model.ParticipantID) int { return s.Parts[p].Slot }

func (s *State) effect(kind model.EKind, p model.ParticipantID) model.Effect {
	slot := s.slot(p)
	return model.Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: p, Thread: s.Parts[p].Thread}
}

func (s *State) procEffect(kind model.EKind, slot int) model.Effect {
	return model.Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: model.NoPart, Thread: model.NoThread}
}

// ready reports whether p's process takes anything: it is up, and neither a Force stop nor a
// polite shutdown is ending it. Everything sent to a session asks this first.
func (s *State) ready(p model.ParticipantID) bool {
	pr := s.Procs[s.slot(p)]
	return pr.State == model.PUp && pr.KillGen != pr.Gen && pr.StopGen != pr.Gen
}

// reachable reports whether p's session takes anything: it is open, not on its way out.
func (s *State) reachable(p model.ParticipantID) bool {
	return s.Parts[p].Session == model.SLive && s.ready(p)
}

// issue sends e. What it changes lets no other rule fire: a rule waits for effects to be
// answered, never for one to go out.
func (s *State) issue(b *model.Batch, e model.Effect) {
	s.NextEffect++
	e.ID = s.NextEffect
	s.Inflight = append(s.Inflight, e)
	b.Effects = append(b.Effects, e)
	if e.Thread != model.NoThread {
		s.noteChanged(e.Thread)
	}
}

func (s *State) hasInflight(match func(model.Effect) bool) bool {
	return slices.ContainsFunc(s.Inflight, match)
}

// inFlight reports whether an effect of kind for p's session awaits its answer.
func (s *State) inFlight(kind model.EKind, p model.ParticipantID) bool {
	return s.hasInflight(func(e model.Effect) bool { return e.Kind == kind && e.Part == p })
}

func (s *State) busy(p model.ParticipantID) bool {
	return s.hasInflight(func(e model.Effect) bool { return e.Part == p })
}

// takeInflight settles effect id, which is in flight: a process answers each effect it was sent
// once, and what it still says after its end is fenced by its generation.
func (s *State) takeInflight(id model.EffectID) model.Effect {
	i := slices.IndexFunc(s.Inflight, func(e model.Effect) bool { return e.ID == id })
	e := s.Inflight[i]
	s.Inflight = append(s.Inflight[:i:i], s.Inflight[i+1:]...)
	return e
}

func (s *State) dropInflight(match func(model.Effect) bool) {
	s.Inflight = slices.DeleteFunc(slices.Clone(s.Inflight), match)
}

// head is t's next message, or 0, whose state is none a message has.
func (s *State) head(t model.ThreadID) model.DeliveryID {
	if q := s.Threads[t].Queue; len(q) > 0 {
		return q[0]
	}
	return 0
}

// running returns a turn running in t, if any.
func (s *State) running(t model.ThreadID) model.TurnID {
	for _, p := range s.Threads[t].Parts {
		if r := s.Parts[p].Running; r != 0 {
			return r
		}
	}
	return 0
}

// byAgent reports whether a message of kind k is an agent's own, so the turn it starts counts
// toward its tree's MaxRunning.
func byAgent(k model.DKind) bool { return k == model.DBrief || k == model.DReply }

func (s *State) startTurn(p model.ParticipantID, id model.TurnID, stopping bool) {
	pt := s.part(p)
	th := s.thread(pt.Thread)
	s.index().turns[id] = len(s.Turns)
	s.Turns = append(s.Turns, model.Turn{ID: id, Thread: pt.Thread, Part: p, Running: true, Seen: pt.Seen,
		Stopping: stopping || s.stopped(pt.Thread)})
	pt.Running = id
	th.Draft, th.LastActive = false, s.Now
}

func (s *State) endTurn(p model.ParticipantID) {
	pt := s.part(p)
	id := pt.Running
	s.turn(id).Running = false
	pt.Running = 0
	if s.findTurn(id).ByAgent {
		s.freed(pt.Thread)
	}
	th := s.thread(pt.Thread)
	th.Log = append(th.Log, id)
	s.undo.ended = append(s.undo.ended, p)
}

// settledItem reports whether nothing more comes for it: it ended, and its turn did. A command
// may outlive its turn (Codex reports its end late: `codex-rs/core/src/unified_exec/async_watcher.rs`).
// A frozen thread takes nothing for its items but the end of a background task: its rebuild
// imports them.
func (s *State) settledItem(it *model.Item) bool {
	switch {
	case runningTask(it):
		return false
	case s.Threads[it.Thread].Hold == model.HoldFrozen:
		return true
	case it.Status == model.ItemRunning:
		return false
	}
	tu := s.findTurn(it.Turn)
	return tu == nil || !tu.Running
}

// forget drops p's settled items from memory.
func (s *State) forget(p model.ParticipantID) {
	x := s.index()
	x.items[p] = slices.DeleteFunc(x.items[p], func(i model.ItemID) bool {
		it := s.Items[i]
		if !s.settledItem(it) {
			return false
		}
		s.undo.forgot = append(s.undo.forgot, forgotten{i, it})
		delete(s.Items, i)
		return true
	})
	if len(x.items[p]) == 0 {
		delete(x.items, p)
	}
}

func (s *State) caps(p model.ParticipantID) model.Caps {
	return s.Procs[s.slot(p)].Caps
}

func (s *State) perSession(p model.ParticipantID) bool {
	return s.Instances[s.Parts[p].Instance].Scope == model.ScopeSession
}
