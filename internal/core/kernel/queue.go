package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// hold raises t's hold to h. A lower hold never replaces a higher one: a crash during a
// Stop leaves the thread stopped, and nothing but Rebuild unfreezes it.
func (s *State) hold(t model.ThreadID, h model.Hold) {
	if th := s.thread(t); h > th.Hold {
		th.Hold = h
	}
}

// held reports whether t's queue waits: for its person (a hold), or for the one check of a
// cut, whose answer decides whether maiD continues by itself.
func (s *State) held(t model.ThreadID) bool {
	return s.Threads[t].Hold != model.HoldNone || s.checking(t)
}

// checking reports whether one of t's sessions has cut work whose check decides what's next.
func (s *State) checking(t model.ThreadID) bool {
	for _, p := range s.Threads[t].Parts {
		if c := s.Parts[p].Cut; c == model.CutTurn || c == model.CutMessage {
			return true
		}
	}
	return false
}

// proceed is a person's go-ahead on t (a message, or sending one now): it clears every hold
// but a freeze and unarchives the thread. A check still pending runs, but continues and holds
// nothing: the person has taken over. A pending kill is the process's, so it still happens.
func (s *State) proceed(t model.ThreadID) {
	th := s.thread(t)
	if th.Hold != model.HoldFrozen {
		th.Hold = model.HoldNone
	}
	th.Force = false
	if !mut("send-keeps-archived") {
		th.Archived = false
	}
	if !mut("hops-kept-after-person") {
		// What agents queued here goes on as the person's: its hops start again.
		for _, d := range th.Queue {
			s.delivery(d).Hops = 0
		}
	}
	// The person acted after the cut, so nothing is continued; a message cut on its way in is
	// still checked, so it is neither lost nor sent twice.
	h := s.head(t)
	for _, p := range th.Parts {
		pt := s.part(p)
		pt.AutoContinued, pt.Cut = false, model.CutNone
		if h != 0 && s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p {
			pt.Cut = model.CutCheckOnly
		}
	}
}

// enqueue adds d to t's queue: at the back, or, for a steer, at the front, behind a message
// already on its way in or being checked.
func (s *State) enqueue(t model.ThreadID, d model.DeliveryID, front bool) {
	th := s.thread(t)
	if !front {
		th.Queue = append(th.Queue, d)
		return
	}
	pos := 0
	if len(th.Queue) > 0 && s.Deliveries[th.Queue[0]].State != model.DQueued {
		pos = 1
	}
	th.Queue = slices.Concat(th.Queue[:pos], []model.DeliveryID{d}, th.Queue[pos:])
}

func (s *State) unqueue(t model.ThreadID, d model.DeliveryID) {
	th := s.thread(t)
	th.Queue = slices.DeleteFunc(slices.Clone(th.Queue), func(x model.DeliveryID) bool { return x == d })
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

// onSlot lists the participants whose sessions run on slot.
func (s *State) onSlot(slot int) []model.ParticipantID { return s.Procs[slot].Parts }

// effect makes an effect for p's session, on its process's current generation.
func (s *State) effect(kind model.EKind, p model.ParticipantID) model.Effect {
	slot := s.slot(p)
	return model.Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: p, Thread: s.Parts[p].Thread}
}

// procEffect makes an effect for a process itself.
func (s *State) procEffect(kind model.EKind, slot int) model.Effect {
	return model.Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: model.NoPart, Thread: model.NoThread}
}

// draining reports whether the slot's current process is ending (by Force stop or polite
// shutdown). Nothing new is sent to a draining process: no open, prompt or check.
func (s *State) draining(slot int) bool {
	p := s.Procs[slot]
	return p.State != model.PDown && (p.KillGen == p.Gen || p.StopGen == p.Gen)
}

func (s *State) issue(b *model.Batch, e model.Effect) {
	s.NextEffect++
	e.ID = s.NextEffect
	s.Inflight = append(s.Inflight, e)
	b.Effects = append(b.Effects, e)
}

func (s *State) hasInflight(match func(model.Effect) bool) bool {
	return slices.ContainsFunc(s.Inflight, match)
}

// inFlight reports whether an effect of kind for p's session awaits its answer.
func (s *State) inFlight(kind model.EKind, p model.ParticipantID) bool {
	return s.hasInflight(func(e model.Effect) bool { return e.Kind == kind && e.Part == p })
}

// anyEffect makes takeInflight match an effect of any kind.
const anyEffect model.EKind = 255

func (s *State) takeInflight(id model.EffectID, kind model.EKind) (model.Effect, bool) {
	for i, e := range s.Inflight {
		if e.ID == id && (kind == anyEffect || e.Kind == kind) {
			s.Inflight = append(s.Inflight[:i:i], s.Inflight[i+1:]...)
			if e.Thread != model.NoThread {
				s.touch(e.Thread)
			}
			return e, true
		}
	}
	return model.Effect{}, false
}

func (s *State) dropInflight(match func(model.Effect) bool) {
	s.Inflight = slices.DeleteFunc(slices.Clone(s.Inflight), match)
}

func (s *State) head(t model.ThreadID) model.DeliveryID {
	if q := s.Threads[t].Queue; len(q) > 0 {
		return q[0]
	}
	return 0
}

func (s *State) popHead(t model.ThreadID, d model.DeliveryID) {
	q := s.Threads[t].Queue
	if len(q) == 0 || q[0] != d {
		panic("kernel: resolved delivery is not the head of its queue")
	}
	s.thread(t).Queue = append(q[:0:0], q[1:]...)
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

func (s *State) startTurn(p model.ParticipantID, id model.TurnID) {
	pt := s.part(p)
	s.index().turns[id] = len(s.Turns)
	s.Turns = append(s.Turns, model.Turn{ID: id, Thread: pt.Thread, Part: p, Running: true})
	pt.Running = id
	s.thread(pt.Thread).LastActive = s.Now
}

func (s *State) endTurn(p model.ParticipantID) {
	pt := s.part(p)
	if turn := s.turn(pt.Running); turn != nil {
		turn.Running = false
	}
	id := pt.Running
	pt.Running = 0
	th := s.thread(pt.Thread)
	th.LastActive = s.Now
	if id != 0 {
		th.Log = append(th.Log, id)
		// Settled conversation content lives in SQLite, not kernel RAM: release the
		// turn's streamed text segments while keeping each item's Len.
		x := s.index()
		for _, itemID := range x.turnItems[id] {
			s.item(itemID).Segs = nil
		}
		delete(x.turnItems, id)
	}
}

func (s *State) caps(p model.ParticipantID) model.Caps {
	return s.Procs[s.slot(p)].Caps
}

// perSession reports whether p's session has a process of its own.
func (s *State) perSession(p model.ParticipantID) bool {
	return s.Instances[s.Parts[p].Instance].Scope == model.ScopeSession
}
