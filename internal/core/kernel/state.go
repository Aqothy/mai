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
	Threads    []model.Thread
	Parts      []model.Participant
	Deliveries []model.Delivery // index is the delivery ID; 0 unused
	Turns      []model.Turn
	Procs      []model.Proc
	Inflight   []model.Effect
	Clients    []model.Client
	Spawns     []model.Spawn
	NextEffect model.EffectID
	Shared     bool // one process for every session (Codex app-server); else one per session (Claude Code)
	V1Stop     bool // today's rule: Stop interrupts what runs at that instant, and nothing later
	Resumable  bool // the provider can reopen a released session (resume, load)
	NoHistory  bool // the agent can't show its history (ACP v1): a cut can't be checked
	Steer      bool // the agent takes a message into its running turn (Claude Code, Codex)
	IdleAfter  int  // release an unwatched idle session after this many ticks; 0 = never
	WarmMax    int  // quiet sessions no client shows kept open at most; 0 = no bound
	// ContinueWithin: a cut older than this many ticks isn't continued by itself (Claude's
	// app uses 24 hours); 0 = no limit.
	ContinueWithin int
	// The tree's ceilings, 0 = none: how many levels below its root a thread may spawn into,
	// how many turns agents started may run in a tree at once, and how many turns agents may
	// start one after another without a person.
	MaxDepth, MaxRunning, HopLimit int
	Now                            int       // ticks so far
	Rev                            model.Rev // the last revision assigned

	dirty dirty // during a step only
	undo  undo  // the last step's pre-images
}

// New makes a state with the given root threads, each with one participant (participant i
// on thread i), client-made delivery IDs 1..deliveries, and clients.
func New(threads, deliveries, clients int, shared bool) State {
	s := State{
		Deliveries: make([]model.Delivery, deliveries+1),
		Clients:    make([]model.Client, clients),
		Shared:     shared,
	}
	if shared {
		s.Procs = make([]model.Proc, 1)
	}
	for t := range model.ThreadID(threads) {
		s.Threads = append(s.Threads, model.Thread{Exists: true, Parent: model.NoThread, By: model.NoPart})
		s.AddPart(t)
	}
	return s
}

// AddPart adds a participant to t, with a process slot of its own unless processes are shared.
func (s *State) AddPart(t model.ThreadID) model.ParticipantID {
	p := model.ParticipantID(len(s.Parts))
	s.Parts = append(s.Parts, model.Participant{Thread: t})
	s.thread(t).Parts = append(s.Threads[t].Parts, p)
	if !s.Shared {
		s.Procs = append(s.Procs, model.Proc{})
	}
	return p
}

// Clone returns a deep copy; the checker branches on it.
func (s State) Clone() State {
	c := s
	c.Threads = make([]model.Thread, len(s.Threads))
	for i, th := range s.Threads {
		th.Parts = slices.Clone(th.Parts)
		th.Queue = slices.Clone(th.Queue)
		th.Log = slices.Clone(th.Log)
		c.Threads[i] = th
	}
	c.Parts = slices.Clone(s.Parts)
	c.Deliveries = slices.Clone(s.Deliveries)
	c.Turns = slices.Clone(s.Turns)
	c.Procs = slices.Clone(s.Procs)
	c.Inflight = slices.Clone(s.Inflight)
	c.Clients = slices.Clone(s.Clients)
	c.Spawns = slices.Clone(s.Spawns)
	c.undo = undo{}
	return c
}
