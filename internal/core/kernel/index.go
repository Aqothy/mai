package kernel

import (
	"github.com/Aqothy/maiD/internal/core/model"
)

// index holds what steps look up, so no step costs more as rows pile up. It is built from the
// rows when first needed; a copy of the state or an undo drops it, since either changes the
// rows behind it.
type index struct {
	turns       map[model.TurnID]int                   // a turn's ID: its place in Turns
	spawns      map[int]model.ThreadID                 // a spawn's key: its child
	delivers    map[model.ThreadID][]model.DeliveryID  // a thread's deliveries, ascending
	items       map[model.ParticipantID][]model.ItemID // a participant's items in memory, ascending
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
		items:       map[model.ParticipantID][]model.ItemID{},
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
		x.items[it.Part] = insert(x.items[it.Part], i)
	}
	for slot, pr := range s.Procs {
		if s.Instances[pr.Instance].Scope == model.ScopeInstanceFolder {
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

// dormant reports whether p has no session and wants none, so nothing a process does concerns
// it.
func (s *State) dormant(p model.ParticipantID) bool {
	return s.Parts[p].Session == model.SNone && !s.wants(p)
}

func (s *State) alive(t model.ThreadID) {
	x := s.index()
	for _, p := range s.Threads[t].Parts {
		x.live = insert(x.live, p)
	}
}

// live lists the participants a rule across sessions reads: the index's, or, in a full pass,
// every one. It is read-only: a caller that changes which are live clones it.
func (s *State) live() []model.ParticipantID {
	if !s.dirty.all {
		return s.index().live
	}
	all := make([]model.ParticipantID, len(s.Parts))
	for p := range all {
		all[p] = model.ParticipantID(p)
	}
	return all
}

// onSlot lists the participants a rule about slot's process reads, and perhaps some of other
// slots; read-only, as live is.
func (s *State) onSlot(slot int) []model.ParticipantID {
	if ps := s.Procs[slot].Parts; s.dirty.all || len(ps) <= 1 {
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
	th := s.thread(d.Thread)
	th.Draft, th.LastActive = false, s.Now
	x := s.index()
	x.delivers[d.Thread] = insert(x.delivers[d.Thread], id)
	return id
}

func inRange[I ~int, T any](rows []T, i I) bool { return i >= 0 && int(i) < len(rows) }

func grow[T any](rows *[]T, i int) {
	if n := i + 1 - len(*rows); n > 0 {
		*rows = append(*rows, make([]T, n)...)
	}
}

func (s *State) subtree(t model.ThreadID) []model.ThreadID {
	ts := []model.ThreadID{t}
	for i := 0; i < len(ts); i++ {
		ts = append(ts, s.Threads[ts[i]].Children...)
	}
	return ts
}
