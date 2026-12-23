package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// undo records, during a step, each row before the step first writes it: undoing the step
// restores those rows and drops the rows it added, at the cost of the rows it touched rather
// than the whole state. A thread's slices are never written in place, only replaced or
// appended to, so a shallow copy is its pre-image.
type undo struct {
	instances  saved[model.Instance]
	projects   saved[model.Project]
	threads    saved[model.Thread]
	parts      saved[model.Participant]
	deliveries saved[model.Delivery]
	turns      saved[model.Turn]
	items      saved[model.Item]     // a row that isn't Exists: the step made the item
	ended      []model.ParticipantID // whose settled items leave memory once the step has reported them
	forgot     []forgotten
	requests   saved[model.Request]
	asking     []model.RequestID
	procs      saved[model.Proc]
	clients    saved[model.Client]
	spawns     int
	inflight   []model.Effect
	nextEffect model.EffectID
	now        int64
	rev        model.Rev
	keys       []int // reused from row kind to row kind
}

type forgotten struct {
	id model.ItemID
	it *model.Item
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
	u.instances.begin(len(s.Instances))
	u.projects.begin(len(s.Projects))
	u.threads.begin(len(s.Threads))
	u.parts.begin(len(s.Parts))
	u.deliveries.begin(len(s.Deliveries))
	u.turns.begin(len(s.Turns))
	u.items.begin(0)
	clear(u.forgot)
	u.forgot, u.ended = u.forgot[:0], u.ended[:0]
	u.requests.begin(len(s.Requests))
	u.asking = s.Asking
	u.procs.begin(len(s.Procs))
	u.clients.begin(len(s.Clients))
	u.spawns, u.inflight, u.nextEffect, u.now, u.rev = len(s.Spawns), s.Inflight, s.NextEffect, s.Now, s.Rev
}

func (s *State) rollback(u *undo) {
	s.idx = nil
	u.instances.restore(&s.Instances)
	u.projects.restore(&s.Projects)
	u.threads.restore(&s.Threads)
	u.parts.restore(&s.Parts)
	u.deliveries.restore(&s.Deliveries)
	u.turns.restore(&s.Turns)
	for _, f := range u.forgot {
		s.Items[f.id] = f.it
	}
	for j, i := range u.items.ids {
		if pre := u.items.rows[j]; pre.Exists {
			*s.Items[model.ItemID(i)] = pre
		} else {
			delete(s.Items, model.ItemID(i))
		}
	}
	u.requests.restore(&s.Requests)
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
		u.keys = keys
		for _, k := range keys {
			s.Rev++
			*rev(k) = s.Rev
			op := model.OpPut
			if row == model.RowThread && s.Threads[k].Deleted ||
				row == model.RowProject && !s.Projects[k].Exists ||
				row == model.RowInstance && !s.Instances[k].Exists {
				op = model.OpDelete
			}
			b.Changes = append(b.Changes, model.Change{Rev: s.Rev, Row: row, Key: k, Op: op})
		}
	}
	emit(model.RowThread, changed(u.keys[:0], &u.threads, s.Threads, sameThread, func(th *model.Thread) bool { return th.Exists }), func(i int) *model.Rev { return &s.Threads[i].Rev })
	emit(model.RowPart, changed(u.keys[:0], &u.parts, s.Parts, samePart, nil), func(i int) *model.Rev { return &s.Parts[i].Rev })
	emit(model.RowDelivery, changed(u.keys[:0], &u.deliveries, s.Deliveries, same, func(d *model.Delivery) bool { return d.State != model.DNone }), func(i int) *model.Rev { return &s.Deliveries[i].Rev })
	emit(model.RowTurn, changed(u.keys[:0], &u.turns, s.Turns, same, nil), func(i int) *model.Rev { return &s.Turns[i].Rev })
	emit(model.RowProc, changed(u.keys[:0], &u.procs, s.Procs, sameProc, nil), func(i int) *model.Rev { return &s.Procs[i].Rev })
	emit(model.RowClient, changed(u.keys[:0], &u.clients, s.Clients, sameClient, func(c *model.Client) bool { return c.LastSeq != 0 }), func(i int) *model.Rev { return &s.Clients[i].Rev })
	spawns := u.keys[:0]
	for i := u.spawns; i < len(s.Spawns); i++ {
		spawns = append(spawns, i)
	}
	emit(model.RowSpawn, spawns, func(i int) *model.Rev { return &s.Spawns[i].Rev })
	s.itemChanges(b)
	emit(model.RowRequest, changed(u.keys[:0], &u.requests, s.Requests, same, func(r *model.Request) bool { return r.Exists }), func(i int) *model.Rev { return &s.Requests[i].Rev })
	emit(model.RowInstance, changed(u.keys[:0], &u.instances, s.Instances, same, func(in *model.Instance) bool { return in.Exists }), func(i int) *model.Rev { return &s.Instances[i].Rev })
	emit(model.RowProject, changed(u.keys[:0], &u.projects, s.Projects, same, func(p *model.Project) bool { return p.Exists }), func(i int) *model.Rev { return &s.Projects[i].Rev })
	b.Rev = s.Rev
	s.finishReplies(b)
}

// finishReplies stamps the batch's revision onto the reply to a command taken now, and onto the
// result just recorded for it.
func (s *State) finishReplies(b *model.Batch) {
	for i := range b.Replies {
		if r := &b.Replies[i]; !r.Replay && r.Result != model.ROutOfOrder {
			r.Rev = b.Rev
			rs := s.Clients[r.Client].Results
			rs[len(rs)-1].Rev = b.Rev
		}
	}
}

// changed lists, ascending, the rows whose value differs from their pre-image, and the rows
// the step added (skipping sparse empty slots created by grow when present is non-nil).
func changed[T any](keys []int, l *saved[T], rows []T, same func(a, b *T) bool, present func(*T) bool) []int {
	if len(l.ids) == 0 && l.n == len(rows) {
		return keys // most collections, on every step
	}
	for j, i := range l.ids {
		if !same(&l.rows[j], &rows[i]) {
			keys = append(keys, i)
		}
	}
	slices.Sort(keys)
	for i := l.n; i < len(rows); i++ {
		if present == nil || present(&rows[i]) {
			keys = append(keys, i)
		}
	}
	return keys
}

// itemChanges records the items the step changed: a put when an item is new or its fields
// changed, and an append from the old length when its text grew. One that settled then leaves
// memory.
func (s *State) itemChanges(b *model.Batch) {
	u := &s.undo.items
	if len(u.ids) == 0 && len(s.undo.ended) == 0 {
		return
	}
	keys := append(s.undo.keys[:0], u.ids...)
	slices.Sort(keys)
	s.undo.keys = keys
	for _, k := range keys {
		it, pre := s.Items[model.ItemID(k)], &u.rows[slices.Index(u.ids, k)]
		if !sameFields(pre, it) {
			s.Rev++
			it.MetaRev, it.Rev = s.Rev, s.Rev
			row := *it
			row.Segs = nil
			b.Changes = append(b.Changes, model.Change{Rev: s.Rev, Row: model.RowItem, Key: k, Item: &row})
		}
		if it.Len > pre.Len {
			s.Rev++
			it.Rev = s.Rev
			var delta string
			if added := it.Segs[min(len(pre.Segs), len(it.Segs)):]; len(added) > 0 {
				delta = added[0] // a step takes one event, so one delta
			}
			b.Changes = append(b.Changes, model.Change{Rev: s.Rev, Row: model.RowItem, Key: k, Op: model.OpAppend, Offset: pre.Len, Text: delta})
		}
	}
	for _, k := range keys {
		if it := s.Items[model.ItemID(k)]; s.settledItem(it) {
			s.undo.ended = append(s.undo.ended, it.Part)
		}
	}
	for _, p := range s.undo.ended {
		s.forget(p)
	}
}

func sameFields(a, b *model.Item) bool {
	return a.Exists == b.Exists && a.Thread == b.Thread && a.Part == b.Part && a.Turn == b.Turn && a.Kind == b.Kind &&
		a.Status == b.Status && a.Fields == b.Fields
}

func same[T comparable](a, b *T) bool { return *a == *b }

func sameClient(a, b *model.Client) bool {
	return a.LastSeq == b.LastSeq && a.Rev == b.Rev && slices.Equal(a.Results, b.Results)
}

func sameProc(a, b *model.Proc) bool {
	return a.Instance == b.Instance && a.Project == b.Project && len(a.Parts) == len(b.Parts) &&
		a.State == b.State && a.Gen == b.Gen && a.KillGen == b.KillGen && a.StopGen == b.StopGen &&
		a.Caps == b.Caps && a.Rev == b.Rev
}

func samePart(a, b *model.Participant) bool {
	return a.Thread == b.Thread && a.Instance == b.Instance && a.Slot == b.Slot && a.Removed == b.Removed &&
		a.Session == b.Session && a.Running == b.Running && a.Seen == b.Seen && a.Lost == b.Lost &&
		a.Tasks == b.Tasks && a.Stale == b.Stale && a.Refused == b.Refused &&
		a.Cut == b.Cut && a.CutAt == b.CutAt && a.AutoContinued == b.AutoContinued &&
		a.PendingTitle == b.PendingTitle && a.SessionTitle == b.SessionTitle && a.Rev == b.Rev &&
		slices.Equal(a.Settings, b.Settings) && slices.Equal(a.Pending, b.Pending)
}

// sameThread compares two versions of a thread; Parts, Children and Log are append-only, so
// their lengths suffice in O(1).
func sameThread(a, b *model.Thread) bool {
	return a.Exists == b.Exists && a.Deleted == b.Deleted && a.Draft == b.Draft && a.Title == b.Title &&
		a.Pinned == b.Pinned && a.Project == b.Project && len(a.Parts) == len(b.Parts) && a.Address == b.Address &&
		slices.Equal(a.Queue, b.Queue) && a.Hold == b.Hold && a.Parent == b.Parent &&
		len(a.Children) == len(b.Children) && a.By == b.By && a.Owes == b.Owes && a.Hops == b.Hops &&
		a.Open == b.Open && a.LastActive == b.LastActive && a.Archived == b.Archived &&
		len(a.Log) == len(b.Log) && a.Origin == b.Origin && a.Rev == b.Rev
}

// Undone returns a copy of s with its last step undone, as Contained undoes a step that fails
// its self-checks. The checker compares it with the state before the step.
func (s *State) Undone() State {
	c := s.Clone()
	c.rollback(&s.undo)
	return c
}

// The accessors through which a step writes rows, so each is recorded before its first write.

func write[T any](l *saved[T], rows []T, i int) *T {
	l.save(rows, i)
	return &rows[i]
}

func (s *State) thread(t model.ThreadID) *model.Thread {
	return write(&s.undo.threads, s.Threads, int(t))
}

func (s *State) part(p model.ParticipantID) *model.Participant {
	return write(&s.undo.parts, s.Parts, int(p))
}

func (s *State) delivery(d model.DeliveryID) *model.Delivery {
	return write(&s.undo.deliveries, s.Deliveries, int(d))
}

func (s *State) proc(slot int) *model.Proc { return write(&s.undo.procs, s.Procs, slot) }

func (s *State) item(i model.ItemID) *model.Item {
	it := s.Items[i]
	if it == nil {
		it = &model.Item{}
		s.Items[i] = it
	}
	if u := &s.undo; !slices.Contains(u.items.ids, int(i)) {
		u.items.ids = append(u.items.ids, int(i))
		u.items.rows = append(u.items.rows, *it)
	}
	return it
}

func (s *State) request(r model.RequestID) *model.Request {
	return write(&s.undo.requests, s.Requests, int(r))
}

func (s *State) instance(i model.InstanceID) *model.Instance {
	return write(&s.undo.instances, s.Instances, int(i))
}

func (s *State) project(p model.ProjectID) *model.Project {
	return write(&s.undo.projects, s.Projects, int(p))
}

func (s *State) client(c int) *model.Client { return write(&s.undo.clients, s.Clients, c) }

func (s *State) turn(id model.TurnID) *model.Turn {
	return write(&s.undo.turns, s.Turns, s.index().turns[id])
}

func (s *State) findTurn(id model.TurnID) *model.Turn {
	if i, ok := s.index().turns[id]; ok {
		return &s.Turns[i]
	}
	return nil
}
