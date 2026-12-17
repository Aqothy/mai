package check

import (
	"fmt"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// invariants are checked in every reachable state; the kernel's own (State.Asserts) after
// every step that changes it.
func invariants(c *Config, n *Node) error {
	if len(n.Violations) > 0 {
		return fmt.Errorf("%s", n.Violations[0])
	}
	for d := 1; d < len(n.Taken); d++ {
		if n.Taken[d] > 1+*at(&n.MaxResends, model.DeliveryID(d)) {
			return fmt.Errorf("exactly-once: provider took d%d %d times with %d person-approved resends",
				d, n.Taken[d], n.MaxResends[d])
		}
	}
	for r, c := range n.Responds {
		if c > 1 {
			return fmt.Errorf("request %d was answered %d times", r, c)
		}
	}
	for d := 1; d < len(n.Probes); d++ {
		if n.Probes[d] > 1+*at(&n.MaxResends, model.DeliveryID(d)) {
			return fmt.Errorf("d%d was checked %d times: a cut is checked once", d, n.Probes[d])
		}
	}
	// The tree's ceilings.
	agents := map[model.ThreadID]int{}
	for t, th := range n.D.Threads {
		if !th.Exists {
			continue
		}
		root, depth := model.ThreadID(t), 0
		for ; n.D.Threads[root].Parent != model.NoThread; root = n.D.Threads[root].Parent {
			depth++
		}
		if c.MaxDepth > 0 && depth > c.MaxDepth {
			return fmt.Errorf("t%d is %d levels below its root, past the limit %d", t, depth, c.MaxDepth)
		}
		for _, p := range th.Parts {
			if ws := n.WSess[p]; ws.Turn != 0 && ws.ByAgent {
				agents[root]++
				if c.MaxRunning > 0 && agents[root] > c.MaxRunning {
					return fmt.Errorf("t%d's tree runs %d turns agents started, past the limit %d", root, agents[root], c.MaxRunning)
				}
			}
		}
	}
	// Handoff: what each provider was given is a prefix of the others' turns in its thread,
	// in order, with nothing skipped and nothing twice (unless a person chose a resend).
	for p := range n.D.Parts {
		got, part := n.WCtx[p], model.ParticipantID(p)
		if mayRepeat(n, part) {
			continue
		}
		want := given(&n.D, part, len(n.D.Threads[n.D.Parts[p].Thread].Log), n.WLost[p])
		for i, id := range got {
			if i >= len(want) || want[i] != id {
				return fmt.Errorf("handoff: p%d was given turns %v, but the turns it lacks are %v", p, got, want)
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
		id := model.DeliveryID(d)
		unconfirmed := (dl.State == model.DHeld || dl.State == model.DCanceled) && *at(&n.Taken, id) > 0
		if dl.State != model.DNone && dl.To == p && (*at(&n.MaxResends, id) > 0 || unconfirmed) {
			return true
		}
	}
	return false
}
