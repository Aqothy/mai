package kernel

// procLost applies the crash rule to every thread on a process that ended: a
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
	for t := range ThreadID(len(s.Threads)) {
		th := &s.Threads[t]
		if s.slot(t) != slot || !th.Exists {
			continue
		}
		s.touch(t)
		forced := th.ForceGen != 0 && th.ForceGen == lostGen && !mut("force-crashes-self")
		th.ForceGen = 0
		opening := th.Session == SOpening || neverUp && s.head(t) != 0 && !s.held(t)
		th.Session, th.Tasks, th.Stale = SNone, 0, false
		lastActive := th.LastActive
		running := th.Running != 0
		if running {
			s.endTurn(t)
		}
		if th.Hold == HoldFrozen {
			continue // nothing about a frozen thread changes until it is rebuilt
		}
		uncertain, unsure := false, false
		if h := s.head(t); h != 0 {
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
		prev := th.Cut
		th.Cut = CutNone
		switch {
		case forced || prev == CutCheckOnly || th.Hold >= HoldStopped && !mut("continue-when-stopped"):
			// The person ended it, acted since, or stopped it: settle the message on its way
			// in, and continue nothing.
			if uncertain {
				th.Cut = CutCheckOnly
			}
		case prev != CutNone && mut("check-again"):
			th.Cut = prev
		case prev != CutNone, unsure, running && s.NoHistory:
			// Its one check was cut too, or there is nothing to check against: the person
			// decides, and nothing is sent until they do.
			s.hold(t, HoldCut)
		case running:
			th.Cut, th.CutAt = CutTurn, lastActive
		case uncertain:
			th.Cut, th.CutAt = CutMessage, lastActive
		case unexpected && opening && !mut("open-death-restarts"):
			// The process ended before the session opened. Starting it again might end the
			// same way, so the thread waits for its person, as when the open fails.
			s.hold(t, HoldOpenFailed)
		}
		if mut("cut-always-holds") && (running || uncertain) && !forced && th.Hold < HoldStopped {
			th.Cut = CutCheckOnly
			s.hold(t, HoldCut)
		}
	}
	s.dropInflight(func(e Effect) bool { return e.Slot == slot })
}

// checked takes the one check's answer for a cut on t: did the agent take the message that
// was on its way in (d, if any), and does its record show its last turn finished?
func (s *State) checked(t ThreadID, d DeliveryID, probe Probe, finished bool) {
	th := &s.Threads[t]
	cut := th.Cut
	th.Cut = CutNone
	taken := false
	if d != 0 && s.Deliveries[d].State == DUncertain {
		dl := &s.Deliveries[d]
		if probe == ProbeTaken {
			dl.State, taken = DAccepted, true
			th.Hops = dl.Hops
			if !mut("seen-ignores-probe") {
				th.Seen = dl.Hi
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
		s.continueOrHold(t)
	}
}

// continueOrHold continues t's cut work by itself, once, as Claude's app and t3code do, or
// leaves it to the person: after a Stop, when it was already continued once and cut again,
// on an archived thread, or when the cut is older than ContinueWithin.
func (s *State) continueOrHold(t ThreadID) {
	th := &s.Threads[t]
	switch {
	case th.Hold >= HoldStopped && !mut("continue-when-stopped"):
	case th.AutoContinued && !mut("continue-twice"), th.Archived && !mut("continue-archived"),
		s.ContinueWithin > 0 && s.Now-th.CutAt >= s.ContinueWithin && !mut("continue-stale"):
		s.hold(t, HoldCut)
	default:
		s.Deliveries = append(s.Deliveries, Delivery{Thread: t, State: DQueued, Kind: DContinue, Steer: true, Hops: th.Hops})
		s.enqueue(t, DeliveryID(len(s.Deliveries)-1), true)
		th.AutoContinued = true
		th.LastActive = s.Now
	}
}
