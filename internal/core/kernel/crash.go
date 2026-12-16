package kernel

// procLost applies the crash rule to every session on a process that ended: a
// crash, a Force stop, a release, or the daemon's own restart (restart). Work it cut is
// checked once against the agent's own record before anything else is sent; then maiD
// continues it by itself once, or the thread waits for its person.
func (s *State) procLost(slot int, restart bool) {
	p := &s.Procs[slot]
	lostGen := p.Gen
	// Only a process that ended on its own says something about the provider.
	unexpected := !restart && p.KillGen != lostGen && p.StopGen != lostGen
	neverUp := p.State == PStarting
	p.State, p.KillGen, p.StopGen = PDown, 0, 0
	s.touchProc(slot)
	for _, part := range s.onSlot(slot) {
		pt := &s.Parts[part]
		t := pt.Thread
		th := &s.Threads[t]
		if !th.Exists {
			continue
		}
		s.touch(t)
		forced := pt.ForceGen != 0 && pt.ForceGen == lostGen && !mut("force-crashes-self")
		pt.ForceGen = 0
		h := s.head(t)
		mine := h != 0 && s.Deliveries[h].To == part
		opening := pt.Session == SOpening || neverUp && mine && !s.held(t)
		pt.Session, pt.Tasks, pt.Stale = SNone, 0, false
		lastActive := th.LastActive
		running := pt.Running != 0
		if running {
			s.endTurn(part)
		}
		if th.Hold == HoldFrozen {
			continue // nothing about a frozen thread changes until it is rebuilt
		}
		uncertain, unsure := false, false
		if mine {
			d := &s.Deliveries[h]
			switch {
			case d.State == DDispatching && mut("recover-requeues"):
				d.State = DQueued
			case d.State == DDispatching && !s.NoHistory:
				d.State, uncertain = DUncertain, true
			case d.State == DUncertain && mut("check-again"):
				uncertain = true
			case d.State == DDispatching, d.State == DUncertain:
				// Nothing to check it against, or its one check was cut too.
				d.State, d.Held, unsure = DHeld, HeldMaybe, true
				s.popHead(t, h)
			}
		}
		prev := pt.Cut
		pt.Cut = CutNone
		switch {
		case forced || prev == CutCheckOnly || th.Hold >= HoldStopped && !mut("continue-when-stopped"):
			// The person ended it, acted since, or stopped it: settle the message on its way
			// in, and continue nothing.
			if uncertain {
				pt.Cut = CutCheckOnly
			}
		case prev != CutNone && mut("check-again"):
			pt.Cut = prev
		case prev != CutNone, unsure, running && s.NoHistory:
			// Its one check was cut too, or there is nothing to check against: the person
			// decides, and nothing is sent until they do.
			s.hold(t, HoldCut)
		case running:
			pt.Cut, pt.CutAt = CutTurn, lastActive
		case uncertain:
			pt.Cut, pt.CutAt = CutMessage, lastActive
		case unexpected && opening && !mut("open-death-restarts"):
			// The process ended before the session opened. Starting it again might end the
			// same way, so the thread waits for its person, as when the open fails.
			s.hold(t, HoldOpenFailed)
		}
		if mut("cut-always-holds") && (running || uncertain) && !forced && th.Hold < HoldStopped {
			pt.Cut = CutCheckOnly
			s.hold(t, HoldCut)
		}
	}
	s.dropInflight(func(e Effect) bool { return e.Slot == slot })
}

// checked takes the one check's answer for a cut on p's session: did the agent take the
// message that was on its way in (d, if any), and does its record show its last turn finished?
func (s *State) checked(p ParticipantID, d DeliveryID, probe Probe, finished bool) {
	pt := &s.Parts[p]
	t := pt.Thread
	th := &s.Threads[t]
	cut := pt.Cut
	pt.Cut = CutNone
	taken := false
	if d != 0 && s.Deliveries[d].State == DUncertain {
		dl := &s.Deliveries[d]
		if probe == ProbeTaken {
			dl.State, taken = DAccepted, true
			th.Hops = dl.Hops
			if !mut("seen-ignores-probe") {
				pt.Seen = dl.Hi
			}
		} else {
			dl.State, dl.Held = DHeld, HeldNotArrived // nothing is sent again on its own
		}
		s.popHead(t, d)
	}
	switch {
	case cut == CutCheckOnly, cut == CutNone: // the person acted after the cut
	case d != 0 && !taken:
		// It didn't arrive: the person decides whether to send it again, and what was
		// queued behind it waits, so nothing overtakes it.
		s.hold(t, HoldCut)
	case cut == CutMessage && !taken, finished && !mut("continue-finished"):
		// Nothing was cut after all: the agent had finished its turn before its process
		// ended. The next open's import brings its rows up to date.
	default:
		s.continueOrHold(p)
	}
}

// continueOrHold continues p's cut work by itself, once, as Claude's app and t3code do, or
// leaves it to the person: after a Stop, when it was already continued once and cut again,
// on an archived thread, or when the cut is older than ContinueWithin.
func (s *State) continueOrHold(p ParticipantID) {
	pt := &s.Parts[p]
	t := pt.Thread
	th := &s.Threads[t]
	switch {
	case th.Hold >= HoldStopped && !mut("continue-when-stopped"):
	case pt.AutoContinued && !mut("continue-twice"), th.Archived && !mut("continue-archived"),
		s.ContinueWithin > 0 && s.Now-pt.CutAt >= s.ContinueWithin && !mut("continue-stale"):
		s.hold(t, HoldCut)
	default:
		s.Deliveries = append(s.Deliveries, Delivery{Thread: t, To: p, State: DQueued, Kind: DContinue, Steer: true,
			Hops: th.Hops})
		s.enqueue(t, DeliveryID(len(s.Deliveries)-1), true)
		pt.AutoContinued = true
		th.LastActive = s.Now
	}
}
