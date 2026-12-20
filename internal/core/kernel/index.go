package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// index holds what steps look up, so no step costs more as rows pile up. It is built from the
// rows when first needed; a copy of the state or an undo drops it, since either changes the
// rows behind it.
type index struct {
	turns       map[model.TurnID]int                   // a turn's ID: its place in Turns
	spawns      map[int]model.ThreadID                 // a spawn's key: its child
	delivers    map[model.ThreadID][]model.DeliveryID  // a thread's deliveries, ascending
	tasks       map[model.ParticipantID][]model.ItemID // a participant's running background tasks, ascending
	turnItems   map[model.TurnID][]model.ItemID        // a running turn's items that hold text segments, ascending
	folderSlots map[[2]int]int                         // (InstanceID, ProjectID) -> Proc slot for ScopeInstanceFolder
	wakeValid   bool
	wake        int64
	// live lists, ascending, every participant that may have a session or work pending, and
	// maybe some that don't. A step adds the participants of each thread it touches and drops
	// the dormant ones at its end. The rules that look across sessions (a shared process's,
	// the warm set, pressure, the idle clock) read it instead of every participant.
	live []model.ParticipantID
}

func (s *State) index() *index {
	if s.idx != nil {
		return s.idx
	}
	x := &index{
		turns:       make(map[model.TurnID]int, len(s.Turns)),
		spawns:      make(map[int]model.ThreadID, len(s.Spawns)),
		delivers:    map[model.ThreadID][]model.DeliveryID{},
		tasks:       map[model.ParticipantID][]model.ItemID{},
		turnItems:   map[model.TurnID][]model.ItemID{},
		folderSlots: map[[2]int]int{},
	}
	for i, tu := range s.Turns {
		x.turns[tu.ID] = i
	}
	for _, sp := range s.Spawns {
		x.spawns[sp.Key] = sp.Child
	}
	for d, dl := range s.Deliveries {
		if dl.State != model.DNone {
			x.delivers[dl.Thread] = append(x.delivers[dl.Thread], model.DeliveryID(d))
		}
	}
	for i, it := range s.Items {
		if !it.Exists {
			continue
		}
		if it.Kind == model.ItemTask && it.Status == model.ItemRunning {
			x.tasks[it.Part] = append(x.tasks[it.Part], model.ItemID(i))
		} else if len(it.Segs) > 0 {
			if idx, ok := x.turns[it.Turn]; ok && s.Turns[idx].Running {
				x.turnItems[it.Turn] = append(x.turnItems[it.Turn], model.ItemID(i))
			}
		}
	}
	for slot, pr := range s.Procs {
		if int(pr.Instance) < len(s.Instances) && s.Instances[pr.Instance].Scope == model.ScopeInstanceFolder {
			x.folderSlots[[2]int{int(pr.Instance), int(pr.Project)}] = slot
		}
	}
	for p := range model.ParticipantID(len(s.Parts)) {
		if !s.dormant(p) {
			x.live = append(x.live, p)
		}
	}
	s.idx = x
	return x
}

// dormant reports whether p has no session and nothing that could start one: no turn, no cut
// to check, no message at its thread's head for it, no operation or shown draft to open it,
// and no Force stop naming it. Nothing a process does concerns a dormant participant.
func (s *State) dormant(p model.ParticipantID) bool {
	pt := s.Parts[p]
	if pt.Session != model.SNone || pt.Running != 0 || pt.Cut != model.CutNone || pt.ForceGen != 0 || s.opening(p) || s.eager(p) {
		return false
	}
	h := s.head(pt.Thread)
	return h == 0 || s.Deliveries[h].To != p
}

// alive adds t's participants to live.
func (s *State) alive(t model.ThreadID) {
	x := s.index()
	for _, p := range s.Threads[t].Parts {
		x.live = insert(x.live, p)
	}
}

// forLive calls fn on every participant cross-session rules read, without allocating.
// Callers must not mutate live inside fn.
func (s *State) forLive(fn func(model.ParticipantID)) {
	if s.dirty.all {
		for p := range model.ParticipantID(len(s.Parts)) {
			fn(p)
		}
		return
	}
	for _, p := range s.index().live {
		fn(p)
	}
}

// liveParts lists the participants a cross-session rule reads: live, or, in a full pass,
// every one (cloned, safe when callers mutate live during iteration).
func (s *State) liveParts() []model.ParticipantID {
	if s.dirty.all {
		all := make([]model.ParticipantID, len(s.Parts))
		for p := range all {
			all[p] = model.ParticipantID(p)
		}
		return all
	}
	return slices.Clone(s.index().live)
}

// active lists the participants on slot a process rule reads when callers may mutate live.
func (s *State) active(slot int) []model.ParticipantID {
	if s.dirty.all {
		return s.onSlot(slot)
	}
	if ps := s.Procs[slot].Parts; len(ps) <= 1 {
		return ps
	}
	var ps []model.ParticipantID
	for _, p := range s.index().live {
		if s.Parts[p].Slot == slot {
			ps = append(ps, p)
		}
	}
	return ps
}

// slotView returns a read-only slice containing every active participant on slot (callers
// filter by s.Parts[p].Slot == slot). It avoids allocating on every step.
func (s *State) slotView(slot int) []model.ParticipantID {
	if s.dirty.all {
		return s.onSlot(slot)
	}
	if ps := s.Procs[slot].Parts; len(ps) <= 1 {
		return ps
	}
	return s.index().live
}

// newDelivery creates delivery d at id, or, if id is 0, at the next ID.
func (s *State) newDelivery(id model.DeliveryID, d model.Delivery) model.DeliveryID {
	if id == 0 {
		id = model.DeliveryID(len(s.Deliveries))
	}
	grow(&s.Deliveries, int(id))
	*s.delivery(id) = d
	if s.Threads[d.Thread].Draft && !mut("draft-stays") {
		s.thread(d.Thread).Draft = false
	}
	x := s.index()
	x.delivers[d.Thread] = insert(x.delivers[d.Thread], id)
	return id
}

// grow extends rows so that index i exists.
func grow[T any](rows *[]T, i int) {
	if n := i + 1 - len(*rows); n > 0 {
		*rows = append(*rows, make([]T, n)...)
	}
}

// subtree lists t and its descendants, ascending.
func (s *State) subtree(t model.ThreadID) []model.ThreadID {
	ts := []model.ThreadID{t}
	for i := 0; i < len(ts); i++ {
		ts = append(ts, s.Threads[ts[i]].Children...)
	}
	slices.Sort(ts)
	return ts
}
