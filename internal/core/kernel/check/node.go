package check

import (
	"hash/maphash"
	"slices"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Node is one state of the kernel and its world. Nodes share what they don't change: kernel
// states and person records are never written once made, and a queue is only replaced.
type Node struct {
	K, D    *kstate  // the kernel's state, and the disk's: what it last committed
	Live    *k.State // in a walk: K, as one state that took every step
	PK, PD  *person  // the person's record, as of each
	Pending []model.Batch

	Slots      []slotW
	Parts      []partW
	Deliveries []deliveryW
	Responds   []int8 // per request: answers the provider got
	Had        []int8 // per turn: how many of the others' turns its agent had been given (partW.Ctx)
	SpawnLeft  []int8

	FromClient []model.Input
	Script     []model.Input // the config's, then what the person decided to do
	Sent       int
	Acked      []int8 // per command: times it was acknowledged as applied

	NextTurn  model.TurnID
	NextItem  model.ItemID
	NextReq   model.RequestID
	NextValue int            // makes every setting and title a new one
	NextChild model.ThreadID // the thread ID the daemon gives the next spawn call
	Left      Budget

	Violations []string // found while the world acted
	Segs       []Seg    // Config.Journal only
	Journaled  int      // the last segment's inputs committed so far
}

// kstate is a kernel state with its fingerprint, and when it asked to be woken.
type kstate struct {
	k.State
	key  uint64
	wake int64
}

// slotW is a process slot in the world.
type slotW struct {
	ToWorld  []model.Effect
	ToKernel []model.Input // the adapter's ordered stream
	FromSup  []model.Input // the supervisor's process notices: a separate source
	FromMCP  []model.Input // agents' tool calls
	Gen      model.Gen
	Alive    bool
	Hung     bool      // answers nothing; only a kill ends it
	Forced   model.Gen // the latest generation a committed Force stop named
	Released model.Gen // the generation whose release already ended its per-session process
}

// partW is a participant's session in the world, and its agent's own record.
type partW struct {
	sessW
	Rec recW
	Ctx []model.TurnID // the thread's turns its provider was given, in order
	// LostAt is the thread's log length when its provider last opened a session after losing
	// one (NoResume, Gone): its own turns before it are gone, and are handed over.
	LostAt int
	Made   bool // it has had a session
	Key    int  // which of the sessions opened for it this is, counting from 1
}

// sessW is what ends with a session.
type sessW struct {
	Open     bool
	Turn     model.TurnID
	Hung     bool         // this turn ignores interrupt
	Stale    bool         // a turn ran on this session outside maiD since it opened
	Told     bool         // maiD knows this session has what its thread lacks: a stale rejection said so
	Unread   []heard      // the Prompts its running turn hasn't read yet: an agent reads between two steps
	Item     model.ItemID // the running item that isn't a task, and the turn it began in
	ItemTurn model.TurnID
	Tasks    []taskW
	Reqs     []reqW
	// Interrupted: an interrupt came while the turn waited on its requests; it ends once they are
	// answered.
	Interrupted bool
	Settings    []model.Setting // what the session has
	// Fresh: the provider couldn't fork this participant's source, so the session that opens
	// next is new, without what a fork maiD lost in a crash was given.
	Fresh bool
	// Lost: the provider can't reopen its session, or no longer has it, so the next one is empty.
	Lost bool
}

type taskW struct {
	Item   model.ItemID
	Serves bool // it ends only when stopped, as a dev server does
}

type reqW struct {
	ID   model.RequestID
	Turn model.TurnID // the turn that waits on it, or 0
}

// asks reports whether the running turn waits on a request, so it can't end.
func (w *sessW) asks() bool {
	return w.Turn != 0 && slices.ContainsFunc(w.Reqs, func(r reqW) bool { return r.Turn == w.Turn })
}

// closes takes request id off w, if it is there.
func (w *sessW) closes(id model.RequestID) bool {
	n := len(w.Reqs)
	w.Reqs = slices.DeleteFunc(slices.Clone(w.Reqs), func(r reqW) bool { return r.ID == id })
	return len(w.Reqs) < n
}

func (w *sessW) runs(task model.ItemID) bool {
	return slices.ContainsFunc(w.Tasks, func(t taskW) bool { return t.Item == task })
}

// recW is the agent's own record of a session's last turn (Claude Code's session file, Codex's
// rollout): it survives the process.
type recW struct {
	Turn     model.TurnID
	Delivery model.DeliveryID // the message that started it
	Done     bool
	Self     bool // the provider started it by itself
	Title    string
}

type deliveryW struct {
	Taken   int8 // times the provider took it
	Key     int  // the session that took it last (partW.Key)
	Resends int8 // times a person approved sending it again, as committed
}

// has reports whether p's agent has message d in the session it would open now.
func (n *Node) has(p model.ParticipantID, d model.DeliveryID) bool {
	return n.Deliveries[d].Taken > 0 && n.Deliveries[d].Key == n.Parts[p].Key
}

const (
	cloneSlots uint8 = 1 << iota
	cloneParts
	cloneDeliveries
	cloneRest
	cloneAll = cloneSlots | cloneParts | cloneDeliveries | cloneRest
)

func (n *Node) clone(mask uint8) *Node {
	m := *n
	m.Pending = slices.Clip(n.Pending)
	if mask&cloneSlots != 0 {
		m.Slots = slices.Clone(n.Slots)
	} else {
		m.Slots = slices.Clip(n.Slots)
	}
	if mask&cloneParts != 0 {
		m.Parts = slices.Clone(n.Parts)
	} else {
		m.Parts = slices.Clip(n.Parts)
	}
	if mask&cloneDeliveries != 0 {
		m.Deliveries = slices.Clone(n.Deliveries)
	} else {
		m.Deliveries = slices.Clip(n.Deliveries)
	}
	if mask&cloneRest != 0 {
		m.Responds = slices.Clone(n.Responds)
		m.Had = slices.Clone(n.Had)
		m.SpawnLeft = slices.Clone(n.SpawnLeft)
		m.Acked = slices.Clone(n.Acked)
		m.Segs = slices.Clone(n.Segs)
	} else {
		m.Responds = slices.Clip(n.Responds)
		m.Had = slices.Clip(n.Had)
		m.SpawnLeft = slices.Clip(n.SpawnLeft)
		m.Acked = slices.Clip(n.Acked)
		m.Segs = slices.Clip(n.Segs)
	}
	m.FromClient = slices.Clip(n.FromClient)
	m.Script = slices.Clip(n.Script)
	m.Violations = slices.Clip(n.Violations)
	return &m
}

// push appends to a queue other nodes may share.
func push[T any](q *[]T, x T) { *q = append(slices.Clip(*q), x) }

func pop[T any](q *[]T) T {
	x := (*q)[0]
	*q = (*q)[1:]
	return x
}

// seed makes this process's fingerprints. States are told apart by 64 bits, as TLC's are: at
// ten million states, two share one with a chance of three in a million, and each run draws
// another seed.
var seed = maphash.MakeSeed()

func newState(s k.State, wake int64) *kstate {
	return &kstate{State: s, key: hash(s.Encode), wake: wake}
}

func (n *Node) encode(e *model.Enc) {
	for _, k := range []uint64{n.K.key, n.D.key, n.PK.key(), n.PD.key()} {
		e.I64(int64(k))
	}
	e.I(len(n.Pending))
	for _, b := range n.Pending {
		e.Batch(b)
	}
	inputs := func(q []model.Input) {
		e.I(len(q))
		for _, in := range q {
			e.Input(in)
		}
	}
	for i := range n.Slots {
		s := &n.Slots[i]
		e.I(len(s.ToWorld))
		for _, x := range s.ToWorld {
			e.Effect(x)
		}
		inputs(s.ToKernel)
		inputs(s.FromSup)
		inputs(s.FromMCP)
		e.I(int(s.Gen))
		e.Bool(s.Alive)
		e.Bool(s.Hung)
		e.I(int(s.Forced))
		e.I(int(s.Released))
	}
	for i := range n.Parts {
		p := &n.Parts[i]
		for _, b := range [...]bool{p.Open, p.Hung, p.Stale, p.Told, p.Interrupted, p.Fresh, p.Lost, p.Made, p.Rec.Done, p.Rec.Self} {
			e.Bool(b)
		}
		for _, x := range [...]int{int(p.Turn), int(p.Item), int(p.ItemTurn), int(p.Rec.Turn), int(p.Rec.Delivery), p.LostAt, p.Key, len(p.Ctx)} {
			e.I(x)
		}
		e.I(len(p.Unread))
		for _, x := range p.Unread {
			e.I(int(x.ID))
		}
		e.I(len(p.Tasks))
		for _, t := range p.Tasks {
			e.I(int(t.Item))
			e.Bool(t.Serves)
		}
		e.I(len(p.Reqs))
		for _, r := range p.Reqs {
			e.I(int(r.ID))
			e.I(int(r.Turn))
		}
		e.Settings(p.Settings)
		e.S(p.Rec.Title)
		for _, id := range p.Ctx {
			e.I(int(id))
		}
	}
	e.I(len(n.Deliveries))
	for _, d := range n.Deliveries {
		e.I(int(d.Taken))
		e.I(d.Key)
		e.I(int(d.Resends))
	}
	small(e, n.Responds)
	small(e, n.Had)
	small(e, n.SpawnLeft)
	small(e, n.Acked)
	inputs(n.FromClient)
	inputs(n.Script[min(len(n.Script), n.scripted()):])
	small(e, []int{n.Sent, int(n.NextTurn), int(n.NextItem), int(n.NextReq), n.NextValue, int(n.NextChild)})
	small(e, n.Left[:])
}

// scripted is where the part of the script that tells nodes apart starts: with no resend left,
// only what is still to be sent.
func (n *Node) scripted() int {
	if n.Left[Retries] > 0 || n.Left[Crashes] > 0 {
		return 0
	}
	return n.Sent
}

func small[T ~int | ~int8](e *model.Enc, xs []T) {
	e.I(len(xs))
	for _, x := range xs {
		e.I(int(x))
	}
}

// Initial is c's first state, with nothing in motion.
func Initial(c *Config) *Node {
	s := k.New(c.Threads, 0, 1, c.Shared)
	s.IdleAfter, s.WarmMax = c.IdleAfter, c.WarmMax
	s.MaxDepth, s.MaxRunning = c.MaxDepth, c.MaxRunning
	if c.Mixed {
		scope := model.ScopeInstance
		if c.Shared {
			scope = model.ScopeSession
		}
		s.Step(model.Input{Client: 1, Seq: 1, Cmd: model.CInstanceAdd, Instance: 1, Scope: scope})
	}
	for _, t := range c.Extra {
		s.AddPart(t, c.instance(1))
	}
	start := newState(s.Clone(), 0)
	n := &Node{K: start, D: start, Script: c.Script, Left: c.Budget, NextChild: model.ThreadID(len(s.Threads))}
	for range c.Spawns {
		n.SpawnLeft = append(n.SpawnLeft, 1)
	}
	if c.Journal {
		n.Segs = []Seg{{Snapshot: s.Clone()}}
	}
	pk := &person{}
	pk.fit(&start.State)
	n.PK, n.PD = pk, pk
	n.fit()
	return n
}

// fit grows the world's records to the kernel's threads, participants and process slots.
func (n *Node) fit() {
	grow(&n.Slots, len(n.K.Procs))
	grow(&n.Parts, len(n.K.Parts))
	grow(&n.Deliveries, len(n.K.Deliveries))
	grow(&n.Responds, len(n.K.Requests))
}

func grow[T any](s *[]T, n int) {
	if len(*s) < n {
		*s = append(slices.Clip(*s), make([]T, n-len(*s))...)
	}
}

// at returns &(*s)[i], growing the slice.
func at[T any, I ~int](s *[]T, i I) *T {
	grow(s, int(i)+1)
	return &(*s)[i]
}

func (n *Node) slot(p model.ParticipantID) *slotW { return &n.Slots[n.K.Parts[p].Slot] }
