package kernel

import (
	"slices"
	"strings"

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
	procs      saved[model.Proc]
	clients    saved[model.Client]
	spawns     int
	inflight   []model.Effect
	nextEffect model.EffectID
	now        int64
	rev        model.Rev
	keys       []int // scratch buffer reused across collections in changes()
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
	u.asking = s.Asking
	u.procs.begin(len(s.Procs))
	u.clients.begin(len(s.Clients))
	u.spawns, u.inflight, u.nextEffect, u.now, u.rev = len(s.Spawns), s.Inflight, s.NextEffect, s.Now, s.Rev
}

// rollback undoes the step u recorded.
func (s *State) rollback(u *undo) {
	s.idx = nil
	u.instances.restore(&s.Instances)
	u.projects.restore(&s.Projects)
	u.threads.restore(&s.Threads)
	u.parts.restore(&s.Parts)
	u.deliveries.restore(&s.Deliveries)
	u.turns.restore(&s.Turns)
	u.items.restore(&s.Items)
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
		if cap(keys) > cap(u.keys) {
			u.keys = keys
		}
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
	emit(model.RowThread, changed(u.keys[:0], &u.threads, s.Threads, sameThread, func(th *model.Thread) bool { return th.Exists || th.Deleted }), func(i int) *model.Rev { return &s.Threads[i].Rev })
	emit(model.RowPart, changed(u.keys[:0], &u.parts, s.Parts, samePart, nil), func(i int) *model.Rev { return &s.Parts[i].Rev })
	emit(model.RowDelivery, changed(u.keys[:0], &u.deliveries, s.Deliveries, same, func(d *model.Delivery) bool { return d.State != model.DNone }), func(i int) *model.Rev { return &s.Deliveries[i].Rev })
	emit(model.RowTurn, changed(u.keys[:0], &u.turns, s.Turns, same, nil), func(i int) *model.Rev { return &s.Turns[i].Rev })
	emit(model.RowProc, changed(u.keys[:0], &u.procs, s.Procs, sameProc, nil), func(i int) *model.Rev { return &s.Procs[i].Rev })
	emit(model.RowClient, changed(u.keys[:0], &u.clients, s.Clients, sameClient, func(c *model.Client) bool { return c.LastSeq != 0 || len(c.Results) > 0 }), func(i int) *model.Rev { return &s.Clients[i].Rev })
	spawns := u.keys[:0]
	for i := u.spawns; i < len(s.Spawns); i++ {
		spawns = append(spawns, i)
	}
	u.keys = spawns
	emit(model.RowSpawn, spawns, func(i int) *model.Rev { return &s.Spawns[i].Rev })
	s.itemChanges(b)
	emit(model.RowRequest, changed(u.keys[:0], &u.requests, s.Requests, same, func(r *model.Request) bool { return r.Exists }), func(i int) *model.Rev { return &s.Requests[i].Rev })
	emit(model.RowInstance, changed(u.keys[:0], &u.instances, s.Instances, same, func(in *model.Instance) bool { return in.Exists }), func(i int) *model.Rev { return &s.Instances[i].Rev })
	emit(model.RowProject, changed(u.keys[:0], &u.projects, s.Projects, same, func(p *model.Project) bool { return p.Exists }), func(i int) *model.Rev { return &s.Projects[i].Rev })
	b.Rev = s.Rev
	s.finishReplies(b)
}

// finishReplies stamps the batch's revision onto non-replay replies and the matching entry
// recorded in the client's result window.
func (s *State) finishReplies(b *model.Batch) {
	for i := range b.Replies {
		r := &b.Replies[i]
		if r.Replay || r.Result == model.ROutOfOrder {
			continue
		}
		r.Rev = b.Rev
		if r.Client >= 0 && r.Client < len(s.Clients) {
			rs := s.Clients[r.Client].Results
			if n := len(rs); n > 0 && rs[n-1].Seq == r.Seq {
				rs[n-1].Rev = b.Rev
			}
		}
	}
}

// changed lists, ascending, the rows whose value differs from their pre-image, and the rows
// the step added (skipping sparse empty slots created by grow when present is non-nil).
func changed[T any](keys []int, l *saved[T], rows []T, same func(a, b *T) bool, present func(*T) bool) []int {
	if len(l.ids) == 0 && l.n == len(rows) {
		return nil
	}
	for j, i := range l.ids {
		if !same(&l.rows[j], &rows[i]) {
			keys = append(keys, i)
		}
	}
	if len(keys) > 1 {
		slices.Sort(keys)
	}
	for i := l.n; i < len(rows) && !mut("changes-miss-added"); i++ {
		if present == nil || present(&rows[i]) {
			keys = append(keys, i)
		}
	}
	return keys
}

// itemChanges records the items the step changed: a put when an item is new or its fields
// changed, and an append from the old length when its text grew.
func (s *State) itemChanges(b *model.Batch) {
	u := &s.undo.items
	if len(u.ids) == 0 && u.n == len(s.Items) {
		return
	}
	keys := append(s.undo.keys[:0], u.ids...)
	if len(keys) > 1 {
		slices.Sort(keys)
	}
	for i := u.n; i < len(s.Items); i++ {
		keys = append(keys, i)
	}
	s.undo.keys = keys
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
			var delta string
			if added := it.Segs[min(len(pre.Segs), len(it.Segs)):]; len(added) == 1 {
				delta = added[0]
			} else if len(added) > 1 {
				delta = strings.Join(added, "")
			}
			b.Changes = append(b.Changes, model.Change{Rev: s.Rev, Row: model.RowItem, Key: k, Op: model.OpAppend, Offset: off, Text: delta})
		}
	}
}

// sameFields compares two versions of an item but for its text.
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
		a.Tasks == b.Tasks && a.Stale == b.Stale && a.Refused == b.Refused && a.ForceGen == b.ForceGen &&
		a.Cut == b.Cut && a.CutAt == b.CutAt && a.AutoContinued == b.AutoContinued &&
		a.PendingTitle == b.PendingTitle && a.Rev == b.Rev &&
		slices.Equal(a.Settings, b.Settings) && slices.Equal(a.Pending, b.Pending)
}

// sameThread compares two versions of a thread; Parts, Children and Log are append-only, so
// their lengths suffice in O(1).
func sameThread(a, b *model.Thread) bool {
	return a.Exists == b.Exists && a.Deleted == b.Deleted && a.Draft == b.Draft && a.Title == b.Title &&
		a.Pinned == b.Pinned && a.Project == b.Project && len(a.Parts) == len(b.Parts) && a.Address == b.Address &&
		slices.Equal(a.Queue, b.Queue) && a.Hold == b.Hold && a.Force == b.Force && a.Parent == b.Parent &&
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

func write[T any](s *State, l *saved[T], rows []T, i int) *T {
	if s.undo.on {
		l.save(rows, i)
	}
	return &rows[i]
}

func (s *State) thread(t model.ThreadID) *model.Thread {
	if mut("undo-skips-threads") {
		return &s.Threads[t]
	}
	return write(s, &s.undo.threads, s.Threads, int(t))
}

func (s *State) part(p model.ParticipantID) *model.Participant {
	return write(s, &s.undo.parts, s.Parts, int(p))
}

func (s *State) delivery(d model.DeliveryID) *model.Delivery {
	return write(s, &s.undo.deliveries, s.Deliveries, int(d))
}

func (s *State) proc(slot int) *model.Proc { return write(s, &s.undo.procs, s.Procs, slot) }

func (s *State) item(i model.ItemID) *model.Item { return write(s, &s.undo.items, s.Items, int(i)) }

func (s *State) request(r model.RequestID) *model.Request {
	return write(s, &s.undo.requests, s.Requests, int(r))
}

func (s *State) instance(i model.InstanceID) *model.Instance {
	return write(s, &s.undo.instances, s.Instances, int(i))
}

func (s *State) project(p model.ProjectID) *model.Project {
	return write(s, &s.undo.projects, s.Projects, int(p))
}

func (s *State) client(c int) *model.Client { return write(s, &s.undo.clients, s.Clients, c) }

func (s *State) turn(id model.TurnID) *model.Turn {
	i, ok := s.turnAt(id)
	if !ok {
		return nil
	}
	return write(s, &s.undo.turns, s.Turns, i)
}

// findTurn reads turn id, or nil.
func (s *State) findTurn(id model.TurnID) *model.Turn {
	if i, ok := s.turnAt(id); ok {
		return &s.Turns[i]
	}
	return nil
}

func (s *State) turnAt(id model.TurnID) (int, bool) {
	i, ok := s.index().turns[id]
	return i, ok
}
