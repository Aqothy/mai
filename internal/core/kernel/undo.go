package kernel

import (
	"reflect"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// undo records, during a step, each row before the step first writes it: undoing the step
// restores those rows and drops the rows it added, at the cost of the rows it touched rather
// than the whole state. A thread's slices are never written in place, only replaced or
// appended to, so a shallow copy is its pre-image.
type undo struct {
	on         bool
	instances  saved[model.Instance]
	projects   saved[model.Project]
	threads    saved[model.Thread]
	parts      saved[model.Participant]
	deliveries saved[model.Delivery]
	turns      saved[model.Turn]
	items      saved[model.Item]
	requests   saved[model.Request]
	asking     []model.RequestID
	ops        saved[model.Operation]
	procs      saved[model.Proc]
	clients    saved[model.Client]
	spawns     int
	inflight   []model.Effect
	nextEffect model.EffectID
	now        int
	rev        model.Rev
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
	u.instances.begin(len(s.Instances))
	u.projects.begin(len(s.Projects))
	u.threads.begin(len(s.Threads))
	u.parts.begin(len(s.Parts))
	u.deliveries.begin(len(s.Deliveries))
	u.turns.begin(len(s.Turns))
	u.items.begin(len(s.Items))
	u.requests.begin(len(s.Requests))
	u.ops.begin(len(s.Ops))
	u.asking = s.Asking
	u.procs.begin(len(s.Procs))
	u.clients.begin(len(s.Clients))
	u.spawns, u.inflight, u.nextEffect, u.now, u.rev = len(s.Spawns), s.Inflight, s.NextEffect, s.Now, s.Rev
}

// rollback undoes the step u recorded.
func (s *State) rollback(u *undo) {
	s.turnIdx = nil
	u.instances.restore(&s.Instances)
	u.projects.restore(&s.Projects)
	u.threads.restore(&s.Threads)
	u.parts.restore(&s.Parts)
	u.deliveries.restore(&s.Deliveries)
	u.turns.restore(&s.Turns)
	u.items.restore(&s.Items)
	u.requests.restore(&s.Requests)
	u.ops.restore(&s.Ops)
	s.Asking = u.asking
	u.procs.restore(&s.Procs)
	u.clients.restore(&s.Clients)
	s.Spawns, s.Inflight, s.NextEffect, s.Now, s.Rev = s.Spawns[:u.spawns], u.inflight, u.nextEffect, u.now, u.rev
}

// changes gives every row the step changed or added the next revision, in collection and key
// order, and records each in b.
func (s *State) changes(b *model.Batch) {
	u := &s.undo
	emit := func(row model.Row, keys []int, rev func(int) *model.Rev) {
		for _, k := range keys {
			s.Rev++
			*rev(k) = s.Rev
			op := model.OpPut
			if row == model.RowThread && s.Threads[k].Deleted {
				op = model.OpDelete
			}
			b.Changes = append(b.Changes, model.Change{Rev: s.Rev, Row: row, Key: k, Op: op})
		}
	}
	emit(model.RowThread, changed(&u.threads, s.Threads, sameThread), func(i int) *model.Rev { return &s.Threads[i].Rev })
	emit(model.RowPart, changed(&u.parts, s.Parts, same), func(i int) *model.Rev { return &s.Parts[i].Rev })
	emit(model.RowDelivery, changed(&u.deliveries, s.Deliveries, same), func(i int) *model.Rev { return &s.Deliveries[i].Rev })
	emit(model.RowTurn, changed(&u.turns, s.Turns, same), func(i int) *model.Rev { return &s.Turns[i].Rev })
	emit(model.RowProc, changed(&u.procs, s.Procs, sameProc), func(i int) *model.Rev { return &s.Procs[i].Rev })
	emit(model.RowClient, changed(&u.clients, s.Clients, same), func(i int) *model.Rev { return &s.Clients[i].Rev })
	var spawns []int
	for i := u.spawns; i < len(s.Spawns); i++ {
		spawns = append(spawns, i)
	}
	emit(model.RowSpawn, spawns, func(i int) *model.Rev { return &s.Spawns[i].Rev })
	s.itemChanges(b)
	emit(model.RowRequest, changed(&u.requests, s.Requests, same), func(i int) *model.Rev { return &s.Requests[i].Rev })
	emit(model.RowOperation, changed(&u.ops, s.Ops, same), func(i int) *model.Rev { return &s.Ops[i].Rev })
	emit(model.RowInstance, changed(&u.instances, s.Instances, same), func(i int) *model.Rev { return &s.Instances[i].Rev })
	emit(model.RowProject, changed(&u.projects, s.Projects, same), func(i int) *model.Rev { return &s.Projects[i].Rev })
	b.Rev = s.Rev
}

// changed lists, ascending, the rows whose value differs from their pre-image, and the rows
// the step added.
func changed[T any](l *saved[T], rows []T, same func(a, b *T) bool) []int {
	var keys []int
	for j, i := range l.ids {
		if !same(&l.rows[j], &rows[i]) {
			keys = append(keys, i)
		}
	}
	slices.Sort(keys)
	for i := l.n; i < len(rows) && !mut("changes-miss-added"); i++ {
		keys = append(keys, i)
	}
	return keys
}

// itemChanges records the items the step changed: a put when an item is new or its fields
// changed, and an append from the old length when its text grew.
func (s *State) itemChanges(b *model.Batch) {
	u := &s.undo.items
	keys := slices.Clone(u.ids)
	slices.Sort(keys)
	for i := u.n; i < len(s.Items); i++ {
		keys = append(keys, i)
	}
	for _, k := range keys {
		it := &s.Items[k]
		var pre model.Item
		if k < u.n {
			pre = u.rows[slices.Index(u.ids, k)]
		}
		if !sameFields(&pre, it) {
			s.Rev++
			it.MetaRev, it.Rev = s.Rev, s.Rev
			b.Changes = append(b.Changes, model.Change{Rev: s.Rev, Row: model.RowItem, Key: k})
		}
		if it.Len > pre.Len {
			s.Rev++
			it.Rev = s.Rev
			off := pre.Len
			if mut("append-offset-after") {
				off = it.Len
			}
			b.Changes = append(b.Changes, model.Change{Rev: s.Rev, Row: model.RowItem, Key: k, Op: model.OpAppend, Offset: off})
		}
	}
}

// sameFields compares two versions of an item but for its text.
func sameFields(a, b *model.Item) bool {
	return a.Exists == b.Exists && a.Thread == b.Thread && a.Part == b.Part && a.Turn == b.Turn && a.Kind == b.Kind &&
		a.Status == b.Status && a.Fields == b.Fields
}

func same[T comparable](a, b *T) bool { return *a == *b }

func sameProc(a, b *model.Proc) bool {
	x, y := *a, *b
	if !slices.Equal(x.Parts, y.Parts) {
		return false
	}
	x.Parts, y.Parts = nil, nil
	return reflect.DeepEqual(x, y)
}

// sameThread compares two versions of a thread; a nil slice equals an empty one.
func sameThread(a, b *model.Thread) bool {
	x, y := *a, *b
	if !slices.Equal(x.Parts, y.Parts) || !slices.Equal(x.Queue, y.Queue) || !slices.Equal(x.Log, y.Log) {
		return false
	}
	x.Parts, x.Queue, x.Log = nil, nil, nil
	y.Parts, y.Queue, y.Log = nil, nil, nil
	return reflect.DeepEqual(x, y)
}

// Undone returns a copy of s with its last step undone, as Contained undoes a step that fails
// its self-checks. The checker compares it with the state before the step.
func (s *State) Undone() State {
	c := s.Clone()
	c.rollback(&s.undo)
	return c
}

// The accessors through which a step writes rows, so each is recorded before its first write.

func (s *State) thread(t model.ThreadID) *model.Thread {
	if s.undo.on && !mut("undo-skips-threads") {
		s.undo.threads.save(s.Threads, int(t))
	}
	return &s.Threads[t]
}

func (s *State) part(p model.ParticipantID) *model.Participant {
	if s.undo.on {
		s.undo.parts.save(s.Parts, int(p))
	}
	return &s.Parts[p]
}

func (s *State) delivery(d model.DeliveryID) *model.Delivery {
	if s.undo.on {
		s.undo.deliveries.save(s.Deliveries, int(d))
	}
	return &s.Deliveries[d]
}

func (s *State) proc(slot int) *model.Proc {
	if s.undo.on {
		s.undo.procs.save(s.Procs, slot)
	}
	return &s.Procs[slot]
}

func (s *State) item(i model.ItemID) *model.Item {
	if s.undo.on {
		s.undo.items.save(s.Items, int(i))
	}
	return &s.Items[i]
}

func (s *State) request(r model.RequestID) *model.Request {
	if s.undo.on {
		s.undo.requests.save(s.Requests, int(r))
	}
	return &s.Requests[r]
}

func (s *State) op(o model.OperationID) *model.Operation {
	if s.undo.on {
		s.undo.ops.save(s.Ops, int(o))
	}
	return &s.Ops[o]
}

func (s *State) instance(i model.InstanceID) *model.Instance {
	if s.undo.on {
		s.undo.instances.save(s.Instances, int(i))
	}
	return &s.Instances[i]
}

func (s *State) project(p model.ProjectID) *model.Project {
	if s.undo.on {
		s.undo.projects.save(s.Projects, int(p))
	}
	return &s.Projects[p]
}

func (s *State) client(c int) *model.Client {
	if s.undo.on {
		s.undo.clients.save(s.Clients, c)
	}
	return &s.Clients[c]
}

func (s *State) turn(id model.TurnID) *model.Turn {
	i, ok := s.turnAt(id)
	if !ok {
		return nil
	}
	if s.undo.on {
		s.undo.turns.save(s.Turns, i)
	}
	return &s.Turns[i]
}

// findTurn reads turn id, or nil.
func (s *State) findTurn(id model.TurnID) *model.Turn {
	if i, ok := s.turnAt(id); ok {
		return &s.Turns[i]
	}
	return nil
}

func (s *State) turnAt(id model.TurnID) (int, bool) {
	if s.turnIdx == nil {
		s.turnIdx = make(map[model.TurnID]int, len(s.Turns))
		for i, tu := range s.Turns {
			s.turnIdx[tu.ID] = i
		}
	}
	i, ok := s.turnIdx[id]
	return i, ok
}
