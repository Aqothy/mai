package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// procLost applies the crash rule to every session on a process that ended: a crash, a Force
// stop, a release, or the daemon's own restart (restart). Work it cut is checked once against
// the agent's own record before anything else is sent; then maiD continues it by itself once,
// or the thread waits for its person. Work a Stop applied to isn't cut.
func (s *State) procLost(slot int, restart bool) {
	p := s.proc(slot)
	// Only a process that ended on its own says something about the provider.
	died := !restart && p.KillGen != p.Gen
	starting := p.State == model.PStarting
	p.State, p.KillGen, p.StopGen = model.PDown, 0, 0
	// Whom the end concerns is settled first: one session's cut can change what another waits for.
	lost := slices.DeleteFunc(slices.Clone(s.onSlot(slot)), func(q model.ParticipantID) bool {
		return s.slot(q) != slot || s.dormant(q)
	})
	var idle []model.ParticipantID
	for _, part := range lost {
		pt := s.part(part)
		t := pt.Thread
		s.touch(t)
		opening := pt.Session == model.SOpening || starting
		atRest := pt.Session == model.SLive && pt.Running == 0
		pt.Session, pt.Stale = model.SNone, false
		s.endSession(part)
		// A check that was pending has had its one try.
		checkable := pt.Cut == model.CutNone && !s.caps(part).NoHistory
		if h := s.head(t); s.Deliveries[h].State == model.DDispatching && s.Deliveries[h].To == part {
			d := s.delivery(h)
			d.State, pt.Cut = model.DUncertain, model.CutMessage
			s.freed(t)
			if d.Stopping {
				pt.Cut = model.CutCheckOnly
			}
		}
		if r := pt.Running; r != 0 {
			if !s.findTurn(r).Stopping && !pt.Removed {
				pt.Cut = model.CutTurn
			}
			s.endTurn(part)
		}
		s.lose(part)
		switch {
		case pt.Cut != model.CutNone && checkable:
			if pt.CutAt = s.Now; restart {
				pt.CutAt = s.Threads[t].LastActive // when the daemon died isn't known
			}
		case pt.Cut != model.CutNone:
			s.checked(part, model.ProbeUnknown, false)
		case died && opening:
			// The process ended before the session opened. Starting it again might end the same
			// way, so the thread waits for its person, as when the open fails.
			s.openFailed(part)
		case died && atRest:
			idle = append(idle, part)
		}
	}
	for _, part := range idle {
		// It is started again once, as cut work is continued once: a process that dies whenever it
		// is idle would otherwise start forever.
		if pt := s.part(part); s.wants(part) {
			if pt.AutoContinued {
				s.openFailed(part)
			}
			pt.AutoContinued = true
		}
	}
	s.dropInflight(func(e model.Effect) bool { return e.Slot == slot })
}

// checked takes the one check's answer for a cut on p's session: did the agent take the
// message that was on its way in, if any, and does its record show its last turn finished?
func (s *State) checked(p model.ParticipantID, probe model.Probe, finished bool) {
	pt := s.part(p)
	t := pt.Thread
	cut, known := pt.Cut, probe != model.ProbeUnknown
	pt.Cut = model.CutNone
	if h := s.head(t); s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p {
		switch probe {
		case model.ProbeTaken:
			pt.Seen = s.Deliveries[h].Hi
			s.settle(t, model.DAccepted, model.HeldNo)
		case model.ProbeNotTaken:
			s.settle(t, model.DHeld, model.HeldNotArrived) // nothing is sent again on its own
			known = false
		default:
			s.settle(t, model.DHeld, model.HeldMaybe)
		}
	}
	switch {
	case cut == model.CutCheckOnly, cut == model.CutNone: // the person acted since
	case !known:
		// It didn't arrive, or nothing can tell: the person decides, and what was queued behind
		// it waits, so nothing overtakes it.
		s.hold(t, model.HoldCut)
	case finished:
		// Nothing was cut after all: the agent had finished its turn before its process
		// ended. The next open's import brings its rows up to date.
		pt.AutoContinued = false
	default:
		s.continueOrHold(p)
	}
}

// continueOrHold continues p's cut work by itself, once, as Claude's app and t3code do, or
// leaves it to the person: when it was already continued once and cut again, or it may not.
func (s *State) continueOrHold(p model.ParticipantID) {
	pt := s.part(p)
	t := pt.Thread
	th := s.thread(t)
	if pt.AutoContinued || !s.mayContinue(p) {
		s.hold(t, model.HoldCut)
		return
	}
	d := s.newDelivery(0, model.Delivery{Thread: t, To: p, State: model.DQueued, Kind: model.DContinue, Steer: true,
		Hops: th.Hops})
	s.enqueue(t, d, true)
	pt.AutoContinued = true
}

// mayContinue reports whether maiD may continue p's cut work by itself: not on an archived
// thread, nor once the cut is older than ContinueWithin.
func (s *State) mayContinue(p model.ParticipantID) bool {
	pt := s.Parts[p]
	return !s.Threads[pt.Thread].Archived && s.Now-pt.CutAt < s.ContinueWithin
}

// lose forgets what p's provider was given when its session ends on an agent that can't
// reopen one (ACP without session/load or session/resume): the next session starts empty,
// and its first message hands over every turn. Zed offers no way back to such a session
// (acp_thread `supports_session_history`); maiD keeps the chat, so it can continue there.
func (s *State) lose(p model.ParticipantID) {
	if !s.caps(p).Resumable {
		pt := s.part(p)
		pt.Seen, pt.Lost = 0, len(s.Threads[pt.Thread].Log)
		pt.PendingTitle = s.Threads[pt.Thread].Title != ""
	}
}
