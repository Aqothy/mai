package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

func (s *State) command(in model.Input, b *model.Batch) {
	c := s.client(in.Client)
	reply := func(r model.Result) {
		b.Replies = append(b.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: r})
	}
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
	switch in.Cmd {
	case model.CProjectAdd, model.CProjectUpdate, model.CProjectRemove,
		model.CInstanceAdd, model.CInstanceUpdate, model.CInstanceRemove:
		reply(s.setup(in))
		return
	}
	t := in.Thread
	switch in.Cmd {
	case model.CSend:
		if in.Part == model.NoPart {
			in.Part = s.Threads[t].Address
		}
		t = s.Parts[in.Part].Thread
	case model.CSendNow, model.CCancel, model.CMove:
		t = s.Deliveries[in.Delivery].Thread
	case model.CPartRemove, model.CPartRelease, model.CConfig:
		t = s.Parts[in.Part].Thread
	case model.CAnswer:
		if int(in.Request) >= len(s.Requests) {
			reply(model.RInvalid)
			return
		}
		t = s.Requests[in.Request].Thread
	case model.CItemStop:
		if int(in.Item) >= len(s.Items) {
			reply(model.RInvalid)
			return
		}
		t = s.Items[in.Item].Thread
	case model.CCreate:
		reply(s.create(in))
		return
	case model.CFork, model.CImport:
		reply(s.operation(in))
		return
	}
	th := s.Threads[t]
	switch {
	case th.Hold == model.HoldFrozen && in.Cmd != model.CRebuild:
		reply(model.RFrozen)
		return
	case !th.Exists || th.Deleted:
		reply(model.RInvalid)
		return
	}
	s.touch(t)
	reply(s.threadCommand(in, t, b))
}

// threadCommand applies a command to thread t.
func (s *State) threadCommand(in model.Input, t model.ThreadID, b *model.Batch) model.Result {
	th := s.thread(t)
	switch in.Cmd {
	case model.CSend:
		if s.Parts[in.Part].Removed {
			return model.RInvalid
		}
		return s.send(t, in.Part, in.Delivery, in.Steer)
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
			return model.RInvalid
		}
		d.Steer = true
		s.enqueue(t, in.Delivery, true)
		th.LastActive = s.Now
		if !mut("send-now-keeps-hold") {
			s.proceed(t)
		}
	case model.CCancel:
		if !s.cancel(t, in.Delivery) {
			return model.RInvalid
		}
	case model.CMove:
		if s.Deliveries[in.Delivery].State != model.DQueued {
			return model.RInvalid
		}
		// Messages on their way in or being checked stay ahead of it.
		q := slices.DeleteFunc(slices.Clone(th.Queue), func(x model.DeliveryID) bool { return x == in.Delivery })
		lo := 0
		if len(q) > 0 && s.Deliveries[q[0]].State != model.DQueued {
			lo = 1
		}
		th.Queue = slices.Insert(q, min(max(in.Index+lo, lo), len(q)), in.Delivery)
	case model.CUpdate:
		if in.Fields&model.FieldTitle != 0 {
			th.Title = in.Text
		}
		if in.Fields&model.FieldPin != 0 {
			th.Pinned = in.Pin
		}
		if in.Fields&model.FieldArchive != 0 {
			th.Archived = in.Archive
		}
	case model.CDelete:
		for u := range model.ThreadID(len(s.Threads)) {
			if s.Threads[u].Exists && !s.Threads[u].Deleted && s.inTree(u, t) {
				s.delete(u, b)
			}
		}
	case model.CHandoff:
		if s.Parts[in.Part].Thread != t || s.Parts[in.Part].Removed {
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
		pt := s.Parts[in.Part]
		if pt.Session != model.SLive || pt.Running != 0 ||
			s.hasInflight(func(e model.Effect) bool { return e.Part == in.Part }) {
			return model.RInvalid
		}
		s.release(b, in.Part, model.WhyPerson)
	case model.CConfig:
		pt := s.part(in.Part)
		if pt.Removed {
			return model.RInvalid
		}
		pt.Config, pt.Configuring = in.Text, true
	case model.CAnswer:
		rq := s.request(in.Request)
		if (rq.State != model.ReqOpen || rq.Answer != "") && !mut("answer-twice") {
			return model.RInvalid
		}
		rq.Answer, rq.State = in.Text, model.ReqOpen
	case model.CItemStop:
		it := s.Items[in.Item]
		slot := s.slot(it.Part)
		if !s.StopTask || it.Kind != model.ItemTask || it.Status != model.ItemRunning ||
			s.Procs[slot].State != model.PUp || s.draining(slot) {
			return model.RInvalid
		}
		e := s.effect(model.EStopTask, it.Part)
		e.Item = in.Item
		s.issue(b, e)
	case model.CRebuild:
		if th.Hold != model.HoldFrozen {
			return model.RInvalid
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
	return model.ROK
}

// send queues a person's message to participant p of t. It continues a held thread.
func (s *State) send(t model.ThreadID, p model.ParticipantID, id model.DeliveryID, steer bool) model.Result {
	d := s.delivery(id)
	if d.State != model.DNone {
		return model.RInvalid
	}
	*d = model.Delivery{Thread: t, To: p, State: model.DQueued, Kind: model.DPerson, Steer: steer}
	s.enqueue(t, id, steer)
	s.thread(t).LastActive = s.Now
	if !mut("send-keeps-stop") {
		s.proceed(t)
	}
	if mut("send-cancels-kill") {
		s.proc(s.slot(p)).KillGen = 0
	}
	return model.ROK
}

// cancel deletes a queued or held message.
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

// create makes thread in.Thread, a client-made ID past the existing ones, with a participant
// on in.Instance and, if in.Delivery is set, its first message.
func (s *State) create(in model.Input) model.Result {
	t := in.Thread
	if !s.unused(t) || !s.instanceOK(in.Instance) {
		return model.RInvalid
	}
	p := s.addThread(t, in.Text, in.Project, in.Instance)
	if in.Delivery != 0 {
		return s.send(t, p, in.Delivery, false)
	}
	return model.ROK
}

// unused reports whether a new thread may take ID t: no thread ever had it. The daemon picks
// IDs, and one it gave a call that hasn't been stepped yet may be below a later one's.
func (s *State) unused(t model.ThreadID) bool {
	return int(t) >= len(s.Threads) || !s.Threads[t].Exists && !s.Threads[t].Deleted && len(s.Threads[t].Parts) == 0
}

func (s *State) addThread(t model.ThreadID, title string, project model.ProjectID, inst model.InstanceID) model.ParticipantID {
	for len(s.Threads) <= int(t) {
		s.Threads = append(s.Threads, model.Thread{Parent: model.NoThread, By: model.NoPart, Address: model.NoPart,
			Project: model.NoProject})
	}
	th := s.thread(t)
	th.Exists, th.Title, th.Project, th.LastActive = true, title, project, s.Now
	p := s.AddPart(t, inst)
	s.touch(t)
	return p
}

// operation makes thread in.Thread wait on a fork or an import, or retries the one that failed
// on it.
func (s *State) operation(in model.Input) model.Result {
	kind := model.OpFork
	if in.Cmd == model.CImport {
		kind = model.OpImport
	}
	t := in.Thread
	if !s.unused(t) {
		th := s.Threads[t]
		if !th.Exists || th.Deleted || th.Hold == model.HoldFrozen || th.Op == 0 || s.Ops[th.Op].Kind != kind ||
			s.Ops[th.Op].State != model.OpFailed {
			return model.RInvalid
		}
		s.op(th.Op).State = model.OpRunning
		s.touch(t)
		return model.ROK
	}
	o := model.Operation{Exists: true, Kind: kind, Thread: t, From: model.NoPart}
	inst, title := in.Instance, ""
	if kind == model.OpImport {
		o.Key = in.Text
	} else {
		if int(in.Part) >= len(s.Parts) || s.Parts[in.Part].Removed {
			return model.RInvalid
		}
		if tu := s.findTurn(in.Turn); in.Turn != 0 && (tu == nil || tu.Part != in.Part || tu.Running) {
			return model.RInvalid
		}
		from := s.Threads[s.Parts[in.Part].Thread]
		inst, title, o.From, o.At = s.Parts[in.Part].Instance, in.Text, in.Part, in.Turn
		in.Project = from.Project
	}
	if !s.instanceOK(inst) {
		return model.RInvalid
	}
	o.Part = s.addThread(t, title, in.Project, inst)
	s.Ops = append(s.Ops, o)
	s.thread(t).Op = model.OperationID(len(s.Ops) - 1)
	return model.ROK
}

// delete tombstones t: what runs in it is stopped, its messages are canceled except one on its
// way in or being checked, and its sessions are released once quiet. Its parent gets no reply.
func (s *State) delete(t model.ThreadID, b *model.Batch) {
	if !mut("delete-not-stopped") {
		s.stop(t, false, b)
	}
	th := s.thread(t)
	th.Deleted, th.Archived, th.Owes = true, true, false
	if th.Op != 0 && s.Ops[th.Op].State == model.OpRunning {
		s.op(th.Op).State = model.OpFailed
	}
	for _, d := range slices.Clone(th.Queue) {
		if s.Deliveries[d].State == model.DQueued {
			s.cancel(t, d)
		}
	}
	for d := range s.Deliveries {
		if dl := s.Deliveries[d]; dl.Thread == t && dl.State == model.DHeld {
			s.cancel(t, model.DeliveryID(d))
		}
	}
	s.touch(t)
}

// removePart takes p out of t once it has no turn running and no message on its way in: its
// queued and held messages are canceled, and its session is released once quiet.
func (s *State) removePart(t model.ThreadID, p model.ParticipantID) model.Result {
	pt := s.Parts[p]
	h := s.head(t)
	if pt.Removed || pt.Running != 0 || h != 0 && s.Deliveries[h].To == p && s.Deliveries[h].State != model.DQueued {
		return model.RInvalid
	}
	th := s.thread(t)
	next := model.NoPart
	for _, q := range th.Parts {
		if q != p && !s.Parts[q].Removed {
			next = q
			break
		}
	}
	if next == model.NoPart {
		return model.RInvalid // a thread keeps one agent; delete it instead
	}
	s.part(p).Removed = true
	if th.Address == p {
		th.Address = next
	}
	for d := range s.Deliveries {
		if dl := s.Deliveries[d]; dl.To == p && dl.Thread == t && (dl.State == model.DQueued || dl.State == model.DHeld) {
			s.cancel(t, model.DeliveryID(d))
		}
	}
	return model.ROK
}

func (s *State) instanceOK(i model.InstanceID) bool {
	return int(i) < len(s.Instances) && s.Instances[i].Exists
}

// setup applies a command on projects or instances. No rule reads them, so nothing is touched.
func (s *State) setup(in model.Input) model.Result {
	switch in.Cmd {
	case model.CProjectAdd:
		if n := int(in.Project) + 1 - len(s.Projects); n > 0 {
			s.Projects = append(s.Projects, make([]model.Project, n)...)
		}
		if s.Projects[in.Project].Exists {
			return model.RInvalid
		}
		*s.project(in.Project) = model.Project{Exists: true, Name: in.Text, Path: in.Path}
		return model.ROK
	case model.CInstanceAdd:
		if s.instanceOK(in.Instance) {
			return model.RInvalid
		}
		s.addInstance(in.Instance, in.Scope, in.Text)
		return model.ROK
	case model.CInstanceUpdate:
		if !s.instanceOK(in.Instance) {
			return model.RInvalid
		}
		s.instance(in.Instance).Settings = in.Text
		return model.ROK
	case model.CInstanceRemove:
		if !s.instanceOK(in.Instance) || slices.ContainsFunc(s.Parts, func(p model.Participant) bool {
			th := s.Threads[p.Thread]
			return p.Instance == in.Instance && !p.Removed && th.Exists && !th.Deleted
		}) {
			return model.RInvalid
		}
		s.instance(in.Instance).Exists = false
		return model.ROK
	}
	if int(in.Project) >= len(s.Projects) || !s.Projects[in.Project].Exists {
		return model.RInvalid
	}
	pr := s.project(in.Project)
	if in.Cmd == model.CProjectRemove {
		pr.Exists = false
	} else {
		pr.Name, pr.Path = in.Text, in.Path
	}
	return model.ROK
}
