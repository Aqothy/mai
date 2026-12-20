package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

func (s *State) command(in model.Input, b *model.Batch) {
	if in.Client < 0 {
		b.Replies = append(b.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: model.RInvalid})
		return
	}
	grow(&s.Clients, in.Client)
	c := s.client(in.Client)
	reply := func(r model.Result) {
		s.recordClientResult(in.Client, in.Seq, r)
		b.Replies = append(b.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: r})
	}
	switch {
	case mut("no-seq-dedupe"):
	case in.Seq <= c.LastSeq:
		if i, ok := slices.BinarySearchFunc(c.Results, in.Seq, func(r model.ClientResult, seq int) int { return r.Seq - seq }); ok {
			rec := c.Results[i]
			b.Replies = append(b.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: rec.Result, Rev: rec.Rev, Replay: true})
		} else {
			b.Replies = append(b.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: model.RAlreadyApplied, Rev: c.Rev, Replay: true})
		}
		return
	case in.Seq > c.LastSeq+1:
		b.Replies = append(b.Replies, model.Reply{Client: in.Client, Seq: in.Seq, Result: model.ROutOfOrder})
		return
	}
	// Applying the command and recording its sequence commit together.
	c.LastSeq = in.Seq
	switch in.Cmd {
	case model.CProjectAdd, model.CProjectUpdate, model.CProjectRemove,
		model.CInstanceAdd, model.CInstanceUpdate, model.CInstanceRemove:
		reply(s.setup(in))
		return
	case model.CCreate, model.CFork, model.CImport:
		reply(s.create(in))
		return
	}
	t := in.Thread
	switch in.Cmd {
	case model.CSend:
		if in.Part == model.NoPart {
			if t < 0 || int(t) >= len(s.Threads) {
				reply(model.RInvalid)
				return
			}
			in.Part = s.Threads[t].Address
		}
		if in.Part < 0 || int(in.Part) >= len(s.Parts) {
			reply(model.RInvalid)
			return
		}
		t = s.Parts[in.Part].Thread
	case model.CSendNow, model.CCancel, model.CMove:
		if in.Delivery <= 0 || int(in.Delivery) >= len(s.Deliveries) || s.Deliveries[in.Delivery].State == model.DNone {
			reply(model.RInvalid)
			return
		}
		t = s.Deliveries[in.Delivery].Thread
	case model.CPartRemove, model.CPartRelease, model.CConfig, model.CSpawn:
		if in.Part < 0 || int(in.Part) >= len(s.Parts) {
			reply(model.RInvalid)
			return
		}
		t = s.Parts[in.Part].Thread
	case model.CAnswer:
		if in.Request < 0 || int(in.Request) >= len(s.Requests) || !s.Requests[in.Request].Exists {
			reply(model.RInvalid)
			return
		}
		t = s.Requests[in.Request].Thread
	case model.CItemStop:
		if in.Item < 0 || int(in.Item) >= len(s.Items) || !s.Items[in.Item].Exists {
			reply(model.RInvalid)
			return
		}
		t = s.Items[in.Item].Thread
	}
	if t < 0 || int(t) >= len(s.Threads) {
		reply(model.RInvalid)
		return
	}
	th := s.Threads[t]
	switch {
	case !th.Exists || th.Deleted:
		reply(model.RInvalid)
		return
	case th.Hold == model.HoldFrozen && in.Cmd != model.CRebuild && in.Cmd != model.CDelete:
		reply(model.RFrozen)
		return
	}
	s.touch(t)
	reply(s.threadCommand(in, t, b))
}

func (s *State) recordClientResult(client, seq int, res model.Result) {
	c := s.client(client)
	rs := c.Results
	entry := model.ClientResult{Seq: seq, Result: res}
	// Keep up to ClientResultWindow entries without overwriting elements in the pre-image
	// slice header saved by undo: append into spare capacity past len(rs), and reallocate a
	// 2x window only once the backing array fills.
	if len(rs) < model.ClientResultWindow {
		c.Results = append(rs, entry)
		return
	}
	if cap(rs) > len(rs) {
		c.Results = append(rs, entry)[1:]
		return
	}
	next := make([]model.ClientResult, model.ClientResultWindow, 2*model.ClientResultWindow)
	copy(next, rs[1:])
	next[model.ClientResultWindow-1] = entry
	c.Results = next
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
		stopped := []model.ThreadID{t}
		if in.Tree && !mut("stop-all-own-only") || mut("stop-cascades") {
			stopped = s.subtree(t)
		}
		for _, u := range stopped {
			s.stop(u, in.Force)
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
			for _, p := range th.Parts {
				if !s.Parts[p].Removed && (!mut("title-lost-when-closed") || s.Parts[p].Session == model.SLive) {
					s.part(p).PendingTitle = true
				}
			}
		}
		if in.Fields&model.FieldPin != 0 {
			th.Pinned = in.Pin
		}
		if in.Fields&model.FieldArchive != 0 {
			th.Archived = in.Archive
		}
	case model.CDelete:
		for _, u := range s.subtree(t) {
			if !s.Threads[u].Deleted {
				s.delete(u)
			}
		}
	case model.CSpawn:
		// The person hands work to a new agent: its brief is theirs, so neither the tree's
		// ceilings nor the hop count apply.
		if s.Parts[in.Part].Removed || !s.spawn(in.Part, in.Thread, in.Instance, model.DPerson, 0) {
			return model.RInvalid
		}
	case model.CHandoff:
		if in.Part < 0 || int(in.Part) >= len(s.Parts) || s.Parts[in.Part].Thread != t || s.Parts[in.Part].Removed {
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
		if pt.Session != model.SLive || pt.Running != 0 || s.draining(s.slot(in.Part)) ||
			s.hasInflight(func(e model.Effect) bool { return e.Part == in.Part }) {
			return model.RInvalid
		}
		s.release(b, in.Part, model.WhyPerson)
	case model.CConfig:
		pt := s.part(in.Part)
		if pt.Removed {
			return model.RInvalid
		}
		pt.Pending = merge(pt.Pending, in.Settings)
	case model.CAnswer:
		rq := s.request(in.Request)
		if !rq.Exists || (rq.State != model.ReqOpen || rq.Answer != "") && !mut("answer-twice") {
			return model.RInvalid
		}
		rq.Answer, rq.State = in.Text, model.ReqOpen
	case model.CItemStop:
		it := s.Items[in.Item]
		if !it.Exists || it.Kind != model.ItemTask || it.Status != model.ItemRunning || !s.caps(it.Part).StopTask ||
			s.Procs[s.slot(it.Part)].State != model.PUp || s.draining(s.slot(it.Part)) {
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
				if pt.Running == 0 && !s.draining(s.slot(p)) && !s.hasInflight(func(e model.Effect) bool { return e.Part == p }) {
					s.release(b, p, model.WhyPerson)
				} else {
					// A turn interrupted by freeze is still ending, or the shared process is
					// draining: mark stale so the reconciler releases the session once quiet.
					pt.Stale = true
				}
			}
		}
	}
	return model.ROK
}

// send queues a person's message to participant p of t. It continues a held thread.
func (s *State) send(t model.ThreadID, p model.ParticipantID, id model.DeliveryID, steer bool) model.Result {
	if id <= 0 || int(id) < len(s.Deliveries) && s.Deliveries[id].State != model.DNone {
		return model.RInvalid
	}
	s.newDelivery(id, model.Delivery{Thread: t, To: p, State: model.DQueued, Kind: model.DPerson, Steer: steer})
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

// unused reports whether a new thread may take ID t: no thread ever had it. The daemon picks
// IDs, and one it gave a call that hasn't been stepped yet may be below a later one's.
func (s *State) unused(t model.ThreadID) bool {
	if t < 0 {
		return false
	}
	return int(t) >= len(s.Threads) || !s.Threads[t].Exists && !s.Threads[t].Deleted && len(s.Threads[t].Parts) == 0
}

// addThread makes thread t with a participant on inst, which opens with the person's settings.
func (s *State) addThread(t model.ThreadID, title string, project model.ProjectID, inst model.InstanceID, settings []model.Setting) model.ParticipantID {
	for len(s.Threads) <= int(t) {
		s.Threads = append(s.Threads, model.Thread{Parent: model.NoThread, By: model.NoPart, Address: model.NoPart,
			Project: model.NoProject})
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
	if !s.unused(in.Thread) || !s.instanceOK(in.Instance) {
		return model.RInvalid
	}
	if in.Delivery < 0 || in.Delivery > 0 && int(in.Delivery) < len(s.Deliveries) && s.Deliveries[in.Delivery].State != model.DNone {
		return model.RInvalid
	}
	var o model.Origin
	var log []model.TurnID
	switch in.Cmd {
	case model.CImport:
		o, in.Text = model.Origin{Kind: model.OriginImport, From: model.NoPart, Key: in.Text}, ""
	case model.CFork:
		tu := s.findTurn(in.Turn)
		if tu == nil {
			return model.RInvalid
		}
		from := s.Threads[tu.Thread]
		i := slices.Index(from.Log, in.Turn) // a turn is in its thread's log once it has ended
		if i < 0 || s.Parts[tu.Part].Removed {
			return model.RInvalid
		}
		o = model.Origin{Kind: model.OriginFork, From: tu.Part, At: in.Turn}
		in.Project, log = from.Project, slices.Clone(from.Log[:i+1])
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

// delete tombstones t: what runs in it is stopped, its messages are canceled except one on its
// way in or being checked, and its sessions are released once quiet. Its parent gets no reply.
func (s *State) delete(t model.ThreadID) {
	th := s.thread(t)
	if th.Hold == model.HoldFrozen {
		// freeze already dropped t's in-flight Prompt/Probe, so any head delivery left in
		// the queue has nothing in flight and can be canceled; clearing HoldFrozen lets the
		// normal Stop and release rules drain its remaining session on a shared process.
		if h := s.head(t); h != 0 && s.Deliveries[h].State != model.DQueued {
			d := s.delivery(h)
			d.State, d.Held = model.DCanceled, model.HeldNo
			s.popHead(t, h)
		}
		th.Hold = model.HoldNone
	}
	if !mut("delete-not-stopped") {
		s.stop(t, false)
	}
	th.Deleted, th.Archived, th.Owes = true, true, false
	for _, p := range th.Parts {
		if s.Parts[p].PendingTitle {
			s.part(p).PendingTitle = false
		}
	}
	for _, d := range s.index().delivers[t] {
		if st := s.Deliveries[d].State; st == model.DQueued || st == model.DHeld {
			s.cancel(t, d)
		}
	}
	s.touch(t)
}

// removePart takes p out of t once it has no turn running, no pending cut check or origin
// open, and no message on its way in: its queued and held messages are canceled, and its
// session is released once quiet.
func (s *State) removePart(t model.ThreadID, p model.ParticipantID) model.Result {
	pt := s.Parts[p]
	h := s.head(t)
	if pt.Removed || pt.Running != 0 || pt.Cut != model.CutNone || s.opening(p) ||
		h != 0 && s.Deliveries[h].To == p && s.Deliveries[h].State != model.DQueued {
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
	w := s.part(p)
	w.Removed, w.PendingTitle = true, false
	if th.Address == p {
		th.Address = next
	}
	for _, d := range s.index().delivers[t] {
		if dl := s.Deliveries[d]; dl.To == p && (dl.State == model.DQueued || dl.State == model.DHeld) {
			s.cancel(t, d)
		}
	}
	return model.ROK
}

func (s *State) instanceOK(i model.InstanceID) bool {
	return i >= 0 && int(i) < len(s.Instances) && s.Instances[i].Exists
}

// setup applies a command on projects or instances.
func (s *State) setup(in model.Input) model.Result {
	switch in.Cmd {
	case model.CProjectAdd:
		if in.Project < 0 {
			return model.RInvalid
		}
		grow(&s.Projects, int(in.Project))
		if s.Projects[in.Project].Exists {
			return model.RInvalid
		}
		*s.project(in.Project) = model.Project{Exists: true, Name: in.Text, Path: in.Path}
		return model.ROK
	case model.CInstanceAdd:
		if in.Instance < 0 || s.instanceOK(in.Instance) {
			return model.RInvalid
		}
		s.addInstance(in.Instance, in.Scope, in.Provider, in.Text)
		return model.ROK
	case model.CInstanceUpdate:
		if !s.instanceOK(in.Instance) {
			return model.RInvalid
		}
		// New launch settings apply when processes next start; running instances stay untouched.
		s.instance(in.Instance).Settings = in.Text
		return model.ROK
	case model.CInstanceRemove:
		if !s.instanceOK(in.Instance) || slices.ContainsFunc(s.Parts, func(p model.Participant) bool {
			th := s.Threads[p.Thread]
			live := p.Session != model.SNone || p.Running != 0
			return p.Instance == in.Instance && (live || !p.Removed && th.Exists && !th.Deleted)
		}) {
			return model.RInvalid
		}
		s.instance(in.Instance).Exists = false
		return model.ROK
	}
	if in.Project < 0 || int(in.Project) >= len(s.Projects) || !s.Projects[in.Project].Exists {
		return model.RInvalid
	}
	if in.Cmd == model.CProjectRemove {
		var threads []model.ThreadID
		for i, th := range s.Threads {
			if th.Exists && !th.Deleted && th.Project == in.Project {
				threads = append(threads, model.ThreadID(i))
			}
		}
		if len(threads) > 0 {
			if !in.Force {
				return model.RInvalid
			}
			for _, u := range threads {
				if !s.Threads[u].Deleted {
					s.delete(u)
				}
			}
		}
		s.project(in.Project).Exists = false
		return model.ROK
	}
	pr := s.project(in.Project)
	pr.Name, pr.Path = in.Text, in.Path
	return model.ROK
}
