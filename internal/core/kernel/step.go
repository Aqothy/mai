package kernel

import (
	"slices"
	"strings"

	"github.com/Aqothy/maiD/internal/core/model"
)

// MaxRounds bounds the rule fixpoint. Every rule either moves an entity forward along a
// finite graph or issues an effect the entity doesn't already have in flight, so the
// fixpoint is reached in a few rounds, and one more for each level of a tree whose threads
// answer one after another; exceeding the bound is a kernel bug.
const MaxRounds = 16

// Step applies one input, then runs the rules of what it touched to their fixpoint, and
// returns what must happen once the changes are durable.
func (s *State) Step(in model.Input) model.Batch {
	b, _ := s.step(in, false, nil)
	return b
}

// StepAll is Step reconciling every thread and slot: the reference its dirty set is
// checked against.
func (s *State) StepAll(in model.Input) model.Batch {
	b, _ := s.step(in, true, nil)
	return b
}

// step freezes the threads given (Contained) before it applies in. It also returns the
// threads it changed.
func (s *State) step(in model.Input, all bool, freeze []model.ThreadID) (model.Batch, []int) {
	var b model.Batch
	s.dirty.reset(all)
	s.begin()
	if in.At > s.Now {
		s.Now = in.At
	}
	for _, t := range freeze {
		s.freeze(t)
	}
	switch in.Kind {
	case model.ICommand:
		s.command(in, &b, len(freeze) > 0)
	case model.IAgent:
		s.agent(in)
	case model.IEvent:
		s.event(in)
	case model.IProcStarted:
		// The supervisor reports a process's start before its end, and the next one starts after it.
		p := s.proc(in.Slot)
		p.State, p.Caps = model.PUp, in.Caps
		for _, q := range p.Parts {
			s.lose(q) // an update can take away what let it reopen its sessions
		}
		s.dropInflight(func(e model.Effect) bool { return e.Kind == model.EStart && e.Slot == in.Slot })
		s.touchProc(in.Slot)
	case model.IProcExited:
		s.procLost(in.Slot, false)
	case model.IRecovered:
		// Every process that was running died with the last run: the same path as a process
		// exit, except that it says nothing about the provider.
		for slot := range s.Procs {
			if s.Procs[slot].State != model.PDown {
				s.procLost(slot, true)
			}
		}
		for t := range s.Threads {
			if s.Threads[t].Open {
				s.thread(model.ThreadID(t)).Open = false
			}
		}
	case model.ITick:
		for _, p := range slices.Clone(s.live()) {
			if s.Parts[p].Refused {
				s.part(p).Refused = false
				s.touch(s.Parts[p].Thread)
			}
			if th := s.Threads[s.Parts[p].Thread]; !th.Open && s.Now-th.LastActive >= s.IdleAfter && s.releasable(p) {
				s.release(&b, p, model.WhyIdle)
			}
		}
	case model.IPressure:
		s.pressure(&b)
	case model.IView:
		if inRange(s.Threads, in.Thread) && s.Threads[in.Thread].Exists {
			th := s.thread(in.Thread)
			th.Open, th.LastActive = in.Open, s.Now
			s.touch(in.Thread)
		}
	}
	s.reconcile(&b)
	if !content(in) && s.idx != nil {
		s.idx.live = slices.DeleteFunc(s.idx.live, s.dormant)
		s.idx.wakeValid = false
	}
	s.changes(&b)
	b.Wake = s.cachedWake()
	changed := s.dirty.changed
	return b, changed
}

// content reports whether in only streams what a turn says, which no rule reads: a delta then
// costs its append. A background task's item is read, so it isn't.
func content(in model.Input) bool {
	return in.Kind == model.IEvent && (in.Ev == model.EvAppend || in.Ev == model.EvItem && in.ItemKind != model.ItemTask)
}

func (s *State) cachedWake() int64 {
	x := s.index()
	if !x.wakeValid {
		x.wake = s.nextWake()
		x.wakeValid = true
	}
	return x.wake
}

// nextWake returns the earliest Now at which a rule may fire on time alone (an idle release),
// which may have passed, or 0 if no live session waits on the clock.
func (s *State) nextWake() int64 {
	var wake int64
	for _, p := range s.index().live {
		pt := s.Parts[p]
		th := s.Threads[pt.Thread]
		// A refusal clears on the next tick, whatever then releases the session; an idle one goes
		// if no client shows it.
		if th.Hold == model.HoldFrozen && !th.Deleted || !pt.Refused && (th.Open || !s.idle(p)) {
			continue
		}
		due := th.LastActive + s.IdleAfter
		if wake == 0 || due < wake {
			wake = due
		}
	}
	return wake
}

// stop applies a person's Stop to one thread: its work is ended, its queue waits, and the
// messages queued in it as instructions (a person's, a brief, a Continue) are held until the
// person sends them now, as the Codex TUI puts queued messages back in its composer after an
// interrupt (`codex-rs/tui/src/app/tests.rs`). Replies stay queued: they go with the person's
// next message. Force stop also ends the processes the thread runs on, at once.
func (s *State) stop(t model.ThreadID, force bool) {
	th := s.thread(t)
	if force {
		for _, p := range th.Parts {
			// A shared process t has nothing on runs other threads' work, or starts for it.
			slot := s.slot(p)
			pr := s.Procs[slot]
			starting := pr.State == model.PStarting && (s.wants(p) || !slices.ContainsFunc(pr.Parts, s.wants))
			if s.Parts[p].Session != model.SNone || s.busy(p) || starting {
				s.kill(slot)
			}
		}
	}
	if !th.Deleted { // a failed import's hold says why it is gone
		s.hold(t, model.HoldStopped)
	}
	s.stopWork(t)
	s.touch(t)
	kept := th.Queue[:0:0]
	for _, id := range th.Queue {
		d := s.delivery(id)
		if d.State != model.DQueued || d.Kind == model.DReply {
			kept = append(kept, id)
			continue
		}
		d.State, d.Held = model.DHeld, model.HeldStopped
	}
	th.Queue = kept
}

// stopWork records a Stop on what it ends: each turn running in t, and the one a message on
// its way in will start. It stays on them, so a message the person sends next can't lift it,
// and their end is no cut to continue.
func (s *State) stopWork(t model.ThreadID) {
	for _, p := range s.Threads[t].Parts {
		if r := s.Parts[p].Running; r != 0 {
			s.turn(r).Stopping = true
		}
	}
	if h := s.head(t); s.Deliveries[h].State == model.DDispatching {
		s.delivery(h).Stopping = true
	}
	s.settleOnly(t)
}

// kill ends the process running on slot now, if any, and no later one.
func (s *State) kill(slot int) {
	p := s.proc(slot)
	p.KillGen = p.Gen
}

// agent applies a command from an agent principal. Its credential lives and dies with
// the caller's session, so it is fenced by the caller's process generation like an event.
func (s *State) agent(in model.Input) {
	p := s.Procs[in.Slot]
	if in.Gen != p.Gen || p.State != model.PUp {
		return
	}
	caller := s.Parts[in.Part].Thread
	s.touch(caller)
	if _, ok := s.index().spawns[in.Key]; ok {
		return // a retried call: the child exists; the tool result names it
	}
	if s.stopped(caller) || p.KillGen == p.Gen || s.stopping(in.Part) {
		return // a stopped agent starts no new work
	}
	if s.MaxDepth > 0 && s.depth(caller)+1 > s.MaxDepth || s.MaxRunning > 0 && s.working(s.root(caller)) >= s.MaxRunning {
		return // the tree's ceiling: the call fails with ceiling_exceeded
	}
	if s.spawn(in.Part, in.Thread, in.Instance, model.DBrief) {
		s.Spawns = append(s.Spawns, model.Spawn{Key: in.Key, Child: in.Thread})
		s.index().spawns[in.Key] = in.Thread
	}
}

// working counts the agents in root's tree that still owe their caller an answer.
func (s *State) working(root model.ThreadID) int {
	n := 0
	for _, t := range s.subtree(root) {
		if s.Threads[t].Owes {
			n++
		}
	}
	return n
}

// stopping reports whether a Stop applies to p's turn, running or about to start, whatever its
// person has sent since.
func (s *State) stopping(p model.ParticipantID) bool {
	if r := s.Parts[p].Running; r != 0 {
		return s.findTurn(r).Stopping
	}
	h := s.Deliveries[s.head(s.Parts[p].Thread)]
	return h.State == model.DDispatching && h.To == p && h.Stopping
}

// spawn starts thread child, with an agent of inst, on a brief of kind from by's thread; by
// gets the child's answer once it settles.
func (s *State) spawn(by model.ParticipantID, child model.ThreadID, inst model.InstanceID, kind model.DKind) bool {
	if !s.unused(child) || !s.instanceOK(inst) {
		return false
	}
	caller := s.Parts[by].Thread
	to := s.addThread(child, "", s.Threads[caller].Project, inst, nil)
	par := s.thread(caller)
	par.Children = append(par.Children, child)
	brief := s.newDelivery(0, model.Delivery{Thread: child, To: to, State: model.DQueued, Kind: kind})
	c := s.thread(child)
	c.Parent, c.By, c.Owes = caller, by, true
	c.Queue = append(c.Queue, brief)
	return true
}

func (s *State) event(in model.Input) {
	p := s.Procs[in.Slot]
	if in.Gen != p.Gen || p.State != model.PUp {
		return // fenced: an older process, or one the kernel already counts as gone
	}
	if content(in) {
		s.stream(in)
		return
	}
	pt := s.part(in.Part)
	pt.Refused = false
	s.touch(pt.Thread)
	th := s.thread(pt.Thread)
	var e model.Effect // the one in answers
	if in.Effect != 0 {
		e = s.takeInflight(in.Effect)
	}
	switch in.Ev {
	case model.EvOpened:
		pt.Session = model.SLive
		s.answered(in.Part, e.Settings, in.Settings)
		if e.Origin.Kind != model.OriginNew {
			// The session has every copied turn through Origin.At, and none another participant
			// added since.
			th.Origin.Via = model.ViaNative
			pt.Seen, pt.Lost = 1+slices.Index(th.Log, e.Origin.At), 0
		}
	case model.EvAccepted:
		d := s.delivery(e.Delivery)
		d.Turn = in.Turn
		pt.Seen, pt.Lost = d.Hi, 0
		s.settle(pt.Thread, model.DAccepted, model.HeldNo)
		if !e.Steer {
			s.startTurn(in.Part, in.Turn, d.Stopping)
		}
		s.turn(in.Turn).Seen = pt.Seen
	case model.EvRejected:
		d := s.delivery(e.Delivery)
		if in.Stale {
			pt.Stale = true // reopened before anything is sent, which imports what ran outside
		}
		switch {
		case d.Stopping && d.Kind != model.DReply:
			// The person's Stop holds it, like any message queued before it.
			s.settle(pt.Thread, model.DHeld, model.HeldStopped)
		case d.Replaced:
			d.State = model.DQueued
			s.cancel(pt.Thread, e.Delivery)
		case in.Stale:
			d.State = model.DQueued
		case e.Steer, pt.Running != 0:
			// The turn ended first, or takes no message (Codex's review and compact turns): it
			// starts the next turn.
			d.State, d.Steer = model.DQueued, false
		default:
			// The agent refused it (Codex's input_too_large): sent again, it would again.
			s.settle(pt.Thread, model.DHeld, model.HeldNotArrived)
			if !d.Stopping { // the person has acted since
				s.hold(pt.Thread, model.HoldCut)
			}
		}
	case model.EvTurnStarted:
		// What starts by itself on a process being killed ends with it.
		s.startTurn(in.Part, in.Turn, p.KillGen == p.Gen)
	case model.EvTurnEnded:
		s.endTurn(in.Part)
		th.LastActive = s.Now    // a turn cut short isn't activity: its age decides whether maiD continues it
		pt.AutoContinued = false // the provider ended a turn: the work went on
	case model.EvDone, model.EvFailed:
		s.outcome(e, in)
	case model.EvRequest:
		grow(&s.Requests, int(in.Request))
		*s.request(in.Request) = model.Request{Exists: true, Thread: pt.Thread, Part: in.Part, Turn: in.Turn, Kind: in.ReqKind}
		s.Asking = append(s.Asking, in.Request)
	case model.EvTitle:
		if in.Text != pt.SessionTitle && !pt.PendingTitle && !pt.Removed {
			th.Title = in.Text
		}
		pt.SessionTitle = in.Text
	case model.EvConfig:
		// The person's pending change to the same setting reaches the agent after this one,
		// so it still wins.
		pt.Settings = merge(pt.Settings, in.Settings)
	case model.EvRequestClosed:
		s.closeRequest(in.Request)
	case model.EvProbed:
		s.checked(in.Part, in.Probe, in.Finished)
	case model.EvItem: // a background task's
		s.upsert(in)
		th.LastActive = s.Now
	}
}

// outcome takes the provider's answer to e, which carries no more than whether it was done.
func (s *State) outcome(e model.Effect, in model.Input) {
	pt, failed := s.part(e.Part), in.Ev == model.EvFailed
	switch e.Kind {
	case model.EConfigure:
		// Done or refused, the agent reports what its session now has. A change the
		// person made since goes out next.
		s.answered(e.Part, e.Settings, in.Settings)
	case model.ERespond:
		s.closeRequest(e.Request) // refused, it was gone already
	case model.EProbe:
		s.checked(e.Part, model.ProbeUnknown, false)
	case model.EOpen:
		pt.Session, pt.Stale = model.SNone, false
		if e.Origin.Kind == model.OriginFork {
			// The provider can't fork the source session: it deleted it (Claude after 30 days),
			// or keeps it where this agent can't see it. A new session is opened, and the
			// copied turns go with the first message.
			s.thread(e.Thread).Origin.Via = model.ViaHistory
		} else {
			s.openFailed(e.Part)
		}
	case model.ETitle:
		if !failed {
			pt.SessionTitle = e.Text
		}
		if e.Text == s.Threads[e.Thread].Title {
			pt.PendingTitle = false
		}
	case model.ERelease:
		if failed {
			// The provider kept the session: it had work after all, which the adapter may
			// never report. It stays live, and counts as active, so the idle clock starts
			// again rather than retrying at once.
			pt.Session, pt.Refused = model.SLive, true
			s.thread(e.Thread).LastActive = s.Now
			return
		}
		s.lose(e.Part)
		pt.Session, pt.Stale = model.SNone, false
		s.endSession(e.Part)
		if s.perSession(e.Part) {
			// A process of its own (Claude Code) is exiting on stdin EOF: nothing opens on it.
			p := s.proc(e.Slot)
			p.StopGen = p.Gen
		}
	}
}

// stream applies an item's upsert or text append. A frozen thread takes neither: its rebuild
// imports them.
func (s *State) stream(in model.Input) {
	t := s.Parts[in.Part].Thread
	if s.Threads[t].Hold == model.HoldFrozen {
		return
	}
	s.noteChanged(t)
	if in.Ev == model.EvItem {
		s.upsert(in)
		return
	}
	if s.Items[in.Item] == nil {
		return // it began while its thread was frozen
	}
	it := s.item(in.Item)
	it.Len += len(in.Text) + in.TextLen
	if in.Text != "" {
		it.Segs = append(it.Segs, in.Text)
	}
}

// upsert creates in's item, or replaces its status and fields.
func (s *State) upsert(in model.Input) {
	it := s.item(in.Item)
	was := runningTask(it)
	if !it.Exists {
		*it = model.Item{Exists: true, Thread: s.Parts[in.Part].Thread, Part: in.Part, Turn: in.Turn, Kind: in.ItemKind}
		x := s.index()
		x.items[in.Part] = insert(x.items[in.Part], in.Item)
	}
	it.Status, it.Fields = in.Status, in.Text
	switch is := runningTask(it); {
	case is && !was:
		s.part(it.Part).Tasks++
	case was && !is:
		s.part(it.Part).Tasks--
	}
}

func runningTask(it *model.Item) bool {
	return it.Kind == model.ItemTask && it.Status == model.ItemRunning
}

// endSession ends what lives in p's session with it: what its items still run, and the
// requests its agent asked.
func (s *State) endSession(p model.ParticipantID) {
	for _, r := range s.Asking {
		if s.Requests[r].Part == p {
			s.closeRequest(r)
		}
	}
	pt := s.part(p)
	pt.Refused = false // a refusal speaks for the session that ended
	pt.Tasks = 0
	for _, i := range s.index().items[p] {
		if s.Items[i].Status == model.ItemRunning {
			s.item(i).Status = model.ItemFailed
		}
	}
}

func (s *State) closeRequest(r model.RequestID) {
	s.request(r).State = model.ReqClosed
	s.Asking = slices.DeleteFunc(slices.Clone(s.Asking), func(x model.RequestID) bool { return x == r })
}

// answered records the agent's answer to the settings sent: its session now has has, and the
// person's changes that went out are answered, taken or refused.
func (s *State) answered(p model.ParticipantID, sent, has []model.Setting) {
	pt := s.part(p)
	pt.Settings = merge(pt.Settings, has)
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

// openFailed: opening p's session failed, or its process ended first. Starting it again might
// end the same way, so its person decides, by a message.
func (s *State) openFailed(p model.ParticipantID) {
	t := s.Parts[p].Thread
	if s.Parts[p].Removed || s.Threads[t].Hold == model.HoldFrozen {
		return // nobody waits for it, or its rebuild opens it again
	}
	if s.Threads[t].Origin.Kind == model.OriginImport && s.opening(p) {
		// An import that fails leaves nothing, as in Codex and Claude: the thread goes, and
		// its hold tells its person why, not the Stop that deleting it makes.
		s.delete(t)
		s.thread(t).Hold = model.HoldNone
	}
	s.hold(t, model.HoldOpenFailed)
}
