package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// procLost applies the crash rule to every session on a process that ended: a crash, a Force
// stop, a release, or the daemon's own restart (restart). What it cut waits for its person: maiD
// can't know whether the agent took a message on its way in, and sends nothing twice by itself.
// Work a Stop applied to isn't cut.
func (s *State) procLost(slot int, restart bool) {
	p := s.proc(slot)
	// Only a process that ended on its own says something about the provider.
	died, starting := !restart && p.State != model.PKilling, p.State == model.PStarting
	p.State = model.PDown
	lost := slices.DeleteFunc(slices.Clone(s.onSlot(slot)), func(q model.ParticipantID) bool {
		return s.Parts[q].Slot != slot
	})
	var failed []model.ParticipantID
	for _, part := range lost {
		pt := s.part(part)
		t := pt.Thread
		s.touch(t)
		idle := pt.Running == 0
		if d := s.Deliveries[s.Threads[t].Sending]; d.State == model.DDispatching && d.To == part {
			idle = false
			s.settle(t, model.DHeld, model.HeldMaybe)
			if !d.Stopping {
				s.hold(t, model.HoldCut)
			}
		}
		if r := pt.Running; r != 0 {
			if !s.findTurn(r).Stopping && !pt.Removed {
				s.hold(t, model.HoldCut)
			}
			s.endTurn(part)
		}
		if died && idle && (starting || pt.Session == model.SOpening || pt.Session == model.SLive) {
			failed = append(failed, part)
		}
		pt.Session, pt.Stale = model.SNone, false
		s.endSession(part)
	}
	for _, part := range failed {
		// It ended with nothing running, and would start again at once, perhaps to end the same
		// way forever, so its person decides.
		s.openFailed(part)
	}
	s.dropInflight(func(e model.Effect) bool { return e.Slot == slot })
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
