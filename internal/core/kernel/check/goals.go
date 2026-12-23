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
		if w.Alive && w.Hung && !slices.ContainsFunc(n.K.Procs[s].Parts, func(p model.ParticipantID) bool { return !n.K.Threads[n.K.Parts[p].Thread].Deleted }) {
			return fmt.Errorf("slot %d's process hangs, though its person deleted every thread on it", s)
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

// quiet reports whether p's session is open with nothing in motion, as releasing it needs. A
// message in a held thread waits for its person, not for the session.
func quiet(s *k.State, p model.ParticipantID) bool {
	pt := s.Parts[p]
	th := s.Threads[pt.Thread]
	return pt.Session == model.SLive && th.Hold != model.HoldFrozen && pt.Running == 0 && pt.Tasks == 0 && !pt.Refused &&
		!slices.ContainsFunc(s.Asking, func(r model.RequestID) bool { return s.Requests[r].Part == p }) &&
		(th.Sending == 0 || s.Deliveries[th.Sending].To != p) &&
		!slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool { return s.Deliveries[d].To == p && th.Hold == model.HoldNone })
}

// sessionGoals: maiD's record of p's session is its provider's, and nothing it should have
// done with the session is left undone.
func sessionGoals(c *Config, n *Node, p model.ParticipantID) error {
	s, w, pk := &n.D.State, &n.Parts[p], n.PK.Parts[p]
	pt := s.Parts[p]
	th, tk := s.Threads[pt.Thread], n.PK.Threads[pt.Thread]
	if pt.Running != w.Turn || (pt.Session == model.SLive) != w.Open || int(pt.Tasks) != len(w.Tasks) {
		return fmt.Errorf("p%d: maiD says session %d, turn %d, %d tasks; its provider says open %v, turn %d, tasks %v",
			p, pt.Session, pt.Running, pt.Tasks, w.Open, w.Turn, w.Tasks)
	}
	for i, it := range s.Items {
		if it.Part == p && it.Status == model.ItemRunning && !w.runs(i) {
			return fmt.Errorf("p%d's item %d runs, though its agent ended it", p, i)
		}
	}
	for _, r := range s.Asking {
		if s.Requests[r].Part == p && !slices.ContainsFunc(w.Reqs, func(x reqW) bool { return x.ID == r }) {
			return fmt.Errorf("p%d's request %d stays open, though its agent waits on %v", p, r, w.Reqs)
		}
	}
	for _, r := range w.Reqs {
		if s.Requests[r.ID].State == model.ReqClosed {
			return fmt.Errorf("p%d waits on request %d, which maiD closed", p, r.ID)
		}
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
	if tk.Archived && pt.Session == model.SLive && pt.Running == 0 && !pt.Refused {
		return fmt.Errorf("p%d's session stays open, though its thread is archived", p)
	}
	if quiet(s, p) {
		switch {
		case w.Told:
			return fmt.Errorf("p%d's session has turns maiD lacks, and was never reopened", p)
		case pt.Removed:
			return fmt.Errorf("p%d's quiet session stays open, though it was removed", p)
		case !th.Open && (!c.NoResume || th.Draft) && s.Now-th.LastActive >= c.IdleAfter:
			return fmt.Errorf("p%d's quiet session outlived the idle time with no client showing it", p)
		}
	}
	if pt.Seen > 0 && !tk.Frozen && w.Key == pk.Key { // not one maiD never heard of
		want := given(s, p, pt.Seen, w.LostAt)
		if unheard(n, p) == 0 && len(w.Ctx) != len(want) || slices.ContainsFunc(want, func(id model.TurnID) bool { return count(w.Ctx, id) == 0 }) {
			return fmt.Errorf("handoff: p%d's provider has %v, but maiD records it saw %v", p, w.Ctx, want)
		}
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
	case th.Owes && !waits(c, n, t):
		return fmt.Errorf("t%d settled but never replied to its parent", t)
	case len(th.Queue) > 0 && !excused(c, n, t):
		// Every message reaches the provider unless the person stopped the thread, or something
		// only they can decide waits for them.
		return fmt.Errorf("t%d: %v never delivered", t, th.Queue)
	case th.Hold == model.HoldStopped && !tk.Stop,
		th.Hold == model.HoldCut && !tk.MustWait,
		th.Hold == model.HoldOpenFailed && !tk.OpenFailed:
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
	return tk.Stop || tk.Frozen || tk.MustWait || tk.OpenFailed || waits(c, n, t)
}

// waits reports whether t may wait for a person to answer or stop an agent: one of its own, or
// one that owes an answer it waits for.
func waits(c *Config, n *Node, t model.ThreadID) bool {
	for p, w := range n.Parts {
		// A stale session reopens once its task ends, which may take the person.
		serves := slices.ContainsFunc(w.Tasks, func(t taskW) bool { return t.Serves })
		stuck := len(w.Reqs) > 0 || serves && n.K.Parts[p].Stale || w.Hung || n.slot(model.ParticipantID(p)).Alive && n.slot(model.ParticipantID(p)).Hung
		if u := n.K.Parts[p].Thread; stuck && !n.K.Threads[u].Deleted && (inTree(&n.K.State, u, t)) {
			return true
		}
	}
	return false
}

// depth is how many levels t is below its root.
func depth(s *k.State, t model.ThreadID) int {
	d := 0
	for ; s.Threads[t].Parent != model.NoThread; t = s.Threads[t].Parent {
		d++
	}
	return d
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
	}
	for r, c := range n.Responds {
		if c > 1 {
			return fmt.Errorf("request %d was answered %d times", r, c)
		}
	}
	// A person's own spawn has no ceiling; the checker's people make at most one level.
	if c.MaxDepth > 0 && c.Budget[Free] == 0 {
		for t := range n.D.Threads {
			if d := depth(&n.D.State, model.ThreadID(t)); d > c.MaxDepth {
				return fmt.Errorf("t%d is %d levels below its root, past the limit %d", t, d, c.MaxDepth)
			}
		}
	}
	// Handoff: what each provider was given is a prefix of the others' turns in its thread,
	// in order, with nothing skipped, and nothing twice but what went with a message its agent took
	// unheard.
	for i := range n.D.Parts {
		p := model.ParticipantID(i)
		w := &n.Parts[p]
		if len(w.Ctx) == 0 {
			continue
		}
		want := given(&n.D.State, p, len(n.D.Threads[n.D.Parts[p].Thread].Log), w.LostAt)
		again := unheard(n, p)
		if again == 0 && (len(w.Ctx) > len(want) || !slices.Equal(w.Ctx, want[:len(w.Ctx)])) ||
			slices.ContainsFunc(w.Ctx, func(id model.TurnID) bool { return count(w.Ctx, id) > 1+again }) {
			return fmt.Errorf("handoff: p%d was given turns %v, but the turns it lacks are %v", p, w.Ctx, want)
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

// unheard counts the messages p's agent took without maiD hearing of it: a process ended first.
// Each may be sent again, with the same turns: repeating them is the safe side of not knowing.
func unheard(n *Node, p model.ParticipantID) int {
	c := 0
	for d, dl := range n.D.Deliveries {
		if taken := int(n.Deliveries[d].Taken); dl.To == p && taken > 0 {
			c += taken
			if dl.State == model.DAccepted || dl.State == model.DDispatching && dl.Resends == 0 {
				c-- // maiD heard of this time, or is about to
			}
		}
	}
	return c
}

func count(ids []model.TurnID, id model.TurnID) int {
	c := 0
	for _, x := range ids {
		if x == id {
			c++
		}
	}
	return c
}
