package check

import (
	"fmt"

	k "github.com/Aqothy/maiD/internal/core/kernel"
)

// invariants are checked in every reachable state; the kernel's own (State.Asserts) after
// every step that changes it.
func invariants(c *Config, n *Node) error {
	if len(n.Violations) > 0 {
		return fmt.Errorf("%s", n.Violations[0])
	}
	for d := 1; d < len(n.Taken); d++ {
		if n.Taken[d] > 1+*at(&n.MaxResends, k.DeliveryID(d)) {
			return fmt.Errorf("exactly-once: provider took d%d %d times with %d person-approved resends",
				d, n.Taken[d], n.MaxResends[d])
		}
	}
	for d := 1; d < len(n.Probes); d++ {
		if n.Probes[d] > 1+*at(&n.MaxResends, k.DeliveryID(d)) {
			return fmt.Errorf("d%d was checked %d times: a cut is checked once", d, n.Probes[d])
		}
	}
	// The tree's ceilings.
	agents := map[k.ThreadID]int{}
	for t, th := range n.D.Threads {
		if !th.Exists {
			continue
		}
		root, depth := k.ThreadID(t), 0
		for ; n.D.Threads[root].Parent != k.NoThread; root = n.D.Threads[root].Parent {
			depth++
		}
		if c.MaxDepth > 0 && depth > c.MaxDepth {
			return fmt.Errorf("t%d is %d levels below its root, past the limit %d", t, depth, c.MaxDepth)
		}
		if ws := n.WSess[t]; ws.Turn != 0 && ws.ByAgent {
			agents[root]++
			if c.MaxRunning > 0 && agents[root] > c.MaxRunning {
				return fmt.Errorf("t%d's tree runs %d turns agents started, past the limit %d", root, agents[root], c.MaxRunning)
			}
		}
	}
	// Handoff: what each provider was given is a prefix of the others' turns in its chat,
	// in order, with nothing skipped and nothing twice (unless a person chose a resend).
	for t, got := range n.WCtx {
		if mayRepeat(n, k.ThreadID(t)) {
			continue
		}
		want := others(&n.D, k.ThreadID(t), len(n.D.Chats[n.D.Threads[t].Chat]))
		for i, id := range got {
			if i >= len(want) || want[i] != id {
				return fmt.Errorf("handoff: t%d was given turns %v, but its chat's other turns are %v", t, got, want)
			}
		}
	}
	return nil
}

// others is the turns of t's chat, up to index hi, made by other participants.
func others(s *k.State, t k.ThreadID, hi int) []k.TurnID {
	var out []k.TurnID
	for _, id := range s.Chats[s.Threads[t].Chat][:hi] {
		if findTurn(s, id).Thread != t {
			out = append(out, id)
		}
	}
	return out
}

// mayRepeat reports whether t's handoff context may legitimately repeat: a person sent a
// message again, or the check couldn't confirm one the agent had in fact taken. Repeating
// context is the safe side of not knowing; skipping it would leave the agent without it.
func mayRepeat(n *Node, t k.ThreadID) bool {
	for d, dl := range n.D.Deliveries {
		id := k.DeliveryID(d)
		unconfirmed := (dl.State == k.DHeld || dl.State == k.DCanceled) && *at(&n.Taken, id) > 0
		if dl.Thread == t && (*at(&n.MaxResends, id) > 0 || unconfirmed) {
			return true
		}
	}
	return false
}
