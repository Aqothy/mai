package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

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
	case model.ISignedIn:
		for p, pt := range s.Parts {
			if pt.Instance == in.Instance && pt.Session != model.SNone {
				s.part(model.ParticipantID(p)).Stale = true
				s.touch(pt.Thread)
			}
		}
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
	if in.Ev == model.EvItem || in.Ev == model.EvAppend {
		s.itemEvent(in)
		return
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
			s.applied(e.Part, in.Text)
			if e.Op != 0 && s.Ops[e.Op].State == model.OpRunning {
				s.op(e.Op).State = model.OpDone
				s.thread(e.Thread).Op = 0
			}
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
		s.upsert(in.Part, in.Item, in.Turn, model.ItemTask, model.ItemRunning, "")
	case model.EvTaskEnded:
		pt.Tasks--
		s.thread(pt.Thread).LastActive = s.Now
		if int(in.Item) < len(s.Items) && s.Items[in.Item].Exists {
			s.item(in.Item).Status = model.ItemDone
		}
	case model.EvDone, model.EvFailed:
		e, ok := s.takeInflight(in.Effect, anyEffect)
		if !ok || e.Part == model.NoPart {
			return
		}
		ept := s.part(e.Part)
		switch e.Kind {
		case model.EConfigure:
			if in.Ev == model.EvDone {
				s.applied(e.Part, e.Text)
			} else {
				// The agent refused the settings: the participant shows the ones its session has.
				ept.Config, ept.Configuring = ept.Applied, false
			}
		case model.ERespond:
			if in.Ev == model.EvDone {
				s.closeRequest(e.Request)
			} else if rq := s.request(e.Request); rq.State == model.ReqAnswering {
				rq.State = model.ReqOpen // the rule sends the answer again
			}
		case model.EOpen:
			if in.Ev == model.EvFailed && !mut("open-fail-wedges") {
				ept.Session = model.SNone
				if !mut("open-fail-loops") {
					s.openFailed(e.Thread)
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
			s.endSession(e.Part)
			if s.perSession(e.Part) && !mut("open-on-released-proc") {
				// A per-session process (Claude Code) is exiting on stdin EOF; mark it
				// draining so nothing opens on it before IProcExited arrives.
				if p := s.proc(e.Slot); p.State != model.PDown {
					p.StopGen = p.Gen
				}
			}
		}
	case model.EvRequest:
		if n := int(in.Request) + 1 - len(s.Requests); n > 0 {
			s.Requests = append(s.Requests, make([]model.Request, n)...)
		}
		*s.request(in.Request) = model.Request{Exists: true, Thread: pt.Thread, Part: in.Part, Turn: in.Turn, Kind: in.ReqKind}
		s.Asking = append(s.Asking, in.Request)
	case model.EvConfig:
		pt.Applied = in.Text
		if !pt.Configuring || mut("agent-config-overrides") {
			pt.Config, pt.Configuring = in.Text, false
		}
	case model.EvRequestClosed:
		s.closeRequest(in.Request)
	case model.EvProbed:
		if e, ok := s.takeInflight(in.Effect, model.EProbe); ok {
			s.checked(e.Part, e.Delivery, in.Probe, in.Finished)
		}
	}
}

// itemEvent applies an item's upsert or text append. No rule reads items, so it runs none: a
// streamed delta costs its append. A frozen thread takes neither: its rebuild imports them.
func (s *State) itemEvent(in model.Input) {
	t := s.Parts[in.Part].Thread
	if s.Threads[t].Hold == model.HoldFrozen {
		return
	}
	s.noteChanged(t)
	if in.Ev == model.EvItem {
		s.upsert(in.Part, in.Item, in.Turn, in.ItemKind, in.Status, in.Text)
		return
	}
	if int(in.Item) >= len(s.Items) || !s.Items[in.Item].Exists || s.Items[in.Item].Part != in.Part {
		return // the adapter upserts an item before it appends to it
	}
	it := s.item(in.Item)
	it.Segs = append(it.Segs, in.Text)
	it.Len += len(in.Text)
}

// upsert creates item i of p's turn, or replaces its status and fields.
func (s *State) upsert(p model.ParticipantID, i model.ItemID, turn model.TurnID, kind model.ItemKind, st model.ItemStatus, fields string) {
	if n := int(i) + 1 - len(s.Items); n > 0 {
		s.Items = append(s.Items, make([]model.Item, n)...)
	}
	it := s.item(i)
	if !it.Exists {
		*it = model.Item{Exists: true, Thread: s.Parts[p].Thread, Part: p, Turn: turn, Kind: kind}
	}
	it.Status, it.Fields = st, fields
}

// endSession ends what lives in p's session with it: its background tasks, and the requests
// its agent asked.
func (s *State) endSession(p model.ParticipantID) {
	for _, r := range s.Asking {
		if s.Requests[r].Part == p {
			s.closeRequest(r)
		}
	}
	s.part(p).Tasks = 0
	for i, it := range s.Items {
		if it.Part == p && it.Kind == model.ItemTask && it.Status == model.ItemRunning {
			s.item(model.ItemID(i)).Status = model.ItemFailed
		}
	}
}

func (s *State) closeRequest(r model.RequestID) {
	if int(r) >= len(s.Requests) || s.Requests[r].State == model.ReqClosed {
		return
	}
	s.request(r).State = model.ReqClosed
	s.Asking = slices.DeleteFunc(slices.Clone(s.Asking), func(x model.RequestID) bool { return x == r })
}

// applied records that p's session has settings cfg.
func (s *State) applied(p model.ParticipantID, cfg string) {
	pt := s.part(p)
	pt.Applied = cfg
	if cfg == pt.Config {
		pt.Configuring = false
	}
}

// openFailed: opening t's session failed, or its process ended first. Starting it again might
// end the same way, so its person decides: by a message, or by retrying the operation.
func (s *State) openFailed(t model.ThreadID) {
	if o := s.Threads[t].Op; o != 0 {
		s.op(o).State = model.OpFailed
		return
	}
	s.hold(t, model.HoldOpenFailed)
}
