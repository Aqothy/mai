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
	return s.step(in, false, nil)
}

// StepAll is Step reconciling every thread and slot: the reference its dirty set is
// checked against.
func (s *State) StepAll(in model.Input) model.Batch {
	return s.step(in, true, nil)
}

// step cuts the threads given (Contained) before it applies in.
func (s *State) step(in model.Input, all bool, cut []model.ThreadID) model.Batch {
	var b model.Batch
	s.dirty.reset(all)
	s.begin()
	if in.At > s.Now {
		s.Now = in.At
	}
	for _, t := range cut {
		s.cut(t)
	}
	switch in.Kind {
	case model.ICommand:
		s.command(in, &b)
	case model.IAgent:
		s.agent(in)
	case model.IEvent:
		s.event(in)
	case model.IProcStarted:
		// The supervisor reports a process's start before its end, and the next one starts after it.
		p := s.proc(in.Slot)
		p.Caps = in.Caps
		if p.State == model.PStarting {
			p.State = model.PUp
		}
		s.dropInflight(func(e model.Effect) bool { return e.Kind == model.EStart && e.Slot == in.Slot })
		s.touchProc(in.Slot)
	case model.IProcExited:
		s.procLost(in.Slot, false, in.Text)
	case model.IRecovered:
		// Every process that was running died with the last run: the same path as a process
		// exit, except that it says nothing about the provider.
		for slot := range s.Procs {
			if s.Procs[slot].State != model.PDown {
				s.procLost(slot, true, "")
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
	return b
}

// content reports whether in only streams an item's text, which no rule reads: a delta then
// costs its append.
func content(in model.Input) bool {
	return in.Kind == model.IEvent && in.Ev == model.EvAppend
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
		if !pt.Refused && (th.Open || !s.idle(p)) {
			continue
		}
		due := th.LastActive + s.IdleAfter
		if wake == 0 || due < wake {
			wake = due
		}
	}
	return wake
}

// stop applies a person's Stop to one thread: its work is ended, and its queue waits for the
// person's next message, which goes first (place), as in t3code and Zed. Force stop also ends
// the processes the thread runs on, at once.
func (s *State) stop(t model.ThreadID, force bool) {
	if force {
		for _, p := range s.Threads[t].Parts {
			// A shared process t has nothing on runs other threads' work, or starts for it.
			slot := s.Parts[p].Slot
			pr := s.Procs[slot]
			starting := pr.State == model.PStarting && (s.wants(p) || !slices.ContainsFunc(pr.Parts, s.wants))
			if s.Parts[p].Session != model.SNone || starting {
				s.kill(slot)
			}
		}
	}
	s.hold(t, model.HoldStopped, "")
	s.stopWork(t)
	s.touch(t)
}

// stopWork records a Stop on what it ends: each turn running in t, and any that a message on
// its way in will start. It stays on them, so a message the person sends next can't lift it,
// and their end is no cut.
func (s *State) stopWork(t model.ThreadID) {
	for _, p := range s.Threads[t].Parts {
		if r := s.Parts[p].Running; r != 0 {
			s.turn(r).Stopping = true
		}
	}
	for _, d := range s.Threads[t].Queue {
		if s.Deliveries[d].State == model.DDispatching {
			s.delivery(d).Stopping = true
		}
	}
}

// kill ends the process running on slot now, if any, and no later one.
func (s *State) kill(slot int) {
	if p := s.proc(slot); p.State != model.PDown {
		p.State = model.PKilling
	}
}

// agent applies a command from an agent principal. Its credential lives and dies with
// the caller's session, so it is fenced by the caller's process generation like an event.
func (s *State) agent(in model.Input) {
	p := s.Procs[in.Slot]
	if in.Gen != p.Gen || p.State < model.PUp {
		return
	}
	caller := s.Parts[in.Part].Thread
	if _, ok := s.index().spawns[in.Key]; ok {
		return // a retried call: the child exists; the tool result names it
	}
	if s.stopped(caller) || p.State == model.PKilling || s.Parts[in.Part].Session == model.SCut || s.stopping(in.Part) {
		return // an agent that was stopped or cut starts no new work
	}
	if s.full(caller) {
		return // the call fails with ceiling_exceeded
	}
	if s.spawn(in.Part, in.Thread, in.Instance, model.DBrief) {
		s.Spawns = append(s.Spawns, model.Spawn{Key: in.Key, Child: in.Thread})
		s.index().spawns[in.Key] = in.Thread
	}
}

// full reports whether t's tree has a ceiling that keeps its agents from spawning another.
func (s *State) full(t model.ThreadID) bool {
	depth, working := 0, 0
	for ; s.Threads[t].Parent != model.NoThread; t = s.Threads[t].Parent {
		depth++
	}
	for _, u := range s.subtree(t) {
		if s.Threads[u].Owes {
			working++
		}
	}
	return s.MaxDepth > 0 && depth >= s.MaxDepth || s.MaxRunning > 0 && working >= s.MaxRunning
}

// stopping reports whether a Stop applies to p's turn, running or about to start, whatever its
// person has sent since.
func (s *State) stopping(p model.ParticipantID) bool {
	if r := s.Parts[p].Running; r != 0 {
		return s.findTurn(r).Stopping
	}
	return slices.ContainsFunc(s.Threads[s.Parts[p].Thread].Queue, func(id model.DeliveryID) bool {
		return s.Deliveries[id].To == p && s.Deliveries[id].Stopping
	})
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

// Takes reports whether the kernel takes event in. What it doesn't changes nothing.
func (s *State) Takes(in model.Input) bool {
	p := s.Procs[in.Slot]
	if in.Gen != p.Gen {
		return false // fenced: an older process
	}
	if in.Ev == model.EvFailed && p.State == model.PKilling {
		return false // the kill's doing, not the provider's word on the command, which the exit voids
	}
	// All that counts of a session that is cut or gone, as with its process, is what maiD still waits for.
	session := s.Parts[in.Part].Session
	return session != model.SCut && session != model.SNone || s.hasInflight(func(e model.Effect) bool { return e.ID == in.Effect })
}

func (s *State) event(in model.Input) {
	if !s.Takes(in) {
		return
	}
	p := s.Procs[in.Slot]
	if content(in) {
		s.append(in)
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
		switch {
		case in.New:
			s.lost(in.Part)
		case e.Origin.Kind != model.OriginNew:
			// The session has every copied turn through Origin.At, and none another participant
			// added since.
			th.Origin.Via = model.ViaNative
			pt.Seen, pt.Lost = 1+slices.Index(th.Log, e.Origin.At), 0
		}
		s.arrived(e, in.Has)
	case model.EvAccepted:
		d := s.delivery(e.Delivery)
		d.Turn = in.Turn
		pt.Seen, pt.Lost = d.Hi, 0
		s.settle(e.Delivery, model.DAccepted, model.HeldNo)
		// The agent decides which turn takes it: Claude Code runs a steer that comes after its turn
		// as a turn of its own, and folds a message into one it started itself meanwhile.
		if pt.Running != in.Turn {
			s.startTurn(in.Part, in.Turn, false)
		}
		tu := s.turn(in.Turn)
		tu.Seen = pt.Seen
		if d.Stopping {
			tu.Stopping = true
		}
	case model.EvRejected:
		d := s.delivery(e.Delivery)
		stopped := d.Stopping
		d.Stopping = false
		if in.Stale {
			pt.Stale = true // reopened before anything is sent, which imports what ran outside
		}
		switch {
		case in.Stale, e.Steer, pt.Running != 0:
			d.State = model.DQueued // it goes once the session is reopened, or as the next turn
			if e.Steer {
				s.turn(e.Turn).NoSteer = true
			}
		default:
			// The agent refused it (Codex's input_too_large): sent again, it would again.
			s.settle(e.Delivery, model.DHeld, model.HeldNotArrived)
			if !stopped { // the person has acted since
				s.hold(pt.Thread, model.HoldCut, "")
			}
		}
	case model.EvTurnStarted:
		// What starts by itself on a process being killed ends with it.
		s.startTurn(in.Part, in.Turn, p.State == model.PKilling)
	case model.EvTurnEnded:
		s.endTurn(in.Part, in.Failed)
		th.LastActive = s.Now
	case model.EvDone, model.EvFailed:
		s.outcome(e, in)
	case model.EvRequest:
		grow(&s.Requests, int(in.Request))
		*s.request(in.Request) = model.Request{Exists: true, Thread: pt.Thread, Part: in.Part, Turn: in.Turn, Kind: in.ReqKind, Ask: in.Text}
		s.Asking = append(s.Asking, in.Request)
	case model.EvTitle:
		if in.Text != pt.SessionTitle && !pt.PendingTitle {
			th.Title = in.Text
		}
		pt.SessionTitle = in.Text
	case model.EvConfig:
		// The person's pending change to the same setting reaches the agent after this one,
		// so it still wins.
		pt.Settings = merge(pt.Settings, in.Settings)
	case model.EvRequestClosed:
		s.closeRequest(in.Request)
	case model.EvItem:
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
	case model.EOpen:
		pt.Session, pt.Stale = model.SNone, false
		if e.Origin.Kind == model.OriginFork {
			// The provider can't fork the source session: it deleted it (Claude after 30 days),
			// or keeps it where this agent can't see it. A new session is opened, and the
			// copied turns go with the first message.
			s.thread(e.Thread).Origin.Via = model.ViaHistory
		} else {
			s.openFailed(e.Part, in.Text)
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
		pt.Session, pt.Stale = model.SNone, false
		s.endSession(e.Part)
		if s.perSession(e.Part) {
			// A process of its own (Claude Code) is exiting on stdin EOF: nothing opens on it.
			if p := s.proc(e.Slot); p.State == model.PUp {
				p.State = model.PStopping
			}
		}
	}
}

func (s *State) append(in model.Input) {
	s.noteChanged(s.Parts[in.Part].Thread)
	if s.Items[in.Item] == nil {
		return // it ended, and its row is the store's alone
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

// endSession ends what lives in p's session with it: what its items still run, the notices of what
// goes on in it, and the requests its agent asked.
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
		if s.Items[i].Status != model.ItemRunning {
			continue
		}
		it := s.item(i)
		it.Status = model.ItemFailed
		if it.Kind == model.ItemNotice {
			it.Status = model.ItemHidden
		}
	}
}

func (s *State) closeRequest(r model.RequestID) {
	rq := s.request(r)
	rq.State, rq.Ask = model.ReqClosed, "" // which can be long: a whole file to write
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
// end the same way, so if something waits for it, its person decides, by a message.
func (s *State) openFailed(p model.ParticipantID, why string) {
	t := s.Parts[p].Thread
	if !s.wants(p) {
		return
	}
	if s.Threads[t].Origin.Kind == model.OriginImport && s.opening(p) {
		// An import that fails leaves nothing, as in Codex and Claude: the thread goes, and
		// its hold tells its person why, not the Stop that deleting it makes.
		s.delete(t)
	}
	s.hold(t, model.HoldOpenFailed, why)
}

// hold has t's queue wait for its person, or no longer. Why is only for HoldOpenFailed.
func (s *State) hold(t model.ThreadID, h model.Hold, why string) {
	th := s.thread(t)
	th.Hold, th.Why = h, why
}
