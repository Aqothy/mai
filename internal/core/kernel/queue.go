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

// stopped reports whether whatever runs in t is to end.
func (s *State) stopped(t model.ThreadID) bool {
	return s.Threads[t].Hold >= model.HoldStopped || s.Threads[t].Archived
}

// proceed is a person's go-ahead on t (a message, or sending one now): it clears its hold and
// unarchives it. A pending kill is the process's, so it still happens.
func (s *State) proceed(t model.ThreadID) {
	th := s.thread(t)
	s.archive(t, false)
	th.Hold, th.LastActive = model.HoldNone, s.Now
	for _, p := range th.Parts {
		s.part(p).Refused = false // a session to reopen before the message goes is asked again
	}
}

// place returns where in t's queue a person's new message goes. A steer goes behind their earlier
// steers and what is on its way in or about to start a turn, or first of all if it takes up work
// that was cut; any other message goes behind all of theirs. An agent's answer goes last: a person
// who changes course isn't kept waiting by it.
func (s *State) place(t model.ThreadID, steer bool) int {
	th := &s.Threads[t]
	if steer && th.Hold == model.HoldCut {
		return 0
	}
	i, idle := len(th.Queue), s.running(t) == 0
	for ; i > 0; i-- {
		d := s.Deliveries[th.Queue[i-1]]
		if (d.Kind != model.DReply || d.Steer) && (!steer || d.Steer || d.State == model.DDispatching || idle && i == 1) {
			break
		}
	}
	return i
}

// next returns the message in t's queue that can go now, or 0: with no turn running only the
// first, and otherwise the first that may join its agent's turn.
func (s *State) next(t model.ThreadID) model.DeliveryID {
	th := &s.Threads[t]
	if th.Hold != model.HoldNone || th.Sending != 0 {
		return 0
	}
	idle := s.running(t) == 0
	for _, id := range th.Queue {
		d := s.Deliveries[id]
		if s.takes(d.To) && (idle || (d.Steer || d.Kind == model.DReply) && s.steerable(d.To)) {
			return id
		}
		if idle {
			break
		}
	}
	return 0
}

// enqueue adds d to t's queue at index at.
func (s *State) enqueue(t model.ThreadID, d model.DeliveryID, at int) {
	th := s.thread(t)
	th.Queue = slices.Insert(slices.Clip(th.Queue), at, d)
}

func (s *State) unqueue(t model.ThreadID, d model.DeliveryID) {
	th := s.thread(t)
	th.Queue = slices.DeleteFunc(slices.Clone(th.Queue), func(x model.DeliveryID) bool { return x == d })
}

// settle takes the message on its way in to t out of the queue.
func (s *State) settle(t model.ThreadID, st model.DState, why model.HeldWhy) {
	id := s.Threads[t].Sending
	s.unqueue(t, id)
	s.thread(t).Sending = 0
	d := s.delivery(id)
	d.State, d.Held = st, why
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

// ready reports whether p's process takes anything: it is up, and nothing is ending it. Everything sent to a session asks this first.
func (s *State) ready(p model.ParticipantID) bool {
	return s.Procs[s.slot(p)].State == model.PUp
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

// running returns a turn running in t, if any.
func (s *State) running(t model.ThreadID) model.TurnID {
	for _, p := range s.Threads[t].Parts {
		if r := s.Parts[p].Running; r != 0 {
			return r
		}
	}
	return 0
}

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
