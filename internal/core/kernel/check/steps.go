package check

import (
	"cmp"
	"fmt"
	"slices"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// stepOK checks what every step must do whatever its input: account for each effect in flight,
// kill what the person or a freeze ended and nothing else, and keep no more sessions than the
// kernel's bounds say; and what the inputs that aren't commands do.
func (n *Node) stepOK(c *Config, old *kstate, in model.Input, b model.Batch) error {
	s := &n.K.State
	if err := n.inflightOK(&old.State, s, in, b); err != nil {
		return err
	}
	if err := n.killsOK(old, in, b); err != nil {
		return err
	}
	if err := n.sessionsOK(c, old, in, b); err != nil {
		return err
	}
	for p, pt := range s.Parts {
		if pt.Stale && pt.Session == model.SNone {
			return fmt.Errorf("p%d has no session, but it is to be reopened", p)
		}
	}
	for t, th := range s.Threads {
		if d := n.unsent(s, th); d != 0 {
			return fmt.Errorf("t%d keeps d%d waiting, though its agent can take it", t, d)
		}
	}
	for _, e := range b.Effects {
		switch th := s.Threads[max(e.Thread, 0)]; {
		case e.Kind == model.EPrompt && th.LastActive != s.Now:
			return fmt.Errorf("t%d is sent a message, but isn't active", e.Thread)
		case e.Kind == model.EOpen && e.Origin.Kind != model.OriginImport && (!th.Draft || !th.Open) &&
			(len(th.Queue) == 0 || s.Deliveries[th.Queue[0]].To != e.Part):
			return fmt.Errorf("p%d's session opens, though nothing waits for it", e.Part)
		case e.Kind == model.ERelease && e.Why == model.WhyPerson && !th.Archived && !s.Parts[e.Part].Removed && in.Cmd != model.CPartRelease:
			return fmt.Errorf("p%d's session is released as its person's wish, which it isn't", e.Part)
		}
	}
	switch in.Kind {
	case model.ICommand:
		if r := b.Replies[0]; r.Result != model.ROK || r.Replay || in.Cmd != model.CSend && in.Cmd != model.CSendNow && in.Cmd != model.CRebuild {
			break
		}
		t := in.Thread
		if in.Cmd != model.CRebuild {
			t = s.Deliveries[in.Delivery].Thread
		}
		for _, p := range s.Threads[t].Parts {
			if s.Parts[p].Refused {
				return fmt.Errorf("p%d's session isn't asked again to close, though its person acted", p)
			}
		}
	case model.IEvent:
		// A task that goes on is work, and so is what keeps a session from its release.
		refused := in.Ev == model.EvFailed && slices.ContainsFunc(old.Inflight, func(e model.Effect) bool { return e.ID == in.Effect && e.Kind == model.ERelease })
		if pt := s.Parts[in.Part]; n.taken(&old.State, in) && in.Ev != model.EvAppend && in.Ev != model.EvItem && pt.Refused != refused {
			return fmt.Errorf("p%d's refused release is on record: %v, after %v", in.Part, pt.Refused, in.Ev)
		}
		if in.Ev == model.EvRejected && !in.Stale && s.Parts[in.Part].Stale && !old.Parts[in.Part].Stale {
			return fmt.Errorf("p%d's session is to be reopened, though nothing changed it", in.Part)
		}
		if t := s.Parts[in.Part].Thread; n.taken(&old.State, in) && (refused || in.Ev == model.EvItem && in.ItemKind == model.ItemTask) && s.Threads[t].LastActive != s.Now {
			return fmt.Errorf("t%d isn't active, though %v says its agent works", t, in.Ev)
		}
	case model.IAgent:
		want := n.agentSpawns(c, &old.State, in)
		if made := len(s.Spawns) > len(old.Spawns); made != want {
			return fmt.Errorf("spawn call %d made a thread: %v, want %v", in.Key, made, want)
		}
		if want && s.Deliveries[s.Threads[in.Thread].Queue[0]].Kind != model.DBrief {
			return fmt.Errorf("the brief of t%d isn't its caller's", in.Thread)
		}
	case model.IView:
		if s.Threads[in.Thread].Open != in.Open || s.Threads[in.Thread].LastActive != s.Now {
			return fmt.Errorf("t%d is shown: %v, but maiD has %v", in.Thread, in.Open, s.Threads[in.Thread].Open)
		}
	case model.IRecovered:
		for t, th := range s.Threads {
			if th.Open {
				return fmt.Errorf("t%d is shown, though no client has reconnected", t)
			}
		}
	}
	return nil
}

// unsent returns a message in th that nothing stands before, or 0: one that may join the turn its
// agent runs, or with none running, the first that isn't a child's answer.
func (n *Node) unsent(s *k.State, th model.Thread) model.DeliveryID {
	if th.Hold != model.HoldNone || th.Sending != 0 {
		return 0
	}
	idle := !slices.ContainsFunc(th.Parts, func(p model.ParticipantID) bool { return s.Parts[p].Running != 0 })
	for _, d := range th.Queue {
		dl, pk := s.Deliveries[d], n.PK.Deliveries[d]
		p, answer := dl.To, dl.Kind == model.DReply
		r := s.Parts[p].Running
		can := s.Parts[p].Session == model.SLive && !s.Parts[p].Stale && takes(s, p) && !n.untold(p)
		joins := r != 0 && s.Procs[s.Parts[p].Slot].Caps.Steer && !findTurn(s, r).Stopping && !n.PK.Turns[r].NoSteer
		switch {
		case !idle && can && joins && (pk.Steer || answer):
			return d
		case idle && (!answer || pk.Now):
			if can {
				return d
			}
			return 0
		}
	}
	return 0
}

// taken reports whether in's process is the one running, so the kernel takes what it says, but for
// a command that fails as it is killed: that says nothing about the provider.
func (n *Node) taken(old *k.State, in model.Input) bool {
	p := old.Procs[in.Slot]
	if in.Kind == model.IEvent && in.Ev == model.EvFailed {
		t := old.Parts[in.Part].Thread
		froze := old.Threads[t].Hold != model.HoldFrozen && n.K.Threads[t].Hold == model.HoldFrozen &&
			old.Instances[p.Instance].Scope == model.ScopeSession
		if p.State == model.PKilling || froze {
			return false
		}
	}
	return in.Gen == p.Gen && p.State >= model.PUp
}

// inflightOK checks that an effect leaves Inflight only by its answer or its process's end, and
// that none goes out while the same one is awaited.
func (n *Node) inflightOK(old, s *k.State, in model.Input, b model.Batch) error {
	want := slices.DeleteFunc(slices.Clone(old.Inflight), func(e model.Effect) bool {
		switch in.Kind {
		case model.IEvent:
			return e.ID == in.Effect && n.taken(old, in)
		case model.IProcStarted:
			return e.Kind == model.EStart && e.Slot == in.Slot
		case model.IProcExited:
			return e.Slot == in.Slot
		case model.IRecovered:
			return true
		}
		return false
	})
	for _, e := range b.Effects {
		if slices.ContainsFunc(want, func(f model.Effect) bool {
			return e.Kind == f.Kind && e.Slot == f.Slot && e.Part == f.Part && e.Turn == f.Turn && e.Delivery == f.Delivery &&
				e.Request == f.Request && e.Kind != model.EStopTask // a person may press stop twice
		}) {
			return fmt.Errorf("%v went out again while its answer is awaited", e.Kind)
		}
		want = append(want, e)
	}
	if !slices.EqualFunc(want, s.Inflight, func(a, b model.Effect) bool { return a.ID == b.ID && a.Kind == b.Kind }) {
		return fmt.Errorf("in flight %v, want %v", s.Inflight, want)
	}
	return nil
}

// awaits reports whether p's thread has something for p's process to do once it is up.
func awaits(s *k.State, p model.ParticipantID) bool {
	pt := s.Parts[p]
	th := s.Threads[pt.Thread]
	if th.Hold == model.HoldNone && len(th.Queue) > 0 && s.Deliveries[th.Queue[0]].To == p {
		return true
	}
	return pt.Session == model.SNone && !th.Deleted &&
		(th.Origin.Kind == model.OriginImport && pendingOrigin(th) && th.Parts[0] == p && th.Hold < model.HoldStopped ||
			th.Draft && th.Open && !th.Archived && th.Hold == model.HoldNone && th.Address == p)
}

// killsOK checks that a process is killed exactly when the person's Force stop, or a freeze of
// the thread it serves alone, covers it, or only threads they deleted have a session on it, or
// they delete one while it starts and no other needs it.
func (n *Node) killsOK(old *kstate, in model.Input, b model.Batch) error {
	for slot, pr := range old.Procs {
		want := pr.State == model.PKilling
		for _, p := range pr.Parts {
			t := old.Parts[p].Thread
			force := in.Kind == model.ICommand && in.Cmd == model.CStop && in.Force && b.Replies[0].Result == model.ROK && !b.Replies[0].Replay &&
				(t == in.Thread || in.Tree && inTree(&old.State, t, in.Thread)) && !old.Threads[t].Deleted
			froze := old.Threads[t].Hold != model.HoldFrozen && n.K.Threads[t].Hold == model.HoldFrozen &&
				old.Instances[pr.Instance].Scope == model.ScopeSession
			// A start is t's if it waits for it, or if nobody does anymore.
			starting := pr.State == model.PStarting && (awaits(&old.State, p) ||
				!slices.ContainsFunc(pr.Parts, func(q model.ParticipantID) bool { return awaits(&old.State, q) }))
			uses := old.Parts[p].Session != model.SNone || starting ||
				slices.ContainsFunc(old.Inflight, func(e model.Effect) bool { return e.Part == p })
			want = want || (force && uses || froze) && pr.State != model.PDown
		}
		now := n.K.Procs[slot]
		starting := now.State == model.PStarting || pr.State == model.PStarting && now.State == model.PKilling
		used, kept := false, false
		for _, p := range now.Parts {
			t := n.K.Parts[p].Thread
			deleted := n.K.Threads[t].Deleted
			if n.K.Parts[p].Session != model.SNone || starting && (deleted && !old.Threads[t].Deleted || awaits(&n.K.State, p)) {
				used, kept = true, kept || !deleted
			}
		}
		want = want || used && !kept
		if now.Gen != pr.Gen || now.State == model.PDown {
			continue // it ended
		}
		if killed := now.State == model.PKilling; killed != want {
			return fmt.Errorf("slot %d gen %d is to be killed: %v, want %v", slot, now.Gen, killed, want)
		}
	}
	return nil
}

// agentSpawns reports whether an agent's spawn call makes a thread: past a limit it is refused, as
// Codex and Claude Code refuse one.
func (n *Node) agentSpawns(c *Config, s *k.State, in model.Input) bool {
	caller := s.Parts[in.Part].Thread
	root := caller
	for s.Threads[root].Parent != model.NoThread {
		root = s.Threads[root].Parent
	}
	working := 0 // agents in the caller's tree whose answer hasn't come
	for t, th := range s.Threads {
		if u := model.ThreadID(t); th.Exists && !th.Deleted && th.Parent != model.NoThread && inTree(s, u, root) &&
			!slices.ContainsFunc(s.Deliveries, func(d model.Delivery) bool { return d.Kind == model.DReply && d.From == u }) {
			working++
		}
	}
	stopped := n.PK.Threads[caller].Stop || n.PK.Threads[caller].Archived || n.PK.Threads[caller].Frozen || s.Procs[in.Slot].State == model.PKilling
	if r := s.Parts[in.Part].Running; r != 0 {
		stopped = stopped || n.PK.Turns[r].Stopped
	} else if d := s.Threads[caller].Sending; d != 0 && s.Deliveries[d].To == in.Part {
		stopped = stopped || n.PK.Deliveries[d].Stopped
	}
	return n.taken(s, in) && !stopped && !s.Threads[caller].Deleted && (c.MaxDepth == 0 || depth(s, caller) < c.MaxDepth) &&
		(c.MaxRunning == 0 || working < c.MaxRunning) &&
		!slices.ContainsFunc(s.Spawns, func(sp model.Spawn) bool { return sp.Key == in.Key }) &&
		(int(in.Thread) >= len(s.Threads) || !s.Threads[in.Thread].Exists) && hasInstance(s, in.Instance)
}

// spare reports whether p's session may be released to save memory: nothing runs in it, waits
// for it or is on its way to it, and it can be opened again or never held anything.
func spare(c *Config, s *k.State, p model.ParticipantID) bool {
	pt := s.Parts[p]
	return quiet(s, p) && takes(s, p) && !pt.PendingTitle && (!c.NoResume || s.Threads[pt.Thread].Draft) &&
		!slices.ContainsFunc(s.Inflight, func(e model.Effect) bool { return e.Part == p })
}

// sessionsOK checks which spare sessions are released: under memory pressure one, past WarmMax
// the ones no client shows, and the idle ones once the time comes, for which the kernel asks to
// be woken.
func (n *Node) sessionsOK(c *Config, old *kstate, in model.Input, b model.Batch) error {
	s := &n.K.State
	var wake int64
	warm := 0
	for i, pt := range s.Parts {
		p, th := model.ParticipantID(i), s.Threads[pt.Thread]
		sp := spare(c, s, p)
		if sp && !th.Open {
			warm++
		}
		if pt.Refused && in.Kind == model.ITick {
			return fmt.Errorf("p%d's refused release isn't tried again", p)
		}
		if th.Hold == model.HoldFrozen && !th.Archived || !pt.Refused && (!sp || th.Open) {
			continue
		}
		if due := th.LastActive + c.IdleAfter; wake == 0 || due < wake {
			wake = due
		}
	}
	if trimmed := slices.ContainsFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.ERelease && e.Why == model.WhyWarm }); trimmed && (c.WarmMax == 0 || warm < c.WarmMax) {
		return fmt.Errorf("the warm set's bound is %d, but it was cut to %d", c.WarmMax, warm)
	}
	if c.WarmMax > 0 && warm > c.WarmMax {
		return fmt.Errorf("%d spare sessions stay open, more than the warm set's %d", warm, c.WarmMax)
	}
	if b.Wake != wake {
		return fmt.Errorf("the kernel asks to be woken at %d, want %d", b.Wake, wake)
	}
	released := map[model.ParticipantID]model.Why{}
	for _, e := range b.Effects {
		if e.Kind == model.ERelease {
			released[e.Part] = e.Why
		}
	}
	// use orders sessions by how much their person would miss them.
	use := func(s *k.State, p model.ParticipantID, open bool) [2]int64 {
		th := s.Threads[s.Parts[p].Thread]
		return [2]int64{int64(pick(open && th.Open, 1, 0)), th.LastActive}
	}
	// Memory pressure leaves a shown draft open: it would open again at once.
	kept := func(p model.ParticipantID, why model.Why) bool {
		th := old.Threads[old.Parts[p].Thread]
		return th.Open && (why == model.WhyWarm || th.Draft)
	}
	for p, why := range released {
		if th := old.Threads[old.Parts[p].Thread]; why == model.WhyIdle && (th.Open || s.Now-th.LastActive < c.IdleAfter) {
			return fmt.Errorf("p%d's session was released as idle, though a client shows it or it was just used", p)
		}
		if why == model.WhyPerson || why == model.WhyStale {
			continue
		}
		if slices.ContainsFunc(s.Threads[s.Parts[p].Thread].Queue, func(d model.DeliveryID) bool {
			return s.Threads[s.Parts[p].Thread].Hold == model.HoldNone && s.Deliveries[d].To == p
		}) {
			return fmt.Errorf("p%d's session was released, though a message waits for it", p)
		}
		if why == model.WhyIdle {
			continue
		}
		for q := range model.ParticipantID(len(old.Parts)) {
			// The step may have used either after the release.
			less := func(s *k.State) bool {
				u, v := use(s, p, why == model.WhyPressure), use(s, q, why == model.WhyPressure)
				return cmp.Or(cmp.Compare(v[0], u[0]), cmp.Compare(v[1], u[1])) < 0
			}
			if spare(c, &old.State, q) && spare(c, s, q) && (why != model.WhyWarm || !s.Threads[s.Parts[q].Thread].Open) && !kept(q, why) &&
				less(s) && less(&old.State) && spare(c, &old.State, p) {
				return fmt.Errorf("p%d's session was released, though p%d's was used less", p, q)
			}
		}
	}
	if in.Kind == model.IPressure {
		could := 0
		for p := range model.ParticipantID(len(old.Parts)) {
			if spare(c, &old.State, p) && !kept(p, model.WhyPressure) {
				could = 1
			}
		}
		if len(released) != could {
			return fmt.Errorf("memory pressure released %d sessions", len(released))
		}
	}
	return nil
}
