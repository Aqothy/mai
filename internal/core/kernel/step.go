package kernel

import "github.com/Aqothy/maiD/internal/core/model"

// MaxRounds bounds the rule fixpoint. Every rule either moves an entity forward along a
// finite graph or issues an effect the entity doesn't already have in flight, so the
// fixpoint is reached in a few rounds; exceeding the bound is a kernel bug.
const MaxRounds = 16

// Step applies one input, then runs the rules of what it touched to their fixpoint, and
// returns what must happen once the changes are durable.
func (s *State) Step(in model.Input) model.Batch {
	b, _ := s.step(in, false)
	return b
}

// StepAll is Step reconciling every thread and slot: the reference its dirty set is
// checked against.
func (s *State) StepAll(in model.Input) model.Batch {
	b, _ := s.step(in, true)
	return b
}

// step also returns the threads it changed.
func (s *State) step(in model.Input, all bool) (model.Batch, []int) {
	var b model.Batch
	s.dirty = dirty{all: all, cur: -1}
	s.begin()
	switch in.Kind {
	case model.ICommand:
		s.command(in, &b)
	case model.IAgent:
		s.agent(in)
	case model.IEvent:
		s.event(in)
	case model.IProcStarted:
		p := s.proc(in.Slot)
		if in.Gen == p.Gen && p.State == model.PStarting {
			p.State = model.PUp
			s.dropInflight(func(e model.Effect) bool { return e.Kind == model.EStart && e.Slot == in.Slot })
			s.touchProc(in.Slot)
		}
	case model.IProcExited:
		if in.Gen == s.Procs[in.Slot].Gen {
			s.procLost(in.Slot, false)
		}
	case model.IRecovered:
		// Every process that was running died with the last run: the same path as a process
		// exit, except that it says nothing about the provider. A slot that was down lost
		// nothing, so a check that hasn't started yet still runs.
		for slot := range s.Procs {
			if s.Procs[slot].State != model.PDown {
				s.procLost(slot, true)
			}
		}
		s.Inflight = nil
	case model.ITick:
		s.Now++
		if s.IdleAfter > 0 && !s.dirty.all {
			for t := range s.Threads {
				s.dirty.thread(t) // the idle release reads the clock
			}
		}
	case model.IPressure:
		s.pressure(&b)
	case model.IView:
		th := s.thread(in.Thread)
		th.Open, th.LastActive = in.Open, s.Now
		s.touch(in.Thread)
	}
	s.reconcile(&b)
	s.changes(&b)
	changed := s.dirty.changed
	s.dirty = dirty{}
	s.undo.on = false
	return b, changed
}

func (s *State) command(in model.Input, b *model.Batch) {
	c := s.client(in.Client)
	reply := func(r model.Result) { b.Replies = append(b.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: r}) }
	switch {
	case mut("no-seq-dedupe"):
	case in.Seq <= c.LastSeq:
		reply(model.RDuplicate)
		return
	case in.Seq > c.LastSeq+1:
		reply(model.ROutOfOrder)
		return
	}
	// Applying the command and recording its sequence commit together.
	c.LastSeq = in.Seq
	t := in.Thread
	switch in.Cmd {
	case model.CSend:
		t = s.Parts[in.Part].Thread
	case model.CSendNow, model.CCancel:
		t = s.Deliveries[in.Delivery].Thread
	}
	if s.Threads[t].Hold == model.HoldFrozen && in.Cmd != model.CRebuild {
		reply(model.RFrozen)
		return
	}
	s.touch(t)
	th := s.thread(t)
	switch in.Cmd {
	case model.CSend:
		d := s.delivery(in.Delivery)
		if d.State != model.DNone {
			reply(model.RInvalid)
			return
		}
		*d = model.Delivery{Thread: t, To: in.Part, State: model.DQueued, Kind: model.DPerson, Steer: in.Steer}
		s.enqueue(t, in.Delivery, in.Steer)
		th.LastActive = s.Now
		if !mut("send-keeps-stop") {
			s.proceed(t) // a person's message continues a held thread
		}
		if mut("send-cancels-kill") {
			s.proc(s.slot(in.Part)).KillGen = 0
		}
	case model.CStop:
		for u := range model.ThreadID(len(s.Threads)) {
			tree := in.Tree && !mut("stop-all-own-only") || mut("stop-cascades")
			if u == t || tree && s.Threads[u].Exists && s.inTree(u, t) {
				s.stop(u, in.Force, b)
			}
		}
	case model.CSendNow:
		d := s.delivery(in.Delivery)
		switch d.State {
		case model.DHeld:
			if d.Held != model.HeldStopped {
				d.Resends++ // it may have been taken before: the person chose to send it again
			}
			d.State, d.Held = model.DQueued, model.HeldNo
		case model.DQueued:
			s.unqueue(t, in.Delivery)
		default:
			reply(model.RInvalid)
			return
		}
		d.Steer = true
		s.enqueue(t, in.Delivery, true)
		th.LastActive = s.Now
		if !mut("send-now-keeps-hold") {
			s.proceed(t)
		}
	case model.CCancel:
		d := s.delivery(in.Delivery)
		switch d.State {
		case model.DHeld:
		case model.DQueued:
			s.unqueue(t, in.Delivery)
		default:
			reply(model.RInvalid)
			return
		}
		d.State, d.Held = model.DCanceled, model.HeldNo
	case model.CArchive:
		th.Archived = in.Archive
	case model.CRebuild:
		if th.Hold != model.HoldFrozen {
			reply(model.RInvalid)
			return
		}
		// The daemon re-imports the thread from the agent's own history; here, the thread
		// starts again from its session's next open. A message that was on its way in when it
		// froze can't be vouched for.
		th.Hold = model.HoldNone
		if h := s.head(t); h != 0 && s.Deliveries[h].State != model.DQueued {
			d := s.delivery(h)
			d.State, d.Held = model.DHeld, model.HeldMaybe
			s.popHead(t, h)
		}
		for _, p := range th.Parts {
			pt := s.part(p)
			pt.Cut, pt.AutoContinued = model.CutNone, false
			if pt.Session == model.SLive {
				s.release(b, p, model.WhyPerson)
			}
		}
	}
	reply(model.ROK)
}

// stop applies a person's Stop to one thread: its queue waits, and the messages queued in it
// as instructions (a person's, a brief, a Continue) are held until the person sends them
// now, as Codex and Claude Code put queued messages back in the input box on Esc. Replies
// stay queued: they go with the person's next message. Force stop also ends the processes
// the thread runs on, at once.
func (s *State) stop(t model.ThreadID, force bool, b *model.Batch) {
	th := s.thread(t)
	if th.Hold == model.HoldFrozen {
		return
	}
	s.hold(t, model.HoldStopped)
	s.touch(t)
	if !mut("stop-keeps-queue") {
		kept := th.Queue[:0:0]
		for i, id := range th.Queue {
			d := s.delivery(id)
			if i == 0 && d.State != model.DQueued || d.Kind == model.DReply {
				kept = append(kept, id)
				continue
			}
			d.State, d.Held = model.DHeld, model.HeldStopped
		}
		th.Queue = kept
	}
	for _, p := range th.Parts {
		pt := s.part(p)
		if force && !mut("force-ignored") {
			th.Force = true
			if proc := s.proc(s.slot(p)); proc.State != model.PDown {
				proc.KillGen = proc.Gen
				pt.ForceGen = proc.Gen
				s.touchProc(s.slot(p))
			}
		}
		if s.V1Stop && pt.Running != 0 {
			// Today: interrupt whatever runs now; a turn that starts later is not covered.
			e := s.effect(model.EInterrupt, p)
			e.Turn = pt.Running
			s.issue(b, e)
		}
	}
}

// agent applies a command from an agent principal. Its credential lives and dies with
// the caller's session, so it is fenced by the caller's process generation like an event.
func (s *State) agent(in model.Input) {
	p := s.Procs[in.Slot]
	if in.Gen != p.Gen || p.State != model.PUp || in.Cmd != model.CSpawn {
		return
	}
	caller := s.Parts[in.Part].Thread
	s.touch(caller)
	if !mut("spawn-no-key") {
		for _, sp := range s.Spawns {
			if sp.Key == in.Key {
				return // a retried call: the child exists; the tool result names it
			}
		}
	}
	if s.Threads[caller].Hold >= model.HoldStopped {
		return // a stopped agent starts no new work
	}
	child := model.NoThread
	for t := range model.ThreadID(len(s.Threads)) {
		if !s.Threads[t].Exists {
			child = t
			break
		}
	}
	if child == model.NoThread || s.MaxDepth > 0 && s.depth(caller)+1 > s.MaxDepth && !mut("depth-ignored") {
		return // the tree's ceiling: the call fails with ceiling_exceeded
	}
	s.Spawns = append(s.Spawns, model.Spawn{Key: in.Key, Child: child})
	c := s.thread(child)
	c.Exists, c.Parent, c.By, c.Owes, c.LastActive = true, caller, in.Part, true, s.Now
	s.Deliveries = append(s.Deliveries, model.Delivery{Thread: child, To: c.Parts[0], State: model.DQueued, Kind: model.DBrief,
		Hops: s.turnHops(caller) + 1})
	c.Queue = append(c.Queue, model.DeliveryID(len(s.Deliveries)-1))
	s.touch(child)
}

func (s *State) event(in model.Input) {
	p := s.Procs[in.Slot]
	if (in.Gen != p.Gen || p.State != model.PUp) && !mut("no-fence") {
		return // fenced: an older process, or one the kernel already counts as gone
	}
	pt := s.part(in.Part)
	s.touch(pt.Thread)
	if s.Threads[pt.Thread].Hold == model.HoldFrozen {
		s.frozenEvent(in)
		return
	}
	switch in.Ev {
	case model.EvOpened:
		if e, ok := s.takeInflight(in.Effect, model.EOpen); ok {
			s.part(e.Part).Session = model.SLive
		}
	case model.EvAccepted:
		if e, ok := s.takeInflight(in.Effect, model.EPrompt); ok {
			d := s.delivery(e.Delivery)
			d.State, d.Turn = model.DAccepted, in.Turn
			s.part(e.Part).Seen = d.Hi
			s.popHead(e.Thread, e.Delivery)
			if !e.Steer && !mut("accept-without-turn") {
				s.startTurn(e.Part, in.Turn)
				s.turn(in.Turn).ByAgent = d.Kind == model.DBrief || d.Kind == model.DReply
				s.thread(e.Thread).Hops = d.Hops
			}
		}
	case model.EvRejected:
		if e, ok := s.takeInflight(in.Effect, model.EPrompt); ok {
			// Back to the head of the queue: a steer whose turn had ended starts the next
			// one. A stale session is reopened first, which imports what ran outside.
			s.delivery(e.Delivery).State = model.DQueued
			if in.Stale && !mut("stale-keeps-session") {
				s.part(e.Part).Stale = true
			}
		}
	case model.EvTurnStarted:
		if pt.Running == 0 {
			s.startTurn(in.Part, in.Turn)
		}
	case model.EvTurnEnded:
		if pt.Running == in.Turn {
			s.endTurn(in.Part)
			pt.AutoContinued = false // the provider ended a turn: the work went on
		}
	case model.EvTaskStarted:
		pt.Tasks++
	case model.EvTaskEnded:
		pt.Tasks--
		s.thread(pt.Thread).LastActive = s.Now
	case model.EvDone, model.EvFailed:
		e, ok := s.takeInflight(in.Effect, anyEffect)
		if !ok || e.Part == model.NoPart {
			return
		}
		ept := s.part(e.Part)
		switch e.Kind {
		case model.EOpen:
			if in.Ev == model.EvFailed && !mut("open-fail-wedges") {
				ept.Session = model.SNone
				if !mut("open-fail-loops") {
					s.hold(e.Thread, model.HoldOpenFailed)
				}
			}
		case model.ERelease:
			if in.Ev == model.EvFailed {
				// The provider kept the session: it had work after all (a turn it started
				// itself, a task). It stays live.
				ept.Session = model.SLive
				break
			}
			// The session is gone; adapters report its turn's end first.
			if ept.Running != 0 {
				s.endTurn(e.Part)
			}
			ept.Session, ept.Stale = model.SNone, false
			if !s.Shared && !mut("open-on-released-proc") {
				// A per-session process (Claude Code) is exiting on stdin EOF; mark it
				// draining so nothing opens on it before IProcExited arrives.
				if p := s.proc(e.Slot); p.State != model.PDown {
					p.StopGen = p.Gen
				}
			}
		}
	case model.EvProbed:
		if e, ok := s.takeInflight(in.Effect, model.EProbe); ok {
			s.checked(e.Part, e.Delivery, in.Probe, in.Finished)
		}
	}
}
