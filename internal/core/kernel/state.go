// Package kernel is maiD's deterministic kernel. It covers client
// command sequences, threads and their participants, deliveries, turns, Stop and Force stop,
// crashes and the one automatic Continue, sessions, provider processes with generations, idle
// release, and the orchestration rules on top of them: spawns keyed by the agent's natural
// key, replies when a child settles, and handoff context per participant.
//
// It does no I/O and reads no clock: time comes in as ticks. Step is a pure function of
// (state, input), so the model checker in ./check runs this exact code through every
// interleaving.
package kernel

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

type State struct {
	Instances  []model.Instance
	Projects   []model.Project
	Threads    []model.Thread
	Parts      []model.Participant
	Deliveries []model.Delivery // index is the delivery ID; 0 unused
	Turns      []model.Turn
	Items      []model.Item      // index is the adapter's item ID
	Requests   []model.Request   // index is the adapter's request ID
	Asking     []model.RequestID // requests not yet closed; never written in place
	Procs      []model.Proc
	Inflight   []model.Effect
	Clients    []model.Client
	Spawns     []model.Spawn
	NextEffect model.EffectID
	IdleAfter  int64 // release an unwatched idle session after this many ticks/ms; 0 = never
	WarmMax    int   // quiet sessions no client shows kept open at most; 0 = no bound
	// ContinueWithin: a cut older than this many ticks/ms isn't continued by itself (Claude's
	// app uses 24 hours); 0 = no limit.
	ContinueWithin int64
	// The tree's ceilings, 0 = none: how many levels below its root a thread may spawn into,
	// how many turns agents started may run in a tree at once, and how many turns agents may
	// start one after another without a person.
	MaxDepth, MaxRunning, HopLimit int
	Now                            int64     // wall-clock ms (or ticks in the checker)
	Rev                            model.Rev // the last revision assigned

	dirty dirty  // during a step only
	undo  undo   // the last step's pre-images
	idx   *index // built when first needed
}

// New makes a state with instance 0, hosting sessions in one process if shared and one
// each otherwise, the given root threads, each with one participant on it (participant i on
// thread i), client-made delivery IDs 1..deliveries, and clients.
func New(threads, deliveries, clients int, shared bool) State {
	s := State{
		Deliveries: make([]model.Delivery, deliveries+1),
		Clients:    make([]model.Client, clients),
	}
	scope := model.ScopeSession
	if shared {
		scope = model.ScopeInstance
	}
	s.addInstance(0, scope, "", "")
	for t := range model.ThreadID(threads) {
		s.Threads = append(s.Threads, model.Thread{Exists: true, Parent: model.NoThread, By: model.NoPart,
			Address: model.NoPart, Project: model.NoProject})
		s.AddPart(t, 0)
	}
	return s
}

// AddPart adds a participant on instance inst to t, with a process slot matching the
// instance's scope (per session, per instance, or per instance and folder).
func (s *State) AddPart(t model.ThreadID, inst model.InstanceID) model.ParticipantID {
	p := model.ParticipantID(len(s.Parts))
	slot := s.slotFor(inst, s.Threads[t].Project)
	s.Parts = append(s.Parts, model.Participant{Thread: t, Instance: inst, Slot: slot})
	s.proc(slot).Parts = append(s.Procs[slot].Parts, p)
	th := s.thread(t)
	th.Parts = append(th.Parts, p)
	if th.Address == model.NoPart {
		th.Address = p
	}
	return p
}

func (s *State) slotFor(inst model.InstanceID, proj model.ProjectID) int {
	in := s.Instances[inst]
	switch in.Scope {
	case model.ScopeInstance:
		return in.Slot
	case model.ScopeInstanceFolder:
		key := [2]int{int(inst), int(proj)}
		x := s.index()
		if slot, ok := x.folderSlots[key]; ok {
			return slot
		}
		slot := len(s.Procs)
		s.Procs = append(s.Procs, model.Proc{Instance: inst, Project: proj})
		x.folderSlots[key] = slot
		return slot
	default: // ScopeSession
		slot := len(s.Procs)
		s.Procs = append(s.Procs, model.Proc{Instance: inst, Project: proj})
		return slot
	}
}

func (s *State) addInstance(i model.InstanceID, scope model.Scope, provider, settings string) {
	grow(&s.Instances, int(i))
	in := s.instance(i)
	*in = model.Instance{Exists: true, Provider: provider, Scope: scope, Settings: settings}
	if scope == model.ScopeInstance {
		in.Slot = len(s.Procs)
		s.Procs = append(s.Procs, model.Proc{Instance: i, Project: model.NoProject})
	}
}

// Clone returns a deep copy; the checker branches on it.
func (s State) Clone() State {
	c := s
	c.Threads = make([]model.Thread, len(s.Threads))
	for i, th := range s.Threads {
		th.Parts = slices.Clone(th.Parts)
		th.Queue = slices.Clone(th.Queue)
		th.Children = slices.Clone(th.Children)
		th.Log = slices.Clone(th.Log)
		c.Threads[i] = th
	}
	c.Parts = slices.Clone(s.Parts)
	c.Instances = slices.Clone(s.Instances)
	c.Projects = slices.Clone(s.Projects)
	c.Deliveries = slices.Clone(s.Deliveries)
	c.Turns = slices.Clone(s.Turns)
	c.idx = nil
	c.Items = slices.Clone(s.Items)
	for i := range c.Items {
		c.Items[i].Segs = slices.Clone(c.Items[i].Segs)
	}
	c.Procs = slices.Clone(s.Procs)
	for i := range c.Procs {
		c.Procs[i].Parts = slices.Clone(c.Procs[i].Parts)
	}
	c.Inflight = slices.Clone(s.Inflight)
	c.Requests = slices.Clone(s.Requests)
	c.Asking = slices.Clone(s.Asking)
	c.Clients = slices.Clone(s.Clients)
	for i := range c.Clients {
		c.Clients[i].Results = slices.Clone(c.Clients[i].Results)
	}
	c.Spawns = slices.Clone(s.Spawns)
	c.dirty = dirty{}
	c.undo = undo{}
	return c
}
