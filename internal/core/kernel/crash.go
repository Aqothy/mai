package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// procLost applies the crash rule to every session on a process that ended: a crash, a Force
// stop, a release, or the daemon's own restart (restart). A turn it cut waits for its person. Work a
// Stop applied to isn't cut.
func (s *State) procLost(slot int, restart bool) {
	p := s.proc(slot)
	// Only a process that ended on its own says something about the provider.
	died, starting := !restart && p.State != model.PKilling, p.State == model.PStarting
	p.State = model.PDown
	lost := slices.DeleteFunc(slices.Clone(s.onSlot(slot)), func(q model.ParticipantID) bool {
		return s.Parts[q].Slot != slot || s.dormant(q)
	})
	var failed []model.ParticipantID
	for _, part := range lost {
		session := s.Parts[part].Session
		if s.lose(part, restart) && died && (starting || session == model.SOpening || session == model.SLive) {
			failed = append(failed, part)
		}
	}
	for _, part := range failed {
		// It ended with nothing running, and would start again at once, perhaps to end the same
		// way forever, so its person decides.
		s.openFailed(part)
	}
	s.dropInflight(func(e model.Effect) bool { return e.Slot == slot })
}

// lose applies the crash rule to p, whose session is gone or cut, and reports whether p was idle. The
// agent may have a message that was on its way in, so the message keeps its place in the queue, and the
// session that opens next says whether it goes again (arrived). By itself maiD opens one for that
// once, or a message that ends its agent would do so forever, and not after a restart, since its
// person may have sent it long ago.
func (s *State) lose(p model.ParticipantID, restart bool) (idle bool) {
	pt := s.part(p)
	t := pt.Thread
	s.touch(t)
	idle = pt.Running == 0
	for _, id := range s.Threads[t].Queue {
		if d := s.Deliveries[id]; d.State != model.DDispatching || d.To != p {
			continue
		}
		idle = false
		d := s.delivery(id)
		if !d.Stopping && (restart || d.Retried) {
			s.thread(t).Hold = model.HoldCut
		}
		d.State, d.Stopping, d.Unsure, d.Retried = model.DQueued, false, true, true
	}
	if r := pt.Running; r != 0 {
		if !s.findTurn(r).Stopping {
			s.thread(t).Hold = model.HoldCut
		}
		s.endTurn(p)
	}
	pt.Session, pt.Stale = model.SNone, false
	s.endSession(p)
	return idle
}

// arrived takes the word of the session that Open e opened on the messages that were on their way in
// when the last one ended: has, one for each, or none if its agent can't tell. One the agent has was
// in a turn that was cut. One it can't tell of is held, since sent again it might run twice. Either is
// its person's to go on from, unless they put another before it.
func (s *State) arrived(e model.Effect, has []model.Has) {
	for i, id := range e.Asks {
		if !s.Deliveries[id].Unsure {
			continue // its person canceled it meanwhile
		}
		d := s.delivery(id)
		d.Unsure = false
		if i < len(has) && has[i] == model.HasNot {
			continue // it goes like any other
		}
		if th := s.thread(e.Thread); th.Queue[0] == id {
			th.Hold = max(th.Hold, model.HoldCut)
		}
		if i >= len(has) || has[i] == model.HasUnknown {
			s.settle(id, model.DHeld, model.HeldMaybe)
			continue
		}
		s.settle(id, model.DAccepted, model.HeldNo)
		s.part(e.Part).Seen, s.part(e.Part).Lost = d.Hi, 0
	}
}

// lost records that p's next message goes to a session that holds nothing: its provider had none
// to reopen (ACP without session/load or session/resume), or no longer has it. So that message
// hands over every turn. Zed offers no way back to such a session (acp_thread
// `supports_session_history`); maiD keeps the chat, so it can continue there.
func (s *State) lost(p model.ParticipantID) {
	pt := s.part(p)
	pt.Seen, pt.Lost = 0, len(s.Threads[pt.Thread].Log)
	pt.PendingTitle = s.Threads[pt.Thread].Title != ""
}
