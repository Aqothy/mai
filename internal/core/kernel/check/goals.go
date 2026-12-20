package check

import (
	"fmt"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// goals must hold in every terminal state (nothing enabled).
func goals(c *Config, n *Node) error {
	for s, g := range n.ForcedGen {
		if p := n.WProcs[s]; g > 0 && p.Gen == g && p.Alive {
			return fmt.Errorf("Force stop never ended slot %d gen %d", s, g)
		}
	}
	for _, e := range n.K.Inflight {
		// A hung process answers nothing; that is the agent's failure, and Force stop the cure.
		if p := n.WProcs[e.Slot]; !p.Alive || !p.Hung || p.Gen != e.Gen {
			return fmt.Errorf("terminal state with effects never answered: %v", n.K.Inflight)
		}
	}
	// quiet reports whether p's session is open with nothing in motion, as releasing it needs.
	quiet := func(p int) bool {
		pt := n.D.Parts[p]
		th := n.D.Threads[pt.Thread]
		waiting := slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool { return n.D.Deliveries[d].To == model.ParticipantID(p) })
		return th.Exists && pt.Session == model.SLive && th.Hold != model.HoldFrozen && pt.Running == 0 && !waiting &&
			pt.Tasks == 0 && pt.Cut == model.CutNone
	}
	warm := 0
	for p, pt := range n.D.Parts {
		if !c.NoResume && quiet(p) && !n.D.Threads[pt.Thread].Open {
			warm++
		}
	}
	for p, pt := range n.D.Parts {
		th := n.D.Threads[pt.Thread]
		if c.IdleAfter > 0 && quiet(p) && !pt.Refused && !th.Open && (!c.NoResume || th.Draft) &&
			n.D.Now-th.LastActive >= c.IdleAfter && !hung(c, n, pt.Thread) {
			return fmt.Errorf("p%d's quiet session outlived the idle time with no client showing it", p)
		}
	}
	if c.WarmMax > 0 && warm > c.WarmMax {
		return fmt.Errorf("%d quiet sessions no client shows stay open, more than the warm set's %d", warm, c.WarmMax)
	}
	for i, pt := range n.D.Parts {
		p := model.ParticipantID(i)
		t := pt.Thread
		if !n.D.Threads[t].Exists {
			continue
		}
		ws := n.WSess[p]
		for k, id := range settingIDs {
			w := at(&n.PK.Want, p)[k]
			shown, pending := setting(pt.Pending, id)
			recorded, _ := setting(pt.Settings, id)
			if !pending {
				shown = recorded
			}
			session, _ := setting(ws.Settings, id)
			if shown != w.Value || ws.Open && !hung(c, n, t) && (session != w.Value || recorded != session) {
				return fmt.Errorf("p%d's %s: wanted %q, maiD shows %q (session has %q, by maiD's record %q)", p, id, w.Value,
					shown, session, recorded)
			}
		}
		if ws.Open && !hung(c, n, t) && n.D.Threads[t].Title != "" && !n.D.Threads[t].Deleted && n.WRec[p].Title != n.D.Threads[t].Title {
			return fmt.Errorf("p%d's session title is %q, but maiD shows %q", p, n.WRec[p].Title, n.D.Threads[t].Title)
		}
		if pt.Running != ws.Turn {
			return fmt.Errorf("p%d: kernel says turn %d runs, provider says %d", p, pt.Running, ws.Turn)
		}
		if n.PK.Stop[t] && (pt.Running != 0 || ws.Turn != 0) {
			return fmt.Errorf("thread %d is stopped but a turn still runs (kernel %d, provider %d)", t, pt.Running, ws.Turn)
		}
		if wp := n.WProcs[c.slot(p)]; ws.Hung && ws.Turn != 0 || wp.Alive && wp.Hung {
			continue
		}
		if n.PK.Archived[t] && quiet(i) {
			return fmt.Errorf("archived t%d keeps p%d's quiet session open", t, p)
		}
		if pt.Cut != model.CutNone {
			return fmt.Errorf("p%d: a cut was never checked (cut %d)", p, pt.Cut)
		}
		if !mayRepeat(n, p) && pt.Seen > 0 {
			if want := given(&n.D, p, pt.Seen, n.WLost[p]); fmt.Sprint(want) != fmt.Sprint(n.WCtx[p]) {
				return fmt.Errorf("handoff: p%d's provider has %v, but maiD records it saw %v", p, n.WCtx[p], want)
			}
		}
		stale := c.ContinueWithin > 0 && n.D.Now-n.PK.CutAt[p] >= c.ContinueWithin
		excused := n.PK.Stop[t] || n.PK.MustWait[t] || n.PK.OpenFailed[t] || stale || overHops(c, n, t) || asking(n, t) || n.D.Threads[t].Origin.Via == model.ViaPending && n.D.Threads[t].Origin.Kind != model.OriginNew
		if rec := n.WRec[p]; c.CheckProgress && rec.Turn != 0 && !rec.Done && !rec.Self && ws.Turn == 0 &&
			!excused && n.PK.Waived[p] != rec.Turn {
			// Work a cut left unfinished is continued, or shown to the person.
			return fmt.Errorf("p%d: turn %d was cut and neither continued nor left to its person", p, rec.Turn)
		}
	}
	for i, th := range n.D.Threads {
		t := model.ThreadID(i)
		if !th.Exists || hung(c, n, t) {
			continue
		}
		if th.Origin.Kind != model.OriginNew && th.Origin.Via == model.ViaPending && !th.Deleted && !n.PK.OpenFailed[t] {
			return fmt.Errorf("t%d's fork or import never opened", t)
		}
		if th.Draft && th.Open && !th.Archived && th.Hold == model.HoldNone && n.D.Parts[th.Address].Session != model.SLive && !n.PK.OpenFailed[t] {
			return fmt.Errorf("t%d's draft is shown, but its session never opened", t)
		}
		if !th.Deleted && th.Archived != n.PK.Archived[t] {
			return fmt.Errorf("t%d: archived is %v, want %v", t, th.Archived, n.PK.Archived[t])
		}
		if th.Owes && !asking(n, t) {
			return fmt.Errorf("t%d settled but never replied to its parent", t)
		}
		if len(th.Queue) > 0 && n.D.Deliveries[th.Queue[0]].State == model.DUncertain {
			return fmt.Errorf("thread %d: a cut message was never checked (queue %v)", t, th.Queue)
		}
		if !c.CheckProgress {
			continue
		}
		// Progress, judged by the person's record and the world's, not the kernel's flags.
		stale := false
		for _, p := range th.Parts {
			stale = stale || c.ContinueWithin > 0 && n.D.Now-n.PK.CutAt[p] >= c.ContinueWithin
		}
		excused := n.PK.Stop[t] || n.PK.MustWait[t] || n.PK.OpenFailed[t] || stale || overHops(c, n, t) || asking(n, t) || n.D.Threads[t].Origin.Via == model.ViaPending && n.D.Threads[t].Origin.Kind != model.OriginNew
		switch {
		case len(th.Queue) > 0 && !excused:
			// Every message reaches the provider unless the person stopped the thread, or
			// something only they can decide waits for them.
			return fmt.Errorf("thread %d: %v never delivered", t, th.Queue)
		case th.Hold == model.HoldCut && !n.PK.MustWait[t] && !stale,
			th.Hold == model.HoldOpenFailed && !n.PK.OpenFailed[t],
			th.Hold == model.HoldHops && !overHops(c, n, t):
			return fmt.Errorf("thread %d waits for its person (hold %d) with nothing for them to decide", t, th.Hold)
		}
	}
	return nil
}

// asking reports whether one of t's agents waits on its person's answer.
func asking(n *Node, t model.ThreadID) bool {
	return slices.ContainsFunc(n.D.Threads[t].Parts, func(p model.ParticipantID) bool { return n.WSess[p].Req != 0 })
}

// hung reports whether one of t's agents hangs: a hung agent nobody stopped blocks the
// thread's queue until someone does.
func hung(c *Config, n *Node, t model.ThreadID) bool {
	for _, p := range n.D.Threads[t].Parts {
		ws, wp := n.WSess[p], n.WProcs[c.slot(p)]
		if ws.Hung && ws.Turn != 0 || wp.Alive && wp.Hung {
			return true
		}
	}
	return false
}
