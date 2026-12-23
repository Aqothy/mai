package check

import (
	"fmt"
	"slices"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// goals must hold in every terminal state (nothing enabled): everything asked for happened, or
// waits for the person it needs.
func goals(c *Config, n *Node) error {
	for s, w := range n.Slots {
		if w.Forced > 0 && w.Gen == w.Forced && w.Alive {
			return fmt.Errorf("Force stop never ended slot %d gen %d", s, w.Gen)
		}
		if w.Alive && !w.Hung && !slices.ContainsFunc(n.K.Procs[s].Parts, func(p model.ParticipantID) bool { return n.Parts[p].Open }) {
			return fmt.Errorf("slot %d's process runs with no session on it", s)
		}
	}
	for _, e := range n.K.Inflight {
		// A hung process answers nothing; that is the agent's failure, and Force stop the cure.
		if s := n.Slots[e.Slot]; !s.Alive || !s.Hung || s.Gen != e.Gen {
			return fmt.Errorf("terminal state with effects never answered: %v", n.K.Inflight)
		}
	}
	warm := 0
	for i := range n.D.Parts {
		p := model.ParticipantID(i)
		if !hung(n, n.D.Parts[p].Thread) {
			if err := sessionGoals(c, n, p); err != nil {
				return err
			}
		}
		if !c.NoResume && quiet(&n.D.State, p) && !n.D.Threads[n.D.Parts[p].Thread].Open {
			warm++
		}
	}
	if c.WarmMax > 0 && warm > c.WarmMax {
		return fmt.Errorf("%d quiet sessions no client shows stay open, more than the warm set's %d", warm, c.WarmMax)
	}
	for t := range n.D.Threads {
		if t := model.ThreadID(t); n.D.Threads[t].Exists && !hung(n, t) {
			if err := threadGoals(c, n, t); err != nil {
				return err
			}
		}
	}
	return nil
}

// quiet reports whether p's session is open with nothing in motion, as releasing it needs.
func quiet(s *k.State, p model.ParticipantID) bool {
	pt := s.Parts[p]
	th := s.Threads[pt.Thread]
	return pt.Session == model.SLive && th.Hold != model.HoldFrozen && pt.Running == 0 && pt.Tasks == 0 &&
		pt.Cut == model.CutNone && !pt.Refused &&
		!slices.ContainsFunc(s.Asking, func(r model.RequestID) bool { return s.Requests[r].Part == p }) &&
		!slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool { return s.Deliveries[d].To == p })
}

// sessionGoals: maiD's record of p's session is its provider's, and nothing it should have
// done with the session is left undone.
func sessionGoals(c *Config, n *Node, p model.ParticipantID) error {
	s, w, pk := &n.D.State, &n.Parts[p], n.PK.Parts[p]
	pt := s.Parts[p]
	th, tk := s.Threads[pt.Thread], n.PK.Threads[pt.Thread]
	task := pt.Tasks != 0
	if pt.Running != w.Turn || (pt.Session == model.SLive) != w.Open || task != (w.Task != 0) {
		return fmt.Errorf("p%d: maiD says session %d, turn %d, %d tasks; its provider says open %v, turn %d, task %d",
			p, pt.Session, pt.Running, pt.Tasks, w.Open, w.Turn, w.Task)
	}
	for i, it := range s.Items {
		if it.Part == p && it.Status == model.ItemRunning && i != w.Task {
			return fmt.Errorf("p%d's item %d runs, though its agent ended it", p, i)
		}
	}
	for _, r := range s.Asking {
		if s.Requests[r].Part == p && r != w.Req {
			return fmt.Errorf("p%d's request %d stays open, though its agent waits on %d", p, r, w.Req)
		}
	}
	if w.Req != 0 && s.Requests[w.Req].State == model.ReqClosed {
		return fmt.Errorf("p%d waits on request %d, which maiD closed", p, w.Req)
	}
	if (tk.Stop || tk.Frozen) && w.Turn != 0 {
		return fmt.Errorf("p%d's turn %d still runs in a stopped or frozen thread", p, w.Turn)
	}
	for k, id := range settingIDs {
		shown, pending := setting(pt.Pending, id)
		recorded, _ := setting(pt.Settings, id)
		if !pending {
			shown = recorded
		}
		session, _ := setting(w.Settings, id)
		if want := pk.Want[k].Value; shown != want || w.Open && !tk.Frozen && (session != want || recorded != session) {
			return fmt.Errorf("p%d's %s: wanted %q, maiD shows %q (session has %q, by maiD's record %q)", p, id, want,
				shown, session, recorded)
		}
	}
	if w.Open && !pk.Untold && !th.Deleted && !tk.Frozen && !pt.Removed {
		// Two agents in one thread each name their own session.
		if (pk.Named || len(th.Parts) == 1) && th.Title != w.Rec.Title {
			return fmt.Errorf("t%d is titled %q, but p%d's session is named %q", pt.Thread, th.Title, p, w.Rec.Title)
		}
	}
	if th.Deleted && pt.Session != model.SNone {
		return fmt.Errorf("p%d's session outlives its thread, which its person deleted", p)
	}
	if quiet(s, p) {
		switch {
		case w.Told:
			return fmt.Errorf("p%d's session has turns maiD lacks, and was never reopened", p)
		case tk.Archived || pt.Removed:
			return fmt.Errorf("p%d's quiet session stays open, though its thread is archived or it was removed (%v)", p, pt.Removed)
		case !th.Open && (!c.NoResume || th.Draft) && s.Now-th.LastActive >= c.IdleAfter:
			return fmt.Errorf("p%d's quiet session outlived the idle time with no client showing it", p)
		}
	}
	if pt.Cut != model.CutNone && !tk.Frozen {
		return fmt.Errorf("p%d: a cut was never checked (cut %d)", p, pt.Cut)
	}
	if !mayRepeat(n, p) && pt.Seen > 0 && !tk.Frozen {
		if want := given(s, p, pt.Seen, w.LostAt); !slices.Equal(want, w.Ctx) {
			return fmt.Errorf("handoff: p%d's provider has %v, but maiD records it saw %v", p, w.Ctx, want)
		}
	}
	if r := w.Rec; r.Turn != 0 && !r.Done && !r.Self && w.Turn == 0 && !pt.Removed && !excused(c, n, pt.Thread) &&
		pk.Waived != r.Turn && (int(r.Turn) >= len(n.PK.Turns) || !n.PK.Turns[r.Turn].Stopped) && !n.PK.Deliveries[r.Delivery].Stopped {
		return fmt.Errorf("p%d: turn %d was cut and neither continued nor left to its person", p, r.Turn)
	}
	return nil
}

func threadGoals(c *Config, n *Node, t model.ThreadID) error {
	s, tk := &n.D.State, n.PK.Threads[t]
	th := s.Threads[t]
	switch {
	case (th.Hold == model.HoldFrozen) != tk.Frozen:
		return fmt.Errorf("t%d: hold %d, but frozen is %v", t, th.Hold, tk.Frozen)
	case tk.Frozen && th.Owes:
		return fmt.Errorf("t%d froze, but its parent was never told", t)
	case tk.Frozen:
		return nil // it waits for its rebuild
	case th.Deleted && tk.OpenFailed && pendingOrigin(th) && th.Origin.Kind == model.OriginImport && th.Hold != model.HoldOpenFailed:
		return fmt.Errorf("t%d's import failed, but its hold is %d", t, th.Hold)
	case pendingOrigin(th) && !th.Deleted && !tk.OpenFailed && !tk.Stop && th.Origin.Kind == model.OriginImport:
		return fmt.Errorf("t%d's import never opened", t)
	case th.Draft && th.Open && !th.Archived && th.Hold == model.HoldNone && s.Parts[th.Address].Session != model.SLive && !tk.OpenFailed:
		return fmt.Errorf("t%d's draft is shown, but its session never opened", t)
	case th.Archived != tk.Archived:
		return fmt.Errorf("t%d: archived is %v, want %v", t, th.Archived, tk.Archived)
	case th.Owes && !waits(c, n, t):
		return fmt.Errorf("t%d settled but never replied to its parent", t)
	case len(th.Queue) > 0 && s.Deliveries[th.Queue[0]].State == model.DUncertain:
		return fmt.Errorf("t%d: a cut message was never checked (queue %v)", t, th.Queue)
	case len(th.Queue) > 0 && !excused(c, n, t):
		// Every message reaches the provider unless the person stopped the thread, or something
		// only they can decide waits for them.
		return fmt.Errorf("t%d: %v never delivered", t, th.Queue)
	case th.Hold == model.HoldStopped && !tk.Stop,
		th.Hold == model.HoldCut && !tk.MustWait && !stale(c, n, t),
		th.Hold == model.HoldOpenFailed && !tk.OpenFailed,
		th.Hold == model.HoldHops && !overHops(c, n, t):
		return fmt.Errorf("t%d waits for its person (hold %d) with nothing for them to decide", t, th.Hold)
	}
	return nil
}

func pendingOrigin(th model.Thread) bool {
	return th.Origin.Kind != model.OriginNew && th.Origin.Via == model.ViaPending
}

// excused reports whether t's work may wait, judged by the person's record and the world's,
// not the kernel's flags.
func excused(c *Config, n *Node, t model.ThreadID) bool {
	tk := n.PK.Threads[t]
	return tk.Stop || tk.Frozen || tk.MustWait || tk.OpenFailed || stale(c, n, t) || overHops(c, n, t) || waits(c, n, t)
}

// stale reports whether a cut in t is too old for maiD to continue.
func stale(c *Config, n *Node, t model.ThreadID) bool {
	return slices.ContainsFunc(n.D.Threads[t].Parts, func(p model.ParticipantID) bool {
		return n.D.Now-n.PK.Parts[p].CutAt >= c.ContinueWithin
	})
}

// waits reports whether t may wait for a person to answer or stop an agent: one of its own, or
// one whose turn holds up its tree, by the answer it owes or by MaxRunning.
func waits(c *Config, n *Node, t model.ThreadID) bool {
	for p, w := range n.Parts {
		// A stale session reopens once its task ends, which may take the person.
		stuck := w.Req != 0 || w.Serves && n.K.Parts[p].Stale || w.Hung || n.slot(model.ParticipantID(p)).Alive && n.slot(model.ParticipantID(p)).Hung
		if u := n.K.Parts[p].Thread; stuck && (inTree(&n.K.State, u, t) || c.MaxRunning > 0 && inTree(&n.K.State, u, root(&n.K.State, t))) {
			return true
		}
	}
	return false
}

func root(s *k.State, t model.ThreadID) model.ThreadID {
	for s.Threads[t].Parent != model.NoThread {
		t = s.Threads[t].Parent
	}
	return t
}

// hung reports whether one of t's agents hangs, or its process does: nothing in t moves until
// someone stops it.
func hung(n *Node, t model.ThreadID) bool {
	return slices.ContainsFunc(n.D.Threads[t].Parts, func(p model.ParticipantID) bool {
		w, s := n.Parts[p], n.slot(p)
		return w.Hung && w.Turn != 0 || s.Alive && s.Hung
	})
}

// invariants are checked in every reachable state; the kernel's own (State.Asserts) after
// every step that changes it.
func invariants(c *Config, n *Node) error {
	if len(n.Violations) > 0 {
		return fmt.Errorf("%s", n.Violations[0])
	}
	for d, w := range n.Deliveries {
		if w.Taken > 1+w.Resends {
			return fmt.Errorf("exactly-once: provider took d%d %d times with %d person-approved resends", d, w.Taken, w.Resends)
		}
		if w.Probes > 1+w.Resends {
			return fmt.Errorf("d%d was checked %d times: a cut is checked once", d, w.Probes)
		}
	}
	for r, c := range n.Responds {
		if c > 1 {
			return fmt.Errorf("request %d was answered %d times", r, c)
		}
	}
	if c.MaxDepth > 0 || c.MaxRunning > 0 {
		if err := ceilings(c, n); err != nil {
			return err
		}
	}
	// Handoff: what each provider was given is a prefix of the others' turns in its thread,
	// in order, with nothing skipped and nothing twice (unless a person chose a resend).
	for i := range n.D.Parts {
		p := model.ParticipantID(i)
		w := &n.Parts[p]
		if len(w.Ctx) == 0 {
			continue
		}
		want := given(&n.D.State, p, len(n.D.Threads[n.D.Parts[p].Thread].Log), w.LostAt)
		if (len(w.Ctx) > len(want) || !slices.Equal(w.Ctx, want[:len(w.Ctx)])) && !mayRepeat(n, p) {
			return fmt.Errorf("handoff: p%d was given turns %v, but the turns it lacks are %v", p, w.Ctx, want)
		}
	}
	return nil
}

// ceilings checks the tree's limits.
func ceilings(c *Config, n *Node) error {
	agents := map[model.ThreadID]int{}
	for t, th := range n.D.Threads {
		if !th.Exists {
			continue
		}
		root, depth := model.ThreadID(t), 0
		for ; n.D.Threads[root].Parent != model.NoThread; root = n.D.Threads[root].Parent {
			depth++
		}
		// A person's own spawn has no ceiling; the checker's people make at most one level.
		if c.MaxDepth > 0 && depth > c.MaxDepth && c.Budget[Free] == 0 {
			return fmt.Errorf("t%d is %d levels below its root, past the limit %d", t, depth, c.MaxDepth)
		}
		for _, p := range th.Parts {
			if w := n.Parts[p]; w.Turn != 0 && w.ByAgent {
				agents[root]++
				if c.MaxRunning > 0 && agents[root] > c.MaxRunning {
					return fmt.Errorf("t%d's tree runs %d turns agents started, past the limit %d", root, agents[root], c.MaxRunning)
				}
			}
		}
	}
	return nil
}

// given is the turns of p's thread, up to index hi, that its provider holds only because it
// was given them: other participants' turns, and its own before lost, which a session it
// lost had.
func given(s *k.State, p model.ParticipantID, hi, lost int) []model.TurnID {
	var out []model.TurnID
	for i, id := range s.Threads[s.Parts[p].Thread].Log[:hi] {
		if findTurn(s, id).Part != p || i < lost {
			out = append(out, id)
		}
	}
	return out
}

// mayRepeat reports whether p's handoff context may legitimately repeat: a person sent a
// message again, or the check couldn't confirm one the agent had in fact taken. Repeating
// context is the safe side of not knowing; skipping it would leave the agent without it.
func mayRepeat(n *Node, p model.ParticipantID) bool {
	for d, dl := range n.D.Deliveries {
		unconfirmed := (dl.State == model.DHeld || dl.State == model.DCanceled) && n.Deliveries[d].Taken > 0
		if dl.State != model.DNone && dl.To == p && (n.Deliveries[d].Resends > 0 || unconfirmed) {
			return true
		}
	}
	return false
}
