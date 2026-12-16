package kernel

import "slices"

// undo records, during a step, each row before the step first writes it: undoing the step
// restores those rows and drops the rows it added, at the cost of the rows it touched rather
// than the whole state. A thread's slices are never written in place, only replaced or
// appended to, so a shallow copy is its pre-image.
type undo struct {
	on         bool
	threads    saved[Thread]
	parts      saved[Participant]
	deliveries saved[Delivery]
	turns      saved[Turn]
	procs      saved[Proc]
	clients    saved[Client]
	spawns     int
	inflight   []Effect
	nextEffect EffectID
	now        int
}

type saved[T any] struct {
	n    int // the collection's length before the step
	ids  []int
	rows []T
}

func (l *saved[T]) begin(n int) { l.n, l.ids, l.rows = n, l.ids[:0], l.rows[:0] }

// save records rows[i] before its first write in the step; a row the step added has no
// pre-image.
func (l *saved[T]) save(rows []T, i int) {
	if i < l.n && !slices.Contains(l.ids, i) {
		l.ids = append(l.ids, i)
		l.rows = append(l.rows, rows[i])
	}
}

func (l *saved[T]) restore(rows *[]T) {
	*rows = (*rows)[:l.n]
	for j, i := range l.ids {
		(*rows)[i] = l.rows[j]
	}
}

func (s *State) begin() {
	u := &s.undo
	u.on = true
	u.threads.begin(len(s.Threads))
	u.parts.begin(len(s.Parts))
	u.deliveries.begin(len(s.Deliveries))
	u.turns.begin(len(s.Turns))
	u.procs.begin(len(s.Procs))
	u.clients.begin(len(s.Clients))
	u.spawns, u.inflight, u.nextEffect, u.now = len(s.Spawns), s.Inflight, s.NextEffect, s.Now
}

// rollback undoes the step u recorded.
func (s *State) rollback(u *undo) {
	u.threads.restore(&s.Threads)
	u.parts.restore(&s.Parts)
	u.deliveries.restore(&s.Deliveries)
	u.turns.restore(&s.Turns)
	u.procs.restore(&s.Procs)
	u.clients.restore(&s.Clients)
	s.Spawns, s.Inflight, s.NextEffect, s.Now = s.Spawns[:u.spawns], u.inflight, u.nextEffect, u.now
}

// Undone returns a copy of s with its last step undone, as Contained undoes a step that fails
// its self-checks. The checker compares it with the state before the step.
func (s *State) Undone() State {
	c := s.Clone()
	c.rollback(&s.undo)
	return c
}

// The accessors through which a step writes rows, so each is recorded before its first write.

func (s *State) thread(t ThreadID) *Thread {
	if s.undo.on && !mut("undo-skips-threads") {
		s.undo.threads.save(s.Threads, int(t))
	}
	return &s.Threads[t]
}

func (s *State) part(p ParticipantID) *Participant {
	if s.undo.on {
		s.undo.parts.save(s.Parts, int(p))
	}
	return &s.Parts[p]
}

func (s *State) delivery(d DeliveryID) *Delivery {
	if s.undo.on {
		s.undo.deliveries.save(s.Deliveries, int(d))
	}
	return &s.Deliveries[d]
}

func (s *State) proc(slot int) *Proc {
	if s.undo.on {
		s.undo.procs.save(s.Procs, slot)
	}
	return &s.Procs[slot]
}

func (s *State) client(c int) *Client {
	if s.undo.on {
		s.undo.clients.save(s.Clients, c)
	}
	return &s.Clients[c]
}

func (s *State) turn(id TurnID) *Turn {
	for i := range s.Turns {
		if s.Turns[i].ID == id {
			if s.undo.on {
				s.undo.turns.save(s.Turns, i)
			}
			return &s.Turns[i]
		}
	}
	return nil
}
