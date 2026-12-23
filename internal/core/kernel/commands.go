package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// command applies a client's command once, whatever is retried. refuse answers a new one
// frozen: taking it failed, and froze what it touched.
func (s *State) command(in model.Input, b *model.Batch, refuse bool) {
	grow(&s.Clients, in.Client)
	c := s.client(in.Client)
	r := model.Reply{Client: in.Client, Seq: in.Seq}
	switch {
	case in.Seq <= c.LastSeq:
		r.Result, r.Rev, r.Replay = model.RAlreadyApplied, c.Rev, true
		if i, ok := slices.BinarySearchFunc(c.Results, in.Seq, func(r model.ClientResult, seq int) int { return r.Seq - seq }); ok {
			r.Result, r.Rev = c.Results[i].Result, c.Results[i].Rev
		}
	case in.Seq > c.LastSeq+1:
		r.Result = model.ROutOfOrder
	default:
		// Applying the command and recording its sequence commit together.
		c.LastSeq = in.Seq
		r.Result = model.RFrozen
		if !refuse {
			r.Result = s.apply(in, b)
		}
		c.Results = append(c.Results, model.ClientResult{Seq: in.Seq, Result: r.Result})
		if len(c.Results) > model.ClientResultWindow {
			c.Results = c.Results[1:] // not moved down in place: the step's undo has the old slice
		}
	}
	b.Replies = append(b.Replies, r)
}

func (s *State) apply(in model.Input, b *model.Batch) model.Result {
	switch in.Cmd {
	case model.CProjectAdd, model.CProjectUpdate, model.CProjectRemove,
		model.CInstanceAdd, model.CInstanceUpdate, model.CInstanceRemove:
		return s.setup(in)
	case model.CCreate, model.CFork, model.CImport:
		return s.create(in)
	}
	t, ok := in.Thread, true
	switch in.Cmd {
	case model.CSend:
		if in.Part == model.NoPart && inRange(s.Threads, t) {
			in.Part = s.Threads[t].Address
		}
		t, ok = s.threadOf(in.Part)
	case model.CPartRemove, model.CPartRelease, model.CConfig, model.CSpawn:
		t, ok = s.threadOf(in.Part)
	case model.CSendNow, model.CCancel, model.CMove:
		if ok = inRange(s.Deliveries, in.Delivery); ok {
			t = s.Deliveries[in.Delivery].Thread
		}
	case model.CAnswer:
		if ok = inRange(s.Requests, in.Request) && s.Requests[in.Request].Exists; ok {
			t = s.Requests[in.Request].Thread
		}
	case model.CItemStop:
		var it *model.Item
		if it, ok = s.Items[in.Item]; ok {
			t = it.Thread
		}
	}
	switch {
	case !ok || !inRange(s.Threads, t) || !s.Threads[t].Exists || s.Threads[t].Deleted:
		return model.RInvalid
	case s.Threads[t].Hold == model.HoldFrozen && in.Cmd != model.CRebuild && in.Cmd != model.CDelete:
		return model.RFrozen
	}
	s.touch(t)
	return s.threadCommand(in, t, b)
}

func (s *State) threadOf(p model.ParticipantID) (model.ThreadID, bool) {
	if !inRange(s.Parts, p) || s.Parts[p].Removed {
		return 0, false
	}
	return s.Parts[p].Thread, true
}

func (s *State) threadCommand(in model.Input, t model.ThreadID, b *model.Batch) model.Result {
	th := s.thread(t)
	if (in.Cmd == model.CPartAdd || in.Cmd == model.CSpawn) && th.Origin.Kind == model.OriginImport && s.opening(th.Parts[0]) {
		return model.RInvalid // an import that fails leaves nothing, so nothing else may start in it
	}
	switch in.Cmd {
	case model.CSend:
		return s.send(t, in.Part, in.Delivery, in.Steer)
	case model.CStop:
		stopped := []model.ThreadID{t}
		if in.Tree {
			stopped = s.subtree(t)
		}
		for _, u := range stopped {
			if !s.Threads[u].Deleted { // nobody sees one, so a Force stop doesn't end its process either
				s.stop(u, in.Force)
			}
		}
	case model.CSendNow:
		d := s.delivery(in.Delivery)
		switch d.State {
		case model.DHeld:
			d.Resends++ // it may have been taken before: the person chose to send it again
			d.State, d.Held = model.DQueued, model.HeldNo
		case model.DQueued:
			s.unqueue(t, in.Delivery)
		default:
			return model.RInvalid
		}
		d.Steer = true
		s.enqueue(t, in.Delivery, 0)
		s.proceed(t)
	case model.CCancel:
		if !s.cancel(t, in.Delivery) {
			return model.RInvalid
		}
	case model.CMove:
		if s.Deliveries[in.Delivery].State != model.DQueued {
			return model.RInvalid
		}
		s.unqueue(t, in.Delivery)
		th.Queue = slices.Insert(th.Queue, min(max(in.Index, 0), len(th.Queue)), in.Delivery)
	case model.CUpdate:
		if in.Fields&model.FieldTitle != 0 {
			th.Title = in.Text
			for _, p := range th.Parts {
				s.part(p).PendingTitle = true
			}
		}
		if in.Fields&model.FieldPin != 0 {
			th.Pinned = in.Pin
		}
		if in.Fields&model.FieldArchive != 0 {
			s.archive(t, in.Archive)
		}
	case model.CDelete:
		s.delete(t)
	case model.CSpawn:
		// The person hands work to a new agent: its brief is theirs, so the tree's ceilings don't
		// apply.
		if !s.spawn(in.Part, in.Thread, in.Instance, model.DPerson) {
			return model.RInvalid
		}
		s.archive(t, false) // the answer comes here
	case model.CHandoff:
		if of, ok := s.threadOf(in.Part); !ok || of != t {
			return model.RInvalid
		}
		th.Address = in.Part
	case model.CPartAdd:
		if !s.instanceOK(in.Instance) {
			return model.RInvalid
		}
		s.AddPart(t, in.Instance)
	case model.CPartRemove:
		return s.removePart(t, in.Part)
	case model.CPartRelease:
		if pt := s.Parts[in.Part]; !s.reachable(in.Part) || pt.Running != 0 || s.busy(in.Part) {
			return model.RInvalid
		}
		s.release(b, in.Part, model.WhyPerson)
	case model.CConfig:
		pt := s.part(in.Part)
		pt.Pending = merge(pt.Pending, in.Settings)
	case model.CAnswer:
		if rq := s.Requests[in.Request]; rq.State != model.ReqOpen || !s.reachable(rq.Part) {
			return model.RInvalid
		}
		s.answer(b, in.Request, in.Text)
	case model.CItemStop:
		it := s.Items[in.Item]
		if !runningTask(it) || !s.caps(it.Part).StopTask || !s.reachable(it.Part) {
			return model.RInvalid
		}
		e := s.effect(model.EStopTask, it.Part)
		e.Item = in.Item
		s.issue(b, e)
	case model.CRebuild:
		if th.Hold != model.HoldFrozen {
			return model.RInvalid
		}
		// The daemon re-imports the thread from the agent's own history: a session it has is
		// reopened once its interrupted turn has ended, if its agent can.
		s.proceed(t)
		for _, p := range th.Parts {
			if s.Parts[p].Session != model.SNone {
				s.part(p).Stale = s.caps(p).Resumable
			}
		}
	}
	return model.ROK
}

// send queues a person's message to participant p of t. It continues a held thread.
func (s *State) send(t model.ThreadID, p model.ParticipantID, id model.DeliveryID, steer bool) model.Result {
	if !s.freeDelivery(id) {
		return model.RInvalid
	}
	s.newDelivery(id, model.Delivery{Thread: t, To: p, State: model.DQueued, Kind: model.DPerson, Steer: steer})
	s.enqueue(t, id, s.place(t, steer))
	s.proceed(t)
	return model.ROK
}

// freeDelivery reports whether a client may make delivery id: no message ever had it.
func (s *State) freeDelivery(id model.DeliveryID) bool {
	return id > 0 && (!inRange(s.Deliveries, id) || s.Deliveries[id].State == model.DNone)
}

func (s *State) cancel(t model.ThreadID, id model.DeliveryID) bool {
	d := s.delivery(id)
	switch d.State {
	case model.DHeld:
	case model.DQueued:
		s.unqueue(t, id)
	default:
		return false
	}
	d.State, d.Held = model.DCanceled, model.HeldNo
	return true
}

// unused reports whether a new thread may take ID t: no thread ever had it.
func (s *State) unused(t model.ThreadID) bool {
	return t >= 0 && (!inRange(s.Threads, t) || !s.Threads[t].Exists)
}

// addThread makes thread t with a participant on inst, which opens with the person's settings.
func (s *State) addThread(t model.ThreadID, title string, project model.ProjectID, inst model.InstanceID, settings []model.Setting) model.ParticipantID {
	for len(s.Threads) <= int(t) {
		s.Threads = append(s.Threads, model.Thread{Parent: model.NoThread, By: model.NoPart, Address: model.NoPart})
	}
	th := s.thread(t)
	th.Exists, th.Title, th.Project, th.LastActive = true, title, project, s.Now
	p := s.AddPart(t, inst)
	s.part(p).Pending = merge(nil, settings)
	s.touch(t)
	return p
}

// create makes thread in.Thread with a participant on in.Instance: a new one, a fork of the
// turns through in.Turn, or an import of a native session; with in.Delivery, its first
// message. A new thread without one is a draft.
func (s *State) create(in model.Input) model.Result {
	if !s.unused(in.Thread) || !s.instanceOK(in.Instance) || in.Delivery != 0 && !s.freeDelivery(in.Delivery) {
		return model.RInvalid
	}
	var o model.Origin
	var log []model.TurnID
	switch in.Cmd {
	case model.CImport:
		if s.adopted(in.Instance, in.Text) {
			return model.RInvalid // another client imported it: two threads would drive one session
		}
		o, in.Text = model.Origin{Kind: model.OriginImport, From: model.NoPart, Key: in.Text}, ""
	case model.CFork:
		// Any thread that shows the turn will do: a fork has all its source had up to there.
		shown := func(th model.Thread) bool { return !th.Deleted && slices.Contains(th.Log, in.Turn) }
		from := slices.IndexFunc(s.Threads, shown)
		if from < 0 {
			return model.RInvalid
		}
		src := s.Threads[from]
		o = model.Origin{Kind: model.OriginFork, From: s.findTurn(in.Turn).Part, At: in.Turn}
		in.Project, log = src.Project, slices.Clone(src.Log[:slices.Index(src.Log, in.Turn)+1])
	}
	if in.Project != model.NoProject && !s.projectOK(in.Project) {
		return model.RInvalid // another client removed it
	}
	p := s.addThread(in.Thread, in.Text, in.Project, in.Instance, in.Settings)
	th := s.thread(in.Thread)
	th.Origin, th.Log = o, log
	if in.Delivery != 0 {
		return s.send(in.Thread, p, in.Delivery, false)
	}
	th.Draft = in.Cmd == model.CCreate
	return model.ROK
}

// adopted reports whether a thread's agent still has inst's native session key, by an import.
func (s *State) adopted(inst model.InstanceID, key string) bool {
	return slices.ContainsFunc(s.Threads, func(th model.Thread) bool {
		return th.Origin.Key == key &&
			s.Parts[th.Parts[0]].Instance == inst && s.inUse(s.Parts[th.Parts[0]])
	})
}

// inUse reports whether p has a session, or may get one.
func (s *State) inUse(p model.Participant) bool {
	return p.Session != model.SNone || !p.Removed && !s.Threads[p.Thread].Deleted
}

// archive puts root and every thread under it away, or takes them out again, as Codex does. Work
// there ends as by a Stop: nobody would see it go on. One under it may be out while root isn't.
func (s *State) archive(root model.ThreadID, on bool) {
	if !on && !s.Threads[root].Archived {
		return
	}
	for _, t := range s.subtree(root) {
		if s.Threads[t].Deleted {
			continue
		}
		if on && !s.settled(t) {
			s.stop(t, false)
		}
		s.thread(t).Archived = on
		s.touch(t)
	}
}

// delete tombstones root and every thread under it: what runs in them is stopped, their
// messages are canceled except one on its way in, and their sessions are released
// once quiet, or end with a process no other chat uses. Their parents get no reply.
func (s *State) delete(root model.ThreadID) {
	for _, t := range s.subtree(root) {
		th := s.thread(t)
		if th.Deleted {
			continue
		}
		th.Hold = model.HoldNone // a frozen thread's too
		s.stop(t, false)
		th.Deleted, th.Archived, th.Owes = true, true, false
		for _, d := range s.index().delivers[t] {
			s.cancel(t, d)
		}
		for _, p := range th.Parts {
			// A start that hangs has no session yet to end it by (abandoned).
			if slot := s.Parts[p].Slot; s.Procs[slot].State == model.PStarting && !slices.ContainsFunc(s.Procs[slot].Parts, s.wants) {
				s.kill(slot)
			}
		}
	}
}

// removePart takes p out of t once it has no turn running, no pending fork or import, and no
// message on its way in. Its session is released once quiet, and messages to it are canceled,
// except a child's answer, which goes to the thread's next agent.
func (s *State) removePart(t model.ThreadID, p model.ParticipantID) model.Result {
	pt, th := s.part(p), s.thread(t)
	next := slices.IndexFunc(th.Parts, func(q model.ParticipantID) bool { return q != p && !s.Parts[q].Removed })
	if next < 0 || // a thread keeps one agent; delete it instead
		pt.Running != 0 || s.opening(p) || th.Sending != 0 && s.Deliveries[th.Sending].To == p {
		return model.RInvalid
	}
	pt.Removed, pt.PendingTitle = true, false
	if th.Address == p {
		th.Address = th.Parts[next]
	}
	for _, d := range s.index().delivers[t] {
		switch dl := s.Deliveries[d]; {
		case dl.To != p:
		case dl.Kind == model.DReply && (dl.State == model.DQueued || dl.State == model.DHeld):
			s.delivery(d).To = th.Address
		default:
			s.cancel(t, d)
		}
	}
	return model.ROK
}

func (s *State) instanceOK(i model.InstanceID) bool {
	return inRange(s.Instances, i) && s.Instances[i].Exists
}

func (s *State) projectOK(p model.ProjectID) bool {
	return inRange(s.Projects, p) && s.Projects[p].Exists
}

// setup applies a command on projects or instances. An ID is used once: a removed one's
// processes may still run.
func (s *State) setup(in model.Input) model.Result {
	switch in.Cmd {
	case model.CProjectAdd:
		if in.Project < 0 {
			return model.RInvalid
		}
		grow(&s.Projects, int(in.Project))
		if s.Projects[in.Project].Rev != 0 {
			return model.RInvalid
		}
		*s.project(in.Project) = model.Project{Exists: true, Name: in.Text, Path: in.Path}
	case model.CProjectUpdate:
		if !s.projectOK(in.Project) {
			return model.RInvalid
		}
		pr := s.project(in.Project)
		pr.Name, pr.Path = in.Text, in.Path
	case model.CProjectRemove:
		inUse := func(th model.Thread) bool { return th.Exists && !th.Deleted && th.Project == in.Project }
		if !s.projectOK(in.Project) || !in.Force && slices.ContainsFunc(s.Threads, inUse) {
			return model.RInvalid
		}
		for t, th := range s.Threads {
			if inUse(th) {
				s.delete(model.ThreadID(t))
			}
		}
		s.project(in.Project).Exists = false
	case model.CInstanceAdd:
		if in.Instance < 0 {
			return model.RInvalid
		}
		grow(&s.Instances, int(in.Instance))
		if i := s.Instances[in.Instance]; i.Exists || i.Rev != 0 {
			return model.RInvalid
		}
		s.addInstance(in.Instance, in.Scope, in.Provider, in.Text)
	case model.CInstanceUpdate:
		if !s.instanceOK(in.Instance) {
			return model.RInvalid
		}
		// New launch settings apply when processes next start; running instances stay untouched.
		s.instance(in.Instance).Settings = in.Text
	case model.CInstanceRemove:
		if !s.instanceOK(in.Instance) || slices.ContainsFunc(s.Parts, func(p model.Participant) bool {
			return p.Instance == in.Instance && s.inUse(p)
		}) {
			return model.RInvalid
		}
		s.instance(in.Instance).Exists = false
	}
	return model.ROK
}
