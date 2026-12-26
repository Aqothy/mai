package check

import (
	"fmt"
	"slices"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// answered checks the kernel's answer to a new command, and that one it took did, in that step,
// what the command says. What comes of it later is for the goals.
func (n *Node) answered(old *kstate, in model.Input, fault bool, b model.Batch) error {
	want := model.ROK
	_, ok := named(&old.State, in)
	switch {
	case fault:
		want = model.RFailed
	case !ok:
		want = model.RInvalid
	case !valid(&old.State, in):
		want = model.RInvalid
	}
	if got := b.Replies[0].Result; got != want {
		return fmt.Errorf("%v is answered %d, want %d", in.Cmd, got, want)
	}
	if want == model.ROK && !n.did(&old.State, &n.K.State, in, b) {
		return fmt.Errorf("%v was answered as done, but it wasn't", in.Cmd)
	}
	return nil
}

func there(s *k.State, t model.ThreadID) bool {
	return t >= 0 && int(t) < len(s.Threads) && s.Threads[t].Exists && !s.Threads[t].Deleted
}

// named is the thread a command is on, or NoThread for one on none, and whether what it names
// is there.
func named(s *k.State, in model.Input) (model.ThreadID, bool) {
	t := in.Thread
	switch in.Cmd {
	case model.CSend, model.CPartRelease, model.CConfig, model.CSpawn:
		if in.Part == model.NoPart {
			break
		}
		if int(in.Part) >= len(s.Parts) {
			return 0, false
		}
		t = s.Parts[in.Part].Thread
	case model.CSendNow, model.CCancel, model.CMove:
		if int(in.Delivery) >= len(s.Deliveries) || s.Deliveries[in.Delivery].State == model.DNone {
			return 0, false
		}
		t = s.Deliveries[in.Delivery].Thread
	case model.CAnswer:
		if int(in.Request) >= len(s.Requests) || !s.Requests[in.Request].Exists {
			return 0, false
		}
		t = s.Requests[in.Request].Thread
	case model.CItemStop:
		if s.Items[in.Item] == nil {
			return 0, false
		}
		t = s.Items[in.Item].Thread
	case model.CStop, model.CUpdate, model.CDelete, model.CPartAdd:
	default:
		return model.NoThread, true
	}
	return t, there(s, t)
}

func hasInstance(s *k.State, i model.InstanceID) bool {
	return int(i) < len(s.Instances) && s.Instances[i].Exists
}

func hasProject(s *k.State, p model.ProjectID) bool {
	return p >= 0 && int(p) < len(s.Projects) && s.Projects[p].Exists
}

// takes reports whether p's process takes what it is sent: it is up, and nothing is ending it.
func takes(s *k.State, p model.ParticipantID) bool {
	return s.Procs[s.Parts[p].Slot].State == model.PUp
}

// open reports whether p's session takes what it is sent.
func open(s *k.State, p model.ParticipantID) bool {
	return s.Parts[p].Session == model.SLive && takes(s, p)
}

// valid says whether a command can be done in s, where what it names is there.
func valid(s *k.State, in model.Input) bool {
	newThread := int(in.Thread) >= len(s.Threads) || !s.Threads[in.Thread].Exists
	newMessage := int(in.Delivery) >= len(s.Deliveries) || s.Deliveries[in.Delivery].State == model.DNone
	var d model.Delivery
	if !newMessage {
		d = s.Deliveries[in.Delivery]
	}
	busy := func(p model.ParticipantID) bool {
		return slices.ContainsFunc(s.Inflight, func(e model.Effect) bool { return e.Part == p })
	}
	switch in.Cmd {
	case model.CSend:
		return newMessage && in.Delivery != 0
	case model.CSendNow, model.CCancel:
		return d.State == model.DQueued || d.State == model.DHeld
	case model.CMove:
		return d.State == model.DQueued
	case model.CSpawn:
		return newThread && hasInstance(s, in.Instance) && !importing(s, s.Parts[in.Part].Thread)
	case model.CPartAdd:
		return hasInstance(s, in.Instance) && !importing(s, in.Thread)
	case model.CPartRelease:
		return open(s, in.Part) && s.Parts[in.Part].Running == 0 && !busy(in.Part)
	case model.CAnswer:
		return s.Requests[in.Request].State == model.ReqOpen && open(s, s.Requests[in.Request].Part)
	case model.CItemStop:
		it := s.Items[in.Item]
		return it.Kind == model.ItemTask && it.Status == model.ItemRunning && open(s, it.Part) && s.Procs[s.Parts[it.Part].Slot].Caps.StopTask
	case model.CFork:
		return newThread && hasInstance(s, in.Instance) && newMessage && slices.ContainsFunc(s.Threads, func(th model.Thread) bool {
			return !th.Deleted && slices.Contains(th.Log, in.Turn) && (th.Project == model.NoProject || hasProject(s, th.Project))
		})
	case model.CCreate, model.CImport:
		return newThread && (in.Cmd != model.CImport || !imported(s, in)) && hasInstance(s, in.Instance) && newMessage && (in.Project == model.NoProject || hasProject(s, in.Project))
	case model.CProjectAdd:
		return in.Project >= 0 && !hasProject(s, in.Project) && (int(in.Project) >= len(s.Projects) || s.Projects[in.Project].Rev == 0)
	case model.CProjectUpdate:
		return hasProject(s, in.Project)
	case model.CProjectRemove:
		return hasProject(s, in.Project) && (in.Force || !slices.ContainsFunc(s.Threads, func(th model.Thread) bool {
			return th.Exists && !th.Deleted && th.Project == in.Project
		}))
	case model.CInstanceAdd:
		return int(in.Instance) >= len(s.Instances) || !s.Instances[in.Instance].Exists && s.Instances[in.Instance].Rev == 0
	case model.CInstanceUpdate:
		return hasInstance(s, in.Instance)
	case model.CInstanceRemove:
		return hasInstance(s, in.Instance) && !slices.ContainsFunc(s.Parts, func(p model.Participant) bool {
			return p.Instance == in.Instance && (p.Session != model.SNone || p.Running != 0 || there(s, p.Thread))
		})
	}
	return true
}

// stopsBy reports whether a person's answer is a Stop too: it says so, and a turn waits for it.
func stopsBy(s *k.State, in model.Input) bool { return in.Stop && s.Requests[in.Request].Turn != 0 }

// importing reports whether t still waits for the session it adopts to open.
func importing(s *k.State, t model.ThreadID) bool {
	return s.Threads[t].Origin.Kind == model.OriginImport && pendingOrigin(s.Threads[t])
}

// did reports whether a command took old to s as it says.
func (n *Node) did(old, s *k.State, in model.Input, b model.Batch) bool {
	sent := func(match func(e model.Effect) bool) bool { return slices.ContainsFunc(b.Effects, match) }
	// next reports whether d waits ahead of every other message, or no longer does.
	next := func(d model.DeliveryID) bool {
		q := s.Threads[s.Deliveries[d].Thread].Queue
		return !slices.Contains(q, d) || q[0] == d
	}
	goesOn := func(t model.ThreadID) bool {
		th := s.Threads[t]
		return th.Hold == model.HoldNone && !th.Archived && !th.Draft && th.LastActive == s.Now
	}
	message := func(t model.ThreadID, p model.ParticipantID) bool {
		d := s.Deliveries[in.Delivery]
		return d.Thread == t && d.To == p && d.Kind == model.DPerson && d.Steer == in.Steer && goesOn(t)
	}
	th := func() model.Thread { return s.Threads[in.Thread] }
	switch in.Cmd {
	case model.CSend:
		if in.Part == model.NoPart {
			return message(in.Thread, old.Threads[in.Thread].Address)
		}
		t := s.Parts[in.Part].Thread
		return message(t, in.Part) && s.Threads[t].Address == in.Part // the next message goes to them too
	case model.CSendNow:
		was, d := old.Deliveries[in.Delivery], s.Deliveries[in.Delivery]
		return d.Steer && next(in.Delivery) && goesOn(d.Thread) && (d.Resends > was.Resends) == (was.State == model.DHeld)
	case model.CCancel:
		return s.Deliveries[in.Delivery].State == model.DCanceled
	case model.CMove:
		return in.Index != 0 || next(in.Delivery)
	case model.CUpdate:
		has := func(f model.Fields) bool { return in.Fields&f != 0 }
		was := old.Threads[in.Thread]
		return th().Title == pick(has(model.FieldTitle), in.Text, was.Title) && th().Pinned == pick(has(model.FieldPin), in.Pin, was.Pinned) &&
			th().Archived == pick(has(model.FieldArchive), in.Archive, was.Archived)
	case model.CDelete:
		for t, th := range s.Threads {
			if inTree(s, model.ThreadID(t), in.Thread) && !old.Threads[t].Deleted && !gone(s, th) {
				return false
			}
		}
	case model.CPartAdd:
		p := s.Parts[len(s.Parts)-1]
		return len(s.Parts) == len(old.Parts)+1 && p.Thread == in.Thread && p.Instance == in.Instance && int(th().Address) == len(old.Parts)
	case model.CPartRelease:
		return sent(func(e model.Effect) bool {
			return e.Kind == model.ERelease && e.Part == in.Part && e.Why == model.WhyPerson
		})
	case model.CAnswer:
		answer := pick(stopsBy(old, in), model.Cancelled, in.Text)
		return s.Requests[in.Request].Answer == answer &&
			sent(func(e model.Effect) bool { return e.Kind == model.ERespond && e.Request == in.Request })
	case model.CItemStop:
		return sent(func(e model.Effect) bool { return e.Kind == model.EStopTask && e.Item == in.Item })
	case model.CSpawn:
		child := s.Threads[in.Thread]
		return child.By == in.Part && isNew(s, child, in, s.Threads[s.Parts[in.Part].Thread].Project)
	case model.CCreate, model.CFork, model.CImport:
		project, title, o := in.Project, in.Text, model.Origin{}
		var log []model.TurnID
		switch in.Cmd {
		case model.CImport:
			title, o = "", model.Origin{Kind: model.OriginImport, From: model.NoPart, Key: in.Text}
		case model.CFork:
			tu := findTurn(s, in.Turn)
			from := old.Threads[tu.Thread]
			project, log = from.Project, from.Log[:slices.Index(from.Log, in.Turn)+1]
			o = model.Origin{Kind: model.OriginFork, From: tu.Part, At: in.Turn}
		}
		o.Via = th().Origin.Via // how the session gets its history is for the open to say
		return isNew(s, th(), in, project) && th().Title == title && slices.Equal(th().Log, log) && th().Origin == o &&
			th().Draft == (in.Cmd == model.CCreate && in.Delivery == 0) && (in.Delivery == 0 || message(in.Thread, th().Address))
	case model.CProjectAdd, model.CProjectUpdate:
		p := s.Projects[in.Project]
		return p.Exists && p.Name == in.Text && p.Path == in.Path
	case model.CProjectRemove:
		for t, th := range s.Threads {
			if th.Exists && th.Project == in.Project && !old.Threads[t].Deleted && !gone(s, th) {
				return false
			}
		}
		return !s.Projects[in.Project].Exists
	case model.CInstanceAdd, model.CInstanceUpdate:
		return s.Instances[in.Instance].Exists && s.Instances[in.Instance].Settings == in.Text
	case model.CInstanceRemove:
		return !s.Instances[in.Instance].Exists
	}
	return true
}

// isNew reports whether th is a new thread as in asks, in project, with its one agent.
func isNew(s *k.State, th model.Thread, in model.Input, project model.ProjectID) bool {
	return th.Exists && (th.By == model.NoPart) == (th.Parent == model.NoThread) && th.Project == project && th.LastActive == s.Now && len(th.Parts) == 1 && th.Address == th.Parts[0] &&
		s.Parts[th.Address].Instance == in.Instance
}

// imported reports whether some agent still has the native session in imports.
func imported(s *k.State, in model.Input) bool {
	return slices.ContainsFunc(s.Threads, func(th model.Thread) bool {
		if th.Origin.Kind != model.OriginImport || th.Origin.Key != in.Text {
			return false
		}
		p := s.Parts[th.Parts[0]]
		return p.Instance == in.Instance && (p.Session != model.SNone || !th.Deleted)
	})
}

// gone reports whether th is deleted, and no message waits in it.
func gone(s *k.State, th model.Thread) bool {
	return th.Deleted && th.Archived && !th.Owes && !slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool { return !sent(s, d) })
}

// sent reports whether message d is on its way in: its agent hasn't read it yet.
func sent(s *k.State, d model.DeliveryID) bool { return s.Deliveries[d].State == model.DDispatching }

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
