package check

import (
	"fmt"

	k "github.com/Aqothy/maiD/internal/core/kernel"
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
	warm := 0
	for _, th := range n.D.Threads {
		if th.Exists && !th.Open && th.Session == k.SLive && th.Hold != k.HoldFrozen && c.Resumable &&
			th.Running == 0 && len(th.Queue) == 0 && th.Tasks == 0 && th.Cut == k.CutNone {
			warm++
		}
	}
	if c.WarmMax > 0 && warm > c.WarmMax {
		return fmt.Errorf("%d quiet sessions no client shows stay open, more than the warm set's %d", warm, c.WarmMax)
	}
	for i, th := range n.D.Threads {
		t := k.ThreadID(i)
		if !th.Exists {
			continue
		}
		if th.Running != n.WSess[t].Turn {
			return fmt.Errorf("thread %d: kernel says turn %d runs, provider says %d", t, th.Running, n.WSess[t].Turn)
		}
		if n.PK.Stop[t] && (th.Running != 0 || n.WSess[t].Turn != 0) {
			return fmt.Errorf("thread %d is stopped but a turn still runs (kernel %d, provider %d)",
				t, th.Running, n.WSess[t].Turn)
		}
		// A hung agent nobody stopped blocks its own queue until someone does.
		wp := n.WProcs[c.slot(t)]
		hung := n.WSess[t].Hung && n.WSess[t].Turn != 0 || wp.Alive && wp.Hung
		if hung {
			continue
		}
		if th.Owes {
			return fmt.Errorf("t%d settled but never replied to its parent", t)
		}
		if n.PK.Archived[t] && th.Session == k.SLive && th.Running == 0 && len(th.Queue) == 0 && th.Tasks == 0 &&
			th.Cut == k.CutNone && th.Hold != k.HoldFrozen {
			return fmt.Errorf("archived t%d keeps its quiet session open", t)
		}
		if len(th.Queue) > 0 && n.D.Deliveries[th.Queue[0]].State == k.DUncertain || th.Cut != k.CutNone {
			return fmt.Errorf("thread %d: a cut was never checked (queue %v, cut %d)", t, th.Queue, th.Cut)
		}
		if !mayRepeat(n, t) && th.Seen > 0 {
			if want := others(&n.D, t, th.Seen); fmt.Sprint(want) != fmt.Sprint(n.WCtx[t]) {
				return fmt.Errorf("handoff: t%d's provider has %v, but maiD records it saw %v", t, n.WCtx[t], want)
			}
		}
		if !c.CheckProgress {
			continue
		}
		// Progress, judged by the person's record and the world's, not the kernel's flags.
		stale := c.ContinueWithin > 0 && n.D.Now-n.PK.CutAt[t] >= c.ContinueWithin
		excused := n.PK.Stop[t] || n.PK.MustWait[t] || n.PK.OpenFailed[t] || stale || overHops(c, n, t)
		switch rec := n.WRec[t]; {
		case len(th.Queue) > 0 && !excused:
			// Every message reaches the provider unless the person stopped the thread, or
			// something only they can decide waits for them.
			return fmt.Errorf("thread %d: %v never delivered", t, th.Queue)
		case th.Hold == k.HoldCut && !n.PK.MustWait[t] && !stale,
			th.Hold == k.HoldOpenFailed && !n.PK.OpenFailed[t],
			th.Hold == k.HoldHops && !overHops(c, n, t):
			return fmt.Errorf("thread %d waits for its person (hold %d) with nothing for them to decide", t, th.Hold)
		case rec.Turn != 0 && !rec.Done && !rec.Self && n.WSess[t].Turn == 0 && !excused:
			// Work a cut left unfinished is continued, or shown to the person.
			return fmt.Errorf("thread %d: turn %d was cut and neither continued nor left to its person", t, rec.Turn)
		}
	}
	return nil
}
