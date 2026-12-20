package kernel

import "github.com/Aqothy/maiD/internal/core/model"

// procLost applies the crash rule to every session on a process that ended: a
// crash, a Force stop, a release, or the daemon's own restart (restart). Work it cut is
// checked once against the agent's own record before anything else is sent; then maiD
// continues it by itself once, or the thread waits for its person.
func (s *State) procLost(slot int, restart bool) {
	p := s.proc(slot)
	lostGen := p.Gen
	// Only a process that ended on its own says something about the provider.
	unexpected := !restart && p.KillGen != lostGen && p.StopGen != lostGen
	neverUp := p.State == model.PStarting
	p.State, p.KillGen, p.StopGen = model.PDown, 0, 0
	s.touchProc(slot)
	for _, part := range s.active(slot) {
		pt := s.part(part)
		t := pt.Thread
		th := s.thread(t)
		if !th.Exists {
			continue
		}
		s.touch(t)
		forced := pt.ForceGen != 0 && pt.ForceGen == lostGen && !mut("force-crashes-self")
		pt.ForceGen = 0
		h := s.head(t)
		mine := h != 0 && s.Deliveries[h].To == part
		opening := pt.Session == model.SOpening || neverUp && (mine && !s.held(t) || s.eager(part))
		s.lose(part)
		pt.Session, pt.Stale = model.SNone, false
		s.endSession(part)
		lastActive := th.LastActive
		running := pt.Running != 0
		if running {
			s.endTurn(part)
		}
		if th.Hold == model.HoldFrozen {
			continue // nothing about a frozen thread changes until it is rebuilt
		}
		uncertain, unsure := false, false
		if mine {
			d := s.delivery(h)
			switch {
			case d.State == model.DDispatching && mut("recover-requeues"):
				d.State = model.DQueued
			case d.State == model.DDispatching && !s.noHistory(part):
				d.State, uncertain = model.DUncertain, true
			case d.State == model.DUncertain && mut("check-again"):
				uncertain = true
			case d.State == model.DDispatching, d.State == model.DUncertain:
				// Nothing to check it against, or its one check was cut too.
				d.State, d.Held, unsure = model.DHeld, model.HeldMaybe, true
				s.popHead(t, h)
			}
		}
		prev := pt.Cut
		pt.Cut = model.CutNone
		switch {
		case forced || prev == model.CutCheckOnly || th.Hold >= model.HoldStopped && !mut("continue-when-stopped"):
			// The person ended it, acted since, or stopped it: settle the message on its way
			// in, and continue nothing.
			if uncertain {
				pt.Cut = model.CutCheckOnly
			}
		case prev != model.CutNone && mut("check-again"):
			pt.Cut = prev
		case prev != model.CutNone, unsure, running && s.noHistory(part):
			// Its one check was cut too, or there is nothing to check against: the person
			// decides, and nothing is sent until they do.
			s.hold(t, model.HoldCut)
		case running:
			pt.Cut, pt.CutAt = model.CutTurn, lastActive
		case uncertain:
			pt.Cut, pt.CutAt = model.CutMessage, lastActive
		case unexpected && opening && !mut("open-death-restarts"):
			// The process ended before the session opened. Starting it again might end the
			// same way, so the thread waits for its person, as when the open fails.
			s.openFailed(t)
		}
		if mut("cut-always-holds") && (running || uncertain) && !forced && th.Hold < model.HoldStopped {
			pt.Cut = model.CutCheckOnly
			s.hold(t, model.HoldCut)
		}
	}
	s.dropInflight(func(e model.Effect) bool { return e.Slot == slot })
}

// checked takes the one check's answer for a cut on p's session: did the agent take the
// message that was on its way in (d, if any), and does its record show its last turn finished?
func (s *State) checked(p model.ParticipantID, d model.DeliveryID, probe model.Probe, finished bool) {
	pt := s.part(p)
	t := pt.Thread
	th := s.thread(t)
	cut := pt.Cut
	pt.Cut = model.CutNone
	taken := false
	if d != 0 && s.Deliveries[d].State == model.DUncertain {
		dl := s.delivery(d)
		if probe == model.ProbeTaken {
			dl.State, taken = model.DAccepted, true
			th.Hops = dl.Hops
			if !mut("seen-ignores-probe") {
				pt.Seen = dl.Hi
			}
		} else {
			dl.State, dl.Held = model.DHeld, model.HeldNotArrived // nothing is sent again on its own
		}
		s.popHead(t, d)
	}
	switch {
	case cut == model.CutCheckOnly, cut == model.CutNone: // the person acted after the cut
	case d != 0 && !taken:
		// It didn't arrive: the person decides whether to send it again, and what was
		// queued behind it waits, so nothing overtakes it.
		s.hold(t, model.HoldCut)
	case cut == model.CutMessage && !taken, finished && !mut("continue-finished"):
		// Nothing was cut after all: the agent had finished its turn before its process
		// ended. The next open's import brings its rows up to date.
	default:
		s.continueOrHold(p)
	}
}

// continueOrHold continues p's cut work by itself, once, as Claude's app and t3code do, or
// leaves it to the person: after a Stop, when it was already continued once and cut again,
// on an archived thread, or when the cut is older than ContinueWithin.
func (s *State) continueOrHold(p model.ParticipantID) {
	pt := s.part(p)
	t := pt.Thread
	th := s.thread(t)
	switch {
	case th.Hold >= model.HoldStopped && !mut("continue-when-stopped"):
	case pt.AutoContinued && !mut("continue-twice"), th.Archived && !mut("continue-archived"),
		s.ContinueWithin > 0 && s.Now-pt.CutAt >= s.ContinueWithin && !mut("continue-stale"):
		s.hold(t, model.HoldCut)
	default:
		d := s.newDelivery(0, model.Delivery{Thread: t, To: p, State: model.DQueued, Kind: model.DContinue, Steer: true,
			Hops: th.Hops})
		s.enqueue(t, d, true)
		pt.AutoContinued = true
		th.LastActive = s.Now
	}
}

// lose forgets what p's provider was given when its session ends on an agent that can't
// reopen one (ACP without session/load or session/resume): the next session starts empty,
// and its first message hands over every turn. Zed offers no way back to such a session
// (acp_thread `supports_session_history`); maiD keeps the chat, so it can continue there.
func (s *State) lose(p model.ParticipantID) {
	pt := s.part(p)
	if (pt.Session == model.SLive || pt.Session == model.SClosing) && !s.caps(p).Resumable && !mut("lost-keeps-seen") {
		pt.Seen, pt.Lost = 0, true
		if s.Threads[pt.Thread].Title != "" {
			pt.PendingTitle = true
		}
	}
}

// noHistory reports whether a cut on p's session can't be checked: the provider keeps no
// record to check against, or the session is gone with it.
func (s *State) noHistory(p model.ParticipantID) bool {
	return s.caps(p).NoHistory || s.Parts[p].Lost && !mut("lost-checked")
}
