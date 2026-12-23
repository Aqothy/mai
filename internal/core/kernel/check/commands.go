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
	t, ok := named(&old.State, in)
	switch {
	case fault:
		want = model.RFrozen
	case !ok:
		want = model.RInvalid
	case t != model.NoThread && old.Threads[t].Hold == model.HoldFrozen && in.Cmd != model.CRebuild && in.Cmd != model.CDelete:
		want = model.RFrozen
	case !valid(&old.State, in):
		want = model.RInvalid
	}
	if got := b.Replies[0].Result; got != want {
		return fmt.Errorf("%v is answered %d, want %d", in.Cmd, got, want)
	}
	if want == model.ROK && !did(&old.State, &n.K.State, in, b) {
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
	case model.CSend, model.CPartRemove, model.CPartRelease, model.CConfig, model.CSpawn:
		if in.Part == model.NoPart {
			break
		}
		if int(in.Part) >= len(s.Parts) || s.Parts[in.Part].Removed {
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
	case model.CStop:
		return t, t >= 0 && int(t) < len(s.Threads) && s.Threads[t].Exists // deleted too: it may still run
	case model.CHandoff, model.CRebuild, model.CUpdate, model.CDelete, model.CPartAdd:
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
	pr := s.Procs[s.Parts[p].Slot]
	return pr.State == model.PUp && pr.KillGen != pr.Gen && pr.StopGen != pr.Gen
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
		return newMessage
	case model.CSendNow, model.CCancel:
		return d.State == model.DQueued || d.State == model.DHeld
	case model.CMove:
		return d.State == model.DQueued
	case model.CRebuild:
		return s.Threads[in.Thread].Hold == model.HoldFrozen
	case model.CSpawn:
		return newThread && hasInstance(s, in.Instance)
	case model.CHandoff:
		return s.Parts[in.Part].Thread == in.Thread && !s.Parts[in.Part].Removed
	case model.CPartAdd:
		return hasInstance(s, in.Instance)
	case model.CPartRelease:
		return open(s, in.Part) && s.Parts[in.Part].Running == 0 && !busy(in.Part)
	case model.CPartRemove:
		// Not the thread's last agent, nor one with work in motion.
		pt := s.Parts[in.Part]
		th := s.Threads[pt.Thread]
		return slices.ContainsFunc(th.Parts, func(q model.ParticipantID) bool { return q != in.Part && !s.Parts[q].Removed }) &&
			pt.Running == 0 && pt.Cut == model.CutNone && (!pendingOrigin(th) || th.Parts[0] != in.Part) &&
			!slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool {
				return s.Deliveries[d].To == in.Part && s.Deliveries[d].State != model.DQueued
			})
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
		return !hasProject(s, in.Project) && (int(in.Project) >= len(s.Projects) || s.Projects[in.Project].Rev == 0)
	case model.CProjectUpdate:
		return hasProject(s, in.Project)
	case model.CProjectRemove:
		return hasProject(s, in.Project) && (in.Force || !slices.ContainsFunc(s.Threads, func(th model.Thread) bool {
			return th.Exists && !th.Deleted && th.Project == in.Project
		}))
	case model.CInstanceAdd:
		return int(in.Instance) >= len(s.Instances)
	case model.CInstanceUpdate:
		return hasInstance(s, in.Instance)
	case model.CInstanceRemove:
		return hasInstance(s, in.Instance) && !slices.ContainsFunc(s.Parts, func(p model.Participant) bool {
			return p.Instance == in.Instance && (p.Session != model.SNone || p.Running != 0 || !p.Removed && there(s, p.Thread))
		})
	}
	return true
}

// did reports whether a command took old to s as it says.
func did(old, s *k.State, in model.Input, b model.Batch) bool {
	sent := func(match func(e model.Effect) bool) bool { return slices.ContainsFunc(b.Effects, match) }
	// next reports whether d is on its way in, or waits ahead of every other queued message
	// (first) or behind them.
	next := func(d model.DeliveryID, first bool) bool {
		q := slices.DeleteFunc(slices.Clone(s.Threads[s.Deliveries[d].Thread].Queue), func(x model.DeliveryID) bool {
			return s.Deliveries[x].State != model.DQueued
		})
		return s.Deliveries[d].State == model.DDispatching || len(q) > 0 && (first && q[0] == d || !first && q[len(q)-1] == d)
	}
	goesOn := func(t model.ThreadID) bool {
		th := s.Threads[t]
		return th.Hold == model.HoldNone && !th.Archived && !th.Draft && th.LastActive == s.Now
	}
	message := func(t model.ThreadID, p model.ParticipantID) bool {
		d := s.Deliveries[in.Delivery]
		return d.Thread == t && d.To == p && d.Kind == model.DPerson && d.Steer == in.Steer && next(in.Delivery, in.Steer) && goesOn(t)
	}
	th := func() model.Thread { return s.Threads[in.Thread] }
	switch in.Cmd {
	case model.CSend:
		if in.Part == model.NoPart {
			return message(in.Thread, old.Threads[in.Thread].Address)
		}
		return message(s.Parts[in.Part].Thread, in.Part)
	case model.CSendNow:
		was, d := old.Deliveries[in.Delivery], s.Deliveries[in.Delivery]
		again := was.State == model.DHeld && was.Held != model.HeldStopped
		return d.Steer && d.Kind != model.DContinue && next(in.Delivery, true) && goesOn(d.Thread) && (d.Resends > was.Resends) == again
	case model.CCancel:
		return s.Deliveries[in.Delivery].State == model.DCanceled
	case model.CMove:
		return in.Index != 0 || next(in.Delivery, true)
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
	case model.CHandoff:
		return th().Address == in.Part
	case model.CPartAdd:
		p := s.Parts[len(s.Parts)-1]
		return len(s.Parts) == len(old.Parts)+1 && p.Thread == in.Thread && p.Instance == in.Instance && th().Address == old.Threads[in.Thread].Address
	case model.CPartRemove:
		t := s.Parts[in.Part].Thread
		for d, was := range old.Deliveries {
			now := s.Deliveries[d]
			if was.Thread == t && was.To == in.Part && (was.State == model.DQueued || was.State == model.DHeld) &&
				(was.Kind == model.DReply) != (now.To == s.Threads[t].Address && now.State != model.DCanceled) {
				return false // its messages go with it, but for an answer, which the next agent takes
			}
		}
		was := old.Threads[t].Address
		return s.Parts[in.Part].Removed && (s.Threads[t].Address != was) == (was == in.Part) && !s.Parts[s.Threads[t].Address].Removed
	case model.CPartRelease:
		return sent(func(e model.Effect) bool {
			return e.Kind == model.ERelease && e.Part == in.Part && e.Why == model.WhyPerson
		})
	case model.CAnswer:
		return s.Requests[in.Request].Answer == in.Text &&
			sent(func(e model.Effect) bool { return e.Kind == model.ERespond && e.Request == in.Request })
	case model.CItemStop:
		return sent(func(e model.Effect) bool { return e.Kind == model.EStopTask && e.Item == in.Item })
	case model.CRebuild:
		return th().Hold != model.HoldFrozen && !slices.ContainsFunc(th().Parts, func(p model.ParticipantID) bool {
			return old.Parts[p].Session == model.SLive && s.Parts[p].Session == model.SLive && !s.Parts[p].Stale
		})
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
		return p.Instance == in.Instance && (p.Session != model.SNone || !p.Removed && !th.Deleted)
	})
}

// gone reports whether th is deleted, and no message waits in it.
func gone(s *k.State, th model.Thread) bool {
	return th.Deleted && th.Archived && !th.Owes && !slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool {
		return s.Deliveries[d].State == model.DQueued
	})
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
