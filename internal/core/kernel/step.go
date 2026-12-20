package kernel

import (
	"slices"
	"strings"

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
	s.dirty.reset(all)
	s.begin()
	if in.At > s.Now {
		s.Now = in.At
		if s.idx != nil && s.idx.wake > 0 && s.idx.wake <= s.Now {
			s.idx.wakeValid = false
		}
	}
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
			p.State, p.Caps = model.PUp, in.Caps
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
		for t := range s.Threads {
			if s.Threads[t].Open {
				s.thread(model.ThreadID(t)).Open = false
				s.touch(model.ThreadID(t))
			}
		}
	case model.ITick:
		if in.At == 0 {
			s.Now++
		}
		for _, p := range s.liveParts() {
			if s.Parts[p].Refused {
				s.part(p).Refused = false
				s.touch(s.Parts[p].Thread)
			}
			// The idle release reads the clock; it releases only a live session.
			if t := s.Parts[p].Thread; s.IdleAfter > 0 && s.Now-s.Threads[t].LastActive >= s.IdleAfter && !s.dirty.all {
				s.dirty.thread(int(t))
			}
		}
	case model.IPressure:
		s.pressure(&b)
	case model.IView:
		if in.Thread >= 0 && int(in.Thread) < len(s.Threads) {
			th := s.thread(in.Thread)
			th.Open, th.LastActive = in.Open, s.Now
			s.touch(in.Thread)
		}
	}
	s.reconcile(&b)
	isItemEv := in.Kind == model.IEvent && (in.Ev == model.EvItem || in.Ev == model.EvAppend)
	if !isItemEv && s.idx != nil {
		s.idx.live = slices.DeleteFunc(s.idx.live, s.dormant)
		s.idx.wakeValid = false
	}
	s.changes(&b)
	b.Wake = s.cachedWake()
	changed := s.dirty.changed
	s.undo.on = false
	return b, changed
}

func (s *State) cachedWake() int64 {
	if s.IdleAfter <= 0 {
		return 0
	}
	x := s.index()
	if !x.wakeValid {
		x.wake = s.nextWake()
		x.wakeValid = true
	}
	return x.wake
}

// nextWake returns the earliest Now at which a rule may fire on time alone (an idle release),
// or 0 if no live session waits on the clock.
func (s *State) nextWake() int64 {
	if s.IdleAfter <= 0 {
		return 0
	}
	var wake int64
	for _, p := range s.index().live {
		pt := s.Parts[p]
		th := s.Threads[pt.Thread]
		if !th.Exists || th.Open || th.Hold == model.HoldFrozen || pt.Session != model.SLive {
			continue
		}
		// Include Refused sessions: their refusal clears on the next tick and their idle
		// timer then runs from LastActive.
		if !s.idle(p) && !pt.Refused {
			continue
		}
		due := th.LastActive + s.IdleAfter
		if pt.Refused && due <= s.Now {
			due = s.Now + 1
		}
		if wake == 0 || due < wake {
			wake = due
		}
	}
	return wake
}

// stop applies a person's Stop to one thread: its queue waits, and the messages queued in it
// as instructions (a person's, a brief, a Continue) are held until the person sends them
// now, as the Codex TUI puts queued messages back in its composer after an interrupt
// (`codex-rs/tui/src/app/tests.rs`). Replies
// stay queued: they go with the person's next message. Force stop also ends the processes
// the thread runs on, at once.
func (s *State) stop(t model.ThreadID, force bool) {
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
		if mut("stop-edge-triggered") && pt.Running != 0 {
			s.turn(pt.Running).Stopping = true // only the turn running at the press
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
	if _, ok := s.index().spawns[in.Key]; ok && !mut("spawn-no-key") {
		return // a retried call: the child exists; the tool result names it
	}
	if s.Threads[caller].Hold >= model.HoldStopped {
		return // a stopped agent starts no new work
	}
	if s.MaxDepth > 0 && s.depth(caller)+1 > s.MaxDepth && !mut("depth-ignored") {
		return // the tree's ceiling: the call fails with ceiling_exceeded
	}
	if s.spawn(in.Part, in.Thread, in.Instance, model.DBrief, s.turnHops(caller)+1) {
		s.Spawns = append(s.Spawns, model.Spawn{Key: in.Key, Child: in.Thread})
		s.index().spawns[in.Key] = in.Thread
	}
}

// spawn starts thread child, with an agent of inst, on a brief of kind from by's thread; by
// gets the child's answer once it settles.
func (s *State) spawn(by model.ParticipantID, child model.ThreadID, inst model.InstanceID, kind model.DKind, hops int) bool {
	if !s.unused(child) || !s.instanceOK(inst) {
		return false
	}
	caller := s.Parts[by].Thread
	to := s.addThread(child, "", s.Threads[caller].Project, inst, nil)
	par := s.thread(caller)
	par.Children = append(par.Children, child)
	brief := s.newDelivery(0, model.Delivery{Thread: child, To: to, State: model.DQueued, Kind: kind, Hops: hops})
	c := s.thread(child)
	c.Parent, c.By, c.Owes = caller, by, true
	c.Queue = append(c.Queue, brief)
	s.touch(child)
	return true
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
	pt.Refused = false
	s.touch(pt.Thread)
	if s.Threads[pt.Thread].Hold == model.HoldFrozen {
		s.frozenEvent(in)
		return
	}
	switch in.Ev {
	case model.EvOpened:
		if e, ok := s.takeInflight(in.Effect, model.EOpen); ok {
			s.part(e.Part).Session = model.SLive
			s.answered(e.Part, e.Settings, in.Settings)
			if e.Origin.Kind != model.OriginNew {
				// The forked session has every copied turn through Origin.At (not turns
				// another participant added to Log before this session opened).
				s.thread(e.Thread).Origin.Via = model.ViaNative
				if !mut("native-fork-unseen") {
					seen := len(s.Threads[e.Thread].Log)
					if e.Origin.Kind == model.OriginFork {
						if i := slices.Index(s.Threads[e.Thread].Log, e.Origin.At); i >= 0 {
							seen = i + 1
						}
					}
					s.part(e.Part).Seen, s.part(e.Part).Lost = seen, false
				}
			}
		}
	case model.EvAccepted:
		if e, ok := s.takeInflight(in.Effect, model.EPrompt); ok {
			d := s.delivery(e.Delivery)
			d.State, d.Turn = model.DAccepted, in.Turn
			s.part(e.Part).Seen, s.part(e.Part).Lost = d.Hi, false
			s.popHead(e.Thread, e.Delivery)
			if !e.Steer && !mut("accept-without-turn") {
				s.startTurn(e.Part, in.Turn)
				s.turn(in.Turn).ByAgent = d.Kind == model.DBrief || d.Kind == model.DReply
				s.thread(e.Thread).Hops = d.Hops
			}
		}
	case model.EvRejected:
		if e, ok := s.takeInflight(in.Effect, model.EPrompt); ok {
			d := s.delivery(e.Delivery)
			th := s.Threads[e.Thread]
			switch {
			case th.Deleted:
				d.State, d.Held = model.DCanceled, model.HeldNo
				s.popHead(e.Thread, e.Delivery)
			case th.Hold == model.HoldStopped && d.Kind != model.DReply:
				// A steer sent before Stop whose turn ended: hold it like any other
				// pre-Stop instruction so it never leaks or overtakes the next message.
				d.State, d.Held = model.DHeld, model.HeldStopped
				s.popHead(e.Thread, e.Delivery)
			default:
				// Back to the head of the queue: a steer whose turn had ended starts the next
				// one. A stale session is reopened first, which imports what ran outside.
				d.State = model.DQueued
				if in.Stale && !mut("stale-keeps-session") {
					s.part(e.Part).Stale = true
				}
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
		if in.Item < 0 {
			return
		}
		s.upsert(in.Part, in.Item, in.Turn, model.ItemTask, model.ItemRunning, "")
	case model.EvTaskEnded:
		// Its session's end may have failed it already.
		if in.Item >= 0 && int(in.Item) < len(s.Items) {
			if it := s.Items[in.Item]; it.Exists && it.Part == in.Part && it.Kind == model.ItemTask && it.Status == model.ItemRunning {
				s.setTaskRunning(in.Part, in.Item, false)
				w := s.item(in.Item)
				w.Status, w.Segs = model.ItemDone, nil
			}
		}
		s.thread(pt.Thread).LastActive = s.Now
	case model.EvDone, model.EvFailed:
		e, ok := s.takeInflight(in.Effect, anyEffect)
		if !ok || e.Part == model.NoPart {
			return
		}
		ept := s.part(e.Part)
		switch e.Kind {
		case model.EConfigure:
			// Done or refused, the agent reports what its session now has. A change the
			// person made since goes out next.
			s.answered(e.Part, e.Settings, in.Settings)
			if in.Ev == model.EvFailed && mut("refusal-drops-newer") {
				ept.Pending = nil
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
				switch {
				case e.Origin.Kind == model.OriginFork && !mut("failed-fork-holds"):
					// The provider can't fork the source session: it deleted it (Claude
					// after 30 days), or keeps it where this agent can't see it. A new
					// session is opened, and the copied turns go with the first message.
					s.thread(e.Thread).Origin.Via = model.ViaHistory
				case !mut("open-fail-loops"):
					s.openFailed(e.Thread)
				}
			}
		case model.ETitle:
			if e.Text == s.Threads[e.Thread].Title {
				ept.PendingTitle = false
			}
		case model.ERelease:
			if in.Ev == model.EvFailed {
				// The provider kept the session: it had work after all, which the adapter may
				// never report. It stays live, and counts as active, so the idle clock starts
				// again rather than retrying at once.
				ept.Session, ept.Refused = model.SLive, true
				s.thread(ept.Thread).LastActive = s.Now
				break
			}
			// The session is gone; adapters report its turn's end first.
			if ept.Running != 0 {
				s.endTurn(e.Part)
			}
			s.lose(e.Part)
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
		if in.Request < 0 {
			return
		}
		grow(&s.Requests, int(in.Request))
		*s.request(in.Request) = model.Request{Exists: true, Thread: pt.Thread, Part: in.Part, Turn: in.Turn, Kind: in.ReqKind}
		if !slices.Contains(s.Asking, in.Request) {
			s.Asking = append(s.Asking, in.Request)
		}
	case model.EvTitle:
		if !pt.PendingTitle {
			s.thread(pt.Thread).Title = in.Text
		}
	case model.EvConfig:
		// The person's pending change to the same setting reaches the agent after this one,
		// so it still wins.
		pt.Settings = merge(pt.Settings, in.Settings)
		if mut("agent-config-overrides") {
			pt.Pending = slices.DeleteFunc(slices.Clone(pt.Pending), func(q model.Setting) bool {
				return slices.ContainsFunc(in.Settings, func(r model.Setting) bool { return r.ID == q.ID })
			})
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
	if in.Item < 0 || int(in.Item) >= len(s.Items) || !s.Items[in.Item].Exists || s.Items[in.Item].Part != in.Part {
		return // the adapter upserts an item before it appends to it
	}
	it := s.item(in.Item)
	if len(in.Text) > 0 {
		if len(it.Segs) == 0 && it.Kind != model.ItemTask {
			if tu := s.findTurn(it.Turn); tu != nil && tu.Running {
				x := s.index()
				x.turnItems[it.Turn] = insert(x.turnItems[it.Turn], in.Item)
			}
		}
		it.Segs = append(it.Segs, in.Text)
		it.Len += len(in.Text)
	} else if in.TextLen > 0 {
		it.Len += in.TextLen
	}
}

// upsert creates item i of p's turn, or replaces its status and fields.
func (s *State) upsert(p model.ParticipantID, i model.ItemID, turn model.TurnID, kind model.ItemKind, st model.ItemStatus, fields string) {
	if i < 0 {
		return
	}
	grow(&s.Items, int(i))
	it := s.item(i)
	wasRunningTask := it.Exists && it.Kind == model.ItemTask && it.Status == model.ItemRunning
	if !it.Exists {
		*it = model.Item{Exists: true, Thread: s.Parts[p].Thread, Part: p, Turn: turn, Kind: kind}
	}
	it.Status, it.Fields = st, fields
	isRunningTask := it.Kind == model.ItemTask && it.Status == model.ItemRunning
	if wasRunningTask != isRunningTask {
		s.setTaskRunning(it.Part, i, isRunningTask)
		if !isRunningTask {
			it.Segs = nil
		}
	}
}

func (s *State) setTaskRunning(p model.ParticipantID, i model.ItemID, running bool) {
	pt := s.part(p)
	x := s.index()
	if running {
		pt.Tasks++
		x.tasks[p] = insert(x.tasks[p], i)
		return
	}
	pt.Tasks--
	x.tasks[p] = slices.DeleteFunc(x.tasks[p], func(id model.ItemID) bool { return id == i })
	if len(x.tasks[p]) == 0 {
		delete(x.tasks, p)
	}
}

// endSession ends what lives in p's session with it: its background tasks, and the requests
// its agent asked.
func (s *State) endSession(p model.ParticipantID) {
	for _, r := range s.Asking {
		if s.Requests[r].Part == p {
			s.closeRequest(r)
		}
	}
	pt := s.part(p)
	pt.Refused = false // a refusal speaks for the session that ended
	if pt.Tasks == 0 {
		return
	}
	pt.Tasks = 0
	x := s.index()
	for _, i := range x.tasks[p] {
		if it := s.Items[i]; it.Kind == model.ItemTask && it.Status == model.ItemRunning {
			w := s.item(i)
			w.Status, w.Segs = model.ItemFailed, nil
		}
	}
	delete(x.tasks, p)
}

func (s *State) closeRequest(r model.RequestID) {
	if int(r) >= len(s.Requests) || s.Requests[r].State == model.ReqClosed {
		return
	}
	s.request(r).State = model.ReqClosed
	s.Asking = slices.DeleteFunc(slices.Clone(s.Asking), func(x model.RequestID) bool { return x == r })
}

// answered records the agent's answer to the settings sent: its session now has has, and the
// person's changes that went out are answered, taken or refused.
func (s *State) answered(p model.ParticipantID, sent, has []model.Setting) {
	pt := s.part(p)
	if mut("configure-replaces-all") {
		pt.Settings = has
	} else {
		pt.Settings = merge(pt.Settings, has)
	}
	pt.Pending = slices.DeleteFunc(slices.Clone(pt.Pending), func(q model.Setting) bool { return slices.Contains(sent, q) })
}

// merge returns base with changes set, in a new slice: rows' slices are never written in place.
func merge(base, changes []model.Setting) []model.Setting {
	out := slices.Clone(base)
	for _, c := range changes {
		i, found := slices.BinarySearchFunc(out, c.ID, func(s model.Setting, id string) int { return strings.Compare(s.ID, id) })
		if found {
			out[i] = c
		} else {
			out = slices.Insert(out, i, c)
		}
	}
	return out
}

// openFailed: opening t's session failed, or its process ended first. Starting it again might
// end the same way, so its person decides, by a message.
func (s *State) openFailed(t model.ThreadID) {
	th := s.Threads[t]
	if o := th.Origin; !th.Deleted && o.Kind == model.OriginImport && o.Via == model.ViaPending && !mut("failed-import-stays") {
		// An import that fails leaves nothing, as in Codex and Claude: the thread goes, and
		// its hold tells its person why, not the Stop that deleting it makes.
		s.delete(t)
		s.thread(t).Hold = model.HoldOpenFailed
		return
	}
	s.hold(t, model.HoldOpenFailed)
}
