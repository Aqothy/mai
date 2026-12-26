package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// stopped reports whether whatever runs in t is to end.
func (s *State) stopped(t model.ThreadID) bool {
	return s.Threads[t].Hold >= model.HoldStopped || s.Threads[t].Archived
}

// proceed is a person's go-ahead on t (a message, or sending one now): it clears its hold and
// unarchives it. A pending kill is the process's, so it still happens.
func (s *State) proceed(t model.ThreadID) {
	th := s.thread(t)
	s.archive(t, false)
	s.hold(t, model.HoldNone, "")
	th.LastActive = s.Now
	for _, p := range th.Parts {
		s.part(p).Refused = false // a session to reopen before the message goes is asked again
	}
}

// place returns where in t's queue a person's new message goes. The first after a Stop or a cut
// goes before everything. Otherwise a steer goes behind their earlier steers and what is on its way
// in or about to start a turn, and any other message behind all of theirs. An agent's answer goes
// last: a person who changes course isn't kept waiting by it.
func (s *State) place(t model.ThreadID, steer bool) int {
	th := &s.Threads[t]
	if th.Hold >= model.HoldCut {
		return 0
	}
	r := s.running(t)
	i, idle := len(th.Queue), r == 0 || s.findTurn(r).Stopping
	for ; i > 0; i-- {
		d := s.Deliveries[th.Queue[i-1]]
		if (d.Kind != model.DReply || d.Steer) && (!steer || d.Steer || d.State == model.DDispatching || idle && i == 1) {
			break
		}
	}
	return i
}

// next returns the message in t's queue that can go now, or 0: with no turn running only the
// first, and otherwise the first that may join its agent's turn. Those that join wait in the turn
// together until the agent reads them, between two steps; any other goes alone. So does one that hands
// turns over: if its agent doesn't take it, the next message is to carry them.
func (s *State) next(t model.ThreadID) model.DeliveryID {
	th := &s.Threads[t]
	idle := s.running(t) == 0
	if th.Hold != model.HoldNone || s.hasInflight(func(e model.Effect) bool {
		return e.Kind == model.EPrompt && e.Thread == t && (idle || !e.Steer || len(s.Handoff(e)) > 0)
	}) {
		return 0
	}
	for _, id := range th.Queue {
		d := s.Deliveries[id]
		if d.State == model.DDispatching {
			continue
		}
		if s.takes(d.To) && (idle || (d.Steer || d.Kind == model.DReply) && s.steerable(d.To)) {
			return id
		}
		if idle {
			break
		}
	}
	return 0
}

// Handoff returns the turns Prompt e carries, since its session lacks them: other agents' that it hasn't
// been given, and its own that went with a session it lost.
func (s *State) Handoff(e model.Effect) []model.Turn {
	var out []model.Turn
	for i, id := range s.Threads[e.Thread].Log[e.Lo:e.Hi] {
		if t := s.findTurn(id); t.Part != e.Part || e.Lo+i < e.Own {
			out = append(out, *t)
		}
	}
	return out
}

// sends reports whether a message in t's queue is on its way in: its agent hasn't read it yet.
func (s *State) sends(t model.ThreadID) bool {
	return slices.ContainsFunc(s.Threads[t].Queue, func(id model.DeliveryID) bool { return s.Deliveries[id].State == model.DDispatching })
}

func (s *State) enqueue(t model.ThreadID, d model.DeliveryID, at int) {
	th := s.thread(t)
	th.Queue = slices.Insert(slices.Clip(th.Queue), at, d)
}

func (s *State) unqueue(t model.ThreadID, d model.DeliveryID) {
	th := s.thread(t)
	th.Queue = slices.DeleteFunc(slices.Clone(th.Queue), func(x model.DeliveryID) bool { return x == d })
}

// settle takes message id, which was sent, out of its queue.
func (s *State) settle(id model.DeliveryID, st model.DState, why model.HeldWhy) {
	d := s.delivery(id)
	d.State, d.Held = st, why
	s.unqueue(d.Thread, id)
}

func (s *State) effect(kind model.EKind, p model.ParticipantID) model.Effect {
	slot := s.Parts[p].Slot
	return model.Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: p, Thread: s.Parts[p].Thread}
}

func (s *State) procEffect(kind model.EKind, slot int) model.Effect {
	return model.Effect{Kind: kind, Slot: slot, Gen: s.Procs[slot].Gen, Part: model.NoPart, Thread: model.NoThread}
}

// ready reports whether p's process takes anything: it is up, and nothing is ending it.
func (s *State) ready(p model.ParticipantID) bool {
	return s.Procs[s.Parts[p].Slot].State == model.PUp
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

// endTurn ends p's turn. One that was cut (its session ended under it, or it failed) leaves what waits
// to its person, unless they had stopped it: sent now, the next message would likely fail too.
func (s *State) endTurn(p model.ParticipantID, cut bool) {
	pt := s.part(p)
	id := pt.Running
	tu := s.turn(id)
	tu.Running = false
	pt.Running = 0
	th := s.thread(pt.Thread)
	if cut && !tu.Stopping {
		s.hold(pt.Thread, model.HoldCut, "")
	}
	th.Log = append(th.Log, id)
	s.undo.ended = append(s.undo.ended, p)
}

// settledItem reports whether nothing more comes for it: it ended, and its turn did. A command
// may outlive its turn (Codex reports its end late: `codex-rs/core/src/unified_exec/async_watcher.rs`).
func (s *State) settledItem(it *model.Item) bool {
	if it.Status == model.ItemRunning {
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
	return s.Procs[s.Parts[p].Slot].Caps
}

func (s *State) perSession(p model.ParticipantID) bool {
	return s.Instances[s.Parts[p].Instance].Scope == model.ScopeSession
}
