package kernel

// MaxRounds bounds the rule fixpoint. Every rule either moves an entity forward along a
// finite graph or issues an effect the entity doesn't already have in flight, so the
// fixpoint is reached in a few rounds; exceeding the bound is a kernel bug.
const MaxRounds = 16

// Step applies one input, then runs the rules of what it touched to their fixpoint, and
// returns what must happen once the changes are durable.
func (s *State) Step(in Input) Batch {
	b, _ := s.step(in, false)
	return b
}

// StepAll is Step reconciling every thread and slot: the reference its dirty set is
// checked against.
func (s *State) StepAll(in Input) Batch {
	b, _ := s.step(in, true)
	return b
}

// step also returns the threads it changed.
func (s *State) step(in Input, all bool) (Batch, []int) {
	var b Batch
	s.dirty = dirty{all: all, cur: -1}
	switch in.Kind {
	case ICommand:
		s.command(in, &b)
	case IAgent:
		s.agent(in)
	case IEvent:
		s.event(in)
	case IProcStarted:
		p := &s.Procs[in.Slot]
		if in.Gen == p.Gen && p.State == PStarting {
			p.State = PUp
			s.dropInflight(func(e Effect) bool { return e.Kind == EStart && e.Slot == in.Slot })
			s.touchProc(in.Slot)
		}
	case IProcExited:
		if in.Gen == s.Procs[in.Slot].Gen {
			s.procLost(in.Slot, false)
		}
	case IRecovered:
		// Every process that was running died with the last run: the same path as a process
		// exit, except that it says nothing about the provider. A slot that was down lost
		// nothing, so a check that hasn't started yet still runs.
		for slot := range s.Procs {
			if s.Procs[slot].State != PDown {
				s.procLost(slot, true)
			}
		}
		s.Inflight = nil
	case ITick:
		s.Now++
		if s.IdleAfter > 0 && !s.dirty.all {
			for t := range s.Threads {
				s.dirty.thread(t) // the idle release reads the clock
			}
		}
	case IPressure:
		s.pressure(&b)
	case IView:
		th := &s.Threads[in.Thread]
		th.Open, th.LastActive = in.Open, s.Now
		s.touch(in.Thread)
	}
	s.reconcile(&b)
	changed := s.dirty.changed
	s.dirty = dirty{}
	return b, changed
}

func (s *State) command(in Input, b *Batch) {
	c := &s.Clients[in.Client]
	reply := func(r Result) { b.Replies = append(b.Replies, Reply{in.Client, in.Seq, r}) }
	switch {
	case mut("no-seq-dedupe"):
	case in.Seq <= c.LastSeq:
		reply(RDuplicate)
		return
	case in.Seq > c.LastSeq+1:
		reply(ROutOfOrder)
		return
	}
	// Applying the command and recording its sequence commit together.
	c.LastSeq = in.Seq
	t := in.Thread
	if in.Cmd == CSendNow || in.Cmd == CCancel {
		t = s.Deliveries[in.Delivery].Thread
	}
	if s.Threads[t].Hold == HoldFrozen && in.Cmd != CRebuild {
		reply(RFrozen)
		return
	}
	s.touch(t)
	th := &s.Threads[t]
	switch in.Cmd {
	case CSend:
		d := &s.Deliveries[in.Delivery]
		if d.State != DNone {
			reply(RInvalid)
			return
		}
		*d = Delivery{Thread: t, State: DQueued, Kind: DPerson, Steer: in.Steer}
		s.enqueue(t, in.Delivery, in.Steer)
		th.LastActive = s.Now
		if !mut("send-keeps-stop") {
			s.proceed(t) // a person's message continues a held thread
		}
		if mut("send-cancels-kill") {
			s.Procs[s.slot(t)].KillGen = 0
		}
	case CStop:
		for u := range ThreadID(len(s.Threads)) {
			tree := in.Tree && !mut("stop-all-own-only") || mut("stop-cascades")
			if u == t || tree && s.Threads[u].Exists && s.inTree(u, t) {
				s.stop(u, in.Force, b)
			}
		}
	case CSendNow:
		d := &s.Deliveries[in.Delivery]
		switch d.State {
		case DHeld:
			if d.Held != HeldStopped {
				d.Resends++ // it may have been taken before: the person chose to send it again
			}
			d.State, d.Held = DQueued, HeldNo
		case DQueued:
			s.unqueue(t, in.Delivery)
		default:
			reply(RInvalid)
			return
		}
		d.Steer = true
		s.enqueue(t, in.Delivery, true)
		th.LastActive = s.Now
		if !mut("send-now-keeps-hold") {
			s.proceed(t)
		}
	case CCancel:
		d := &s.Deliveries[in.Delivery]
		switch d.State {
		case DHeld:
		case DQueued:
			s.unqueue(t, in.Delivery)
		default:
			reply(RInvalid)
			return
		}
		d.State, d.Held = DCanceled, HeldNo
	case CArchive:
		th.Archived = in.Archive
	case CRebuild:
		if th.Hold != HoldFrozen {
			reply(RInvalid)
			return
		}
		// The daemon re-imports the thread from the agent's own history; here, the thread
		// starts again from its session's next open. A message that was on its way in when it
		// froze can't be vouched for.
		th.Hold, th.Cut, th.AutoContinued = HoldNone, CutNone, false
		if h := s.head(t); h != 0 && s.Deliveries[h].State != DQueued {
			s.Deliveries[h].State, s.Deliveries[h].Held = DHeld, HeldMaybe
			s.popHead(t, h)
		}
		if th.Session == SLive {
			s.release(b, t, WhyPerson)
		}
	}
	reply(ROK)
}

// stop applies a person's Stop to one thread: its queue waits, and the messages queued in it
// as instructions (a person's, a brief, a Continue) are held until the person sends them
// now, as Codex and Claude Code put queued messages back in the input box on Esc. Replies
// stay queued: they go with the person's next message. Force stop also ends the processes
// the thread runs on, at once.
func (s *State) stop(t ThreadID, force bool, b *Batch) {
	th := &s.Threads[t]
	if th.Hold == HoldFrozen {
		return
	}
	s.hold(t, HoldStopped)
	s.touch(t)
	if !mut("stop-keeps-queue") {
		kept := th.Queue[:0:0]
		for i, id := range th.Queue {
			d := &s.Deliveries[id]
			if i == 0 && d.State != DQueued || d.Kind == DReply {
				kept = append(kept, id)
				continue
			}
			d.State, d.Held = DHeld, HeldStopped
		}
		th.Queue = kept
	}
	if force && !mut("force-ignored") {
		th.Force = true
		if p := &s.Procs[s.slot(t)]; p.State != PDown {
			p.KillGen = p.Gen
			th.ForceGen = p.Gen
			s.touchProc(s.slot(t))
		}
	}
	if s.V1Stop && th.Running != 0 {
		// Today: interrupt whatever runs now; a turn that starts later is not covered.
		slot := s.slot(t)
		s.issue(b, Effect{Kind: EInterrupt, Slot: slot, Gen: s.Procs[slot].Gen, Thread: t, Turn: th.Running})
	}
}

// agent applies a command from an agent principal. Its credential lives and dies with
// the caller's session, so it is fenced by the caller's process generation like an event.
func (s *State) agent(in Input) {
	p := s.Procs[in.Slot]
	if in.Gen != p.Gen || p.State != PUp || in.Cmd != CSpawn {
		return
	}
	s.touch(in.Thread)
	if !mut("spawn-no-key") {
		for _, sp := range s.Spawns {
			if sp.Key == in.Key {
				return // a retried call: the child exists; the tool result names it
			}
		}
	}
	if s.Threads[in.Thread].Hold >= HoldStopped {
		return // a stopped agent starts no new work
	}
	child := NoThread
	for t := range ThreadID(len(s.Threads)) {
		if !s.Threads[t].Exists {
			child = t
			break
		}
	}
	if child == NoThread || s.MaxDepth > 0 && s.depth(in.Thread)+1 > s.MaxDepth && !mut("depth-ignored") {
		return // the tree's ceiling: the call fails with ceiling_exceeded
	}
	s.Spawns = append(s.Spawns, Spawn{Key: in.Key, Child: child})
	c := &s.Threads[child]
	c.Exists, c.Parent, c.Owes, c.LastActive = true, in.Thread, true, s.Now
	s.Deliveries = append(s.Deliveries, Delivery{Thread: child, State: DQueued, Kind: DBrief, Hops: s.turnHops(in.Thread) + 1})
	c.Queue = append(c.Queue, DeliveryID(len(s.Deliveries)-1))
	s.touch(child)
}

func (s *State) event(in Input) {
	p := s.Procs[in.Slot]
	if (in.Gen != p.Gen || p.State != PUp) && !mut("no-fence") {
		return // fenced: an older process, or one the kernel already counts as gone
	}
	s.touch(in.Thread)
	if s.Threads[in.Thread].Hold == HoldFrozen {
		s.frozenEvent(in)
		return
	}
	switch in.Ev {
	case EvOpened:
		if e, ok := s.takeInflight(in.Effect, EOpen); ok {
			s.Threads[e.Thread].Session = SLive
		}
	case EvAccepted:
		if e, ok := s.takeInflight(in.Effect, EPrompt); ok {
			d := &s.Deliveries[e.Delivery]
			d.State, d.Turn = DAccepted, in.Turn
			s.Threads[e.Thread].Seen = d.Hi
			s.popHead(e.Thread, e.Delivery)
			if !e.Steer && !mut("accept-without-turn") {
				s.startTurn(e.Thread, in.Turn)
				s.turn(in.Turn).ByAgent = d.Kind == DBrief || d.Kind == DReply
				s.Threads[e.Thread].Hops = d.Hops
			}
		}
	case EvRejected:
		if e, ok := s.takeInflight(in.Effect, EPrompt); ok {
			// Back to the head of the queue: a steer whose turn had ended starts the next
			// one. A stale session is reopened first, which imports what ran outside.
			s.Deliveries[e.Delivery].State = DQueued
			if in.Stale && !mut("stale-keeps-session") {
				s.Threads[e.Thread].Stale = true
			}
		}
	case EvTurnStarted:
		if s.Threads[in.Thread].Running == 0 {
			s.startTurn(in.Thread, in.Turn)
		}
	case EvTurnEnded:
		th := &s.Threads[in.Thread]
		if th.Running == in.Turn {
			s.endTurn(in.Thread)
			th.AutoContinued = false // the provider ended a turn: the work went on
		}
	case EvTaskStarted:
		s.Threads[in.Thread].Tasks++
	case EvTaskEnded:
		th := &s.Threads[in.Thread]
		th.Tasks--
		th.LastActive = s.Now
	case EvDone, EvFailed:
		e, ok := s.takeInflight(in.Effect, anyEffect)
		if !ok {
			return
		}
		th := &s.Threads[e.Thread]
		switch e.Kind {
		case EOpen:
			if in.Ev == EvFailed && !mut("open-fail-wedges") {
				th.Session = SNone
				if !mut("open-fail-loops") {
					s.hold(e.Thread, HoldOpenFailed)
				}
			}
		case ERelease:
			if in.Ev == EvFailed {
				// The provider kept the session: it had work after all (a turn it started
				// itself, a task). It stays live.
				th.Session = SLive
				break
			}
			// The session is gone; adapters report its turn's end first.
			if th.Running != 0 {
				s.endTurn(e.Thread)
			}
			th.Session, th.Stale = SNone, false
			if !s.Shared && !mut("open-on-released-proc") {
				// A per-session process (Claude Code) is exiting on stdin EOF; mark it
				// draining so nothing opens on it before IProcExited arrives.
				if p := &s.Procs[e.Slot]; p.State != PDown {
					p.StopGen = p.Gen
				}
			}
		}
	case EvProbed:
		if e, ok := s.takeInflight(in.Effect, EProbe); ok {
			s.checked(e.Thread, e.Delivery, in.Probe, in.Finished)
		}
	}
}
