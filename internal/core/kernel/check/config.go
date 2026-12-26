// Package check explores the kernel together with a simulated world: a client that retries, a
// person who may give any command at any moment, a provider that may hang, refuse, take a
// message and die, or start work by itself, a supervisor, a clock, a disk the
// kernel may run ahead of, steps that fail their self-checks, and daemon crashes at any point.
//
// Every reachable state is checked against the invariants and every terminal state against the
// goals, and the state graph must be acyclic. So the goals hold on every path, with no
// fairness assumption.
package check

import (
	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Budget is how often each thing the kernel doesn't decide may happen on one path.
type Budget [budgets]int8

const (
	Crashes    = iota // the daemon crashes and restarts
	ProcDeaths        // a process dies
	Hangs             // a turn ignores its interrupt
	SelfTurns         // an open session starts a turn by itself
	Retries           // a client resends a command, or an agent a call
	Persons           // the person answers what the client shows: sends a held message, continues a thread, answers a request
	Free              // the person gives any command the client offers (person.go, choices)
	ProcHangs         // a process stops answering at any instant: starting, opening, taking a Prompt
	Fails             // the provider refuses an effect or fails a turn, or a process never starts
	Faults            // a kernel step fails its self-checks, which cuts the sessions of the threads it touched
	Tasks             // a turn starts a background task, which ends by itself or only when stopped
	Ticks             // the clock moves on, alone or with any input
	Outside           // a turn runs on an open session outside maiD (`claude --resume` in a terminal)
	Views             // a client starts or stops showing a thread
	Items             // a running turn starts an item, or an item's text grows
	Requests          // an open session's agent asks its person, and a turn that asked can't end until it is closed; or withdraws it
	Configs           // the person, or an open session's agent, changes a setting
	Titles            // an open session's agent names it
	Gone              // the provider deletes a closed session (Claude Code after 30 days)
	budgets
)

// SpawnCall is an agent's spawn tool call, made while its turn runs.
type SpawnCall struct {
	Caller model.ParticipantID
	Key    int
}

type Config struct {
	Name    string
	Threads int
	// Extra adds a participant to each thread listed, after the threads' first ones: thread
	// t's first participant is t, and Extra[i]'s is Threads+i.
	Extra      []model.ThreadID
	Spawns     []SpawnCall
	Script     []model.Input // the person's commands, in order
	MaxPending int           // kernel steps that may run ahead of the disk (group commit)
	Budget     Budget

	Shared   bool // instance 0 hosts every session in one process
	Mixed    bool // an instance 1 hosts them the other way, and new agents run on either
	Steer    bool // the agent takes a message into its running turn
	Fork     bool // the provider forks a session through a turn
	Gaps     bool // the person's first new thread leaves an ID out, which the next one takes
	Vague    bool // the agent can't tell whether it has a message
	NoResume bool // the provider can't reopen a session (ACP without session/load or session/resume), and has no background tasks

	// The kernel's bounds, as in its State.
	IdleAfter                     int64
	WarmMax, MaxDepth, MaxRunning int

	// Patience is about how many moves a walk makes between two that can wait (Successors): with
	// none, most troubles and commands are spent before anything runs.
	Patience int
	// ActBeforeCommit releases effects as soon as the kernel steps, before the commit.
	// It exists to show that commit-then-act is necessary.
	ActBeforeCommit bool
	// First, if set, leaves out the paths whose first command from Free is of another kind. Every path
	// is in the run of some kind.
	First     string
	MaxStates int
	// Journal records every kernel input along each path, as the daemon's repro journal does,
	// so a violation comes with what is needed to replay it (internal/core/journal). Off by
	// default: it makes every node carry its history.
	Journal bool

	// Saw is told of each input the kernel took, and what came of it.
	Saw func(in model.Input, b model.Batch)

	steps    map[stepKey]stepped // the run's
	followed bool                // a Followed's
}

// Seg is one daemon run as the repro journal holds it: the state the run started from (the
// recovered state, after a crash) and every input the kernel stepped, in order.
type Seg struct {
	Snapshot k.State
	Inputs   []model.Input
}

// instance is what the nth thread, or agent, runs on.
func (c *Config) instance(n int) model.InstanceID {
	if c.Mixed {
		return model.InstanceID(n % 2)
	}
	return 0
}

func (c *Config) caps() model.Caps {
	return model.Caps{Steer: c.Steer, Resumable: !c.NoResume, Fork: c.Fork, StopTask: !c.NoResume}
}
