package check

import (
	"github.com/Aqothy/maiD/internal/core/model"
)

func fork(turn model.TurnID, t model.ThreadID, d model.DeliveryID) Cmd {
	return Cmd{Kind: model.CFork, Thread: t, Turn: turn, Delivery: d}
}
func send(t model.ThreadID, d model.DeliveryID) Cmd {
	return Cmd{Kind: model.CSend, Thread: t, Delivery: d}
}
func sendTo(t model.ThreadID, to model.ParticipantID, d model.DeliveryID) Cmd {
	return Cmd{Kind: model.CSend, Thread: t, To: to, Delivery: d}
}
func steer(t model.ThreadID, d model.DeliveryID) Cmd {
	return Cmd{Kind: model.CSend, Thread: t, Delivery: d, Steer: true}
}
func sendNow(d model.DeliveryID) Cmd { return Cmd{Kind: model.CSendNow, Delivery: d} }
func stop(t model.ThreadID) Cmd      { return Cmd{Kind: model.CStop, Thread: t} }
func stopAll(t model.ThreadID) Cmd   { return Cmd{Kind: model.CStop, Thread: t, Tree: true} }
func force(t model.ThreadID) Cmd     { return Cmd{Kind: model.CStop, Thread: t, Force: true} }
func forceAll(t model.ThreadID) Cmd {
	return Cmd{Kind: model.CStop, Thread: t, Tree: true, Force: true}
}
func archive(t model.ThreadID) Cmd { return Cmd{Kind: model.CUpdate, Thread: t, Archive: true} }
func rename(t model.ThreadID) Cmd  { return Cmd{Kind: model.CUpdate, Thread: t, Text: "title"} }
func remove(t model.ThreadID) Cmd  { return Cmd{Kind: model.CDelete, Thread: t} }

// Case is a scope the checker explores. It either must pass, or must produce a violation
// containing Want.
type Case struct {
	Cfg  Config
	Want string
}

// Cases are the checker's scopes, shared with the journal replay's tests.
var Cases = []Case{
	{Config{Name: "v2-stop", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1), stop(0)},
		MaxPending: 2}, ""},
	// An agent that ignores interrupt and nobody presses Force stop: Stop waits for the
	// provider, so the stopped turn keeps running. This is the design, not a bug.
	{Config{Name: "v2-stop-hung-no-force (Stop waits for the agent)", Threads: 1, Deliveries: 1,
		Script: []Cmd{send(0, 1), stop(0)}, MaxPending: 2, Hangs: 1}, "stopped but a turn still runs"},
	// An agent that ignores interrupt: Force stop kills its own process.
	{Config{Name: "v2-stop-hung-agent", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), send(0, 2), stop(0), force(0)},
		MaxPending: 2, Hangs: 1, SelfTurns: 1}, ""},
	// Stop holds what was queued: a message sent after it goes at once, and the held one only
	// when the person sends it now.
	{Config{Name: "v2-stop-holds-queue", Threads: 1, Deliveries: 3, Script: []Cmd{send(0, 1), send(0, 2), stop(0), send(0, 3)},
		MaxPending: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A person's message after a Stop continues the thread.
	{Config{Name: "v2-send-continues", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), stop(0), send(0, 2)},
		MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Shared process: the kill happens at once; the other thread's work is cut, and maiD
	// continues it by itself.
	{Config{Name: "v2-shared-stop-hung", Threads: 2, Deliveries: 2, Shared: true,
		Script: []Cmd{send(0, 1), send(1, 2), stop(0), force(0), rename(1)}, MaxPending: 1, Hangs: 1, NaturalEnd: true}, ""},
	// Shared process and two hung agents, only one stopped: Force stop on it ends the
	// process, so both turns end.
	{Config{Name: "v2-shared-force-covers-process", Threads: 2, Deliveries: 2, Shared: true,
		Script: []Cmd{send(0, 1), send(1, 2), stop(0), force(0)}, MaxPending: 1, Hangs: 2, NaturalEnd: true}, ""},
	// The crash rule: a process that dies under a turn is checked against the agent's record;
	// unfinished work is continued once by maiD, and then the queue goes on.
	{Config{Name: "v2-crash-auto-continue", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), send(0, 2)},
		MaxPending: 1, ProcDeaths: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Cut again before the continued work finished: the thread waits for its person.
	{Config{Name: "v2-crash-cut-twice", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		MaxPending: 1, ProcDeaths: 2, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Crashes, process deaths, retried commands, group commit: exactly once, and progress.
	{Config{Name: "v2-crash-exactly-once", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), send(0, 2)},
		MaxPending: 2, Crashes: 1, ProcDeaths: 1, Retries: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "v2-crash-twice", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		MaxPending: 2, Crashes: 2, ProcDeaths: 1, Retries: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// The check is cut by a second death: the kernel stops trying and holds the message as
	// "may not have arrived", instead of starting the agent again and again.
	{Config{Name: "v2-check-cut", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		MaxPending: 1, ProcDeaths: 2, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A stopped thread whose process dies: nothing is continued.
	{Config{Name: "v2-stop-then-crash", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1), stop(0)},
		MaxPending: 1, ProcDeaths: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A cut older than ContinueWithin waits for the person.
	{Config{Name: "v2-continue-stale", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		MaxPending: 1, ProcDeaths: 1, Ticks: 1, ContinueWithin: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// An agent that can't show its history: a cut can't be checked, so the person decides,
	// and a resend happens only when they send the message again.
	{Config{Name: "v2-no-history", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), send(0, 2)},
		MaxPending: 2, Crashes: 1, ProcDeaths: 1, Persons: 2, NoHistory: true, NaturalEnd: true, CheckProgress: true}, ""},
	// Everything at once on a shared process.
	{Config{Name: "v2-shared-everything", Threads: 2, Deliveries: 2, Shared: true,
		Script: []Cmd{send(0, 1), send(1, 2), stop(1)}, MaxPending: 1, Crashes: 1, ProcDeaths: 1, SelfTurns: 1,
		Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "v2-shared-retries-hang", Threads: 2, Deliveries: 2, Shared: true,
		Script: []Cmd{send(0, 1), send(1, 2), stop(0), force(0)}, MaxPending: 2, Crashes: 1, Hangs: 1, Retries: 1,
		NaturalEnd: true}, ""},
	// A provider that starts turns by itself and dies: late events of the dead process
	// must not touch the new one.
	{Config{Name: "v2-selfturn-death", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		MaxPending: 2, ProcDeaths: 1, SelfTurns: 2, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Steering: a message joins the running turn, or starts the next one if that turn ended
	// first; a cut while it is on its way in is checked like any message.
	{Config{Name: "v2-steer", Threads: 1, Deliveries: 2, Steer: true, Script: []Cmd{send(0, 1), steer(0, 2)},
		MaxPending: 1, ProcDeaths: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A message typed right after Stop never joins the turn being stopped.
	{Config{Name: "v2-steer-stopping", Threads: 1, Deliveries: 2, Steer: true, Script: []Cmd{send(0, 1), stop(0), steer(0, 2)},
		MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Send now turns a queued message into a steer.
	{Config{Name: "v2-send-now-queued", Threads: 1, Deliveries: 2, Steer: true, Script: []Cmd{send(0, 1), send(0, 2), sendNow(2)},
		MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A turn runs on the open session outside maiD: the next send reopens it first.
	{Config{Name: "v2-stale-session", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), send(0, 2)},
		MaxPending: 1, Outside: 1, Tasks: 1, NaturalEnd: true, CheckProgress: true, MaxStates: 2_000_000}, ""},
	// A provider whose process exits whenever a session opens: one attempt, then the person.
	{Config{Name: "v2-open-dies", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		MaxPending: 1, DiesOnOpen: true, Persons: 1, NaturalEnd: true, CheckProgress: true, MaxStates: 100_000}, ""},
	// Orchestration. An agent spawns a child (retrying the call); the child replies once it
	// settles; a daemon crash, or a process death, anywhere. Both at once with the retry is
	// over 20M states since the crash rule continues cut work; each pair is checked here.
	{Config{Name: "orch-spawn-reply", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 2, Crashes: 1, Retries: 1, Persons: 1,
		NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "orch-spawn-reply-death", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 2, ProcDeaths: 1, Retries: 1, Persons: 1,
		NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "orch-spawn-reply-crash-death", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 2, Crashes: 1, ProcDeaths: 1, Persons: 1,
		NaturalEnd: true, CheckProgress: true}, ""},
	// A child's reply joins its parent's running turn where the agent can steer.
	{Config{Name: "orch-reply-steers", Threads: 1, Deliveries: 1, Steer: true, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// The thread's second agent spawns a child: the child's reply goes back to that agent.
	{Config{Name: "orch-second-agent-spawns", Threads: 1, Extra: []model.ThreadID{0}, Deliveries: 1,
		Script: []Cmd{sendTo(0, 1, 1)}, Spawns: []SpawnCall{{1, 1}}, MaxPending: 1, NaturalEnd: true,
		CheckProgress: true}, ""},
	// Stop all and Force stop all reach the tree, even a child that ignores interrupt and
	// release.
	{Config{Name: "orch-tree-stop-hung", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1), stopAll(0), forceAll(0)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 1, Hangs: 1}, ""},
	// Stop on the parent leaves the child running; its reply waits for the parent's person.
	{Config{Name: "orch-stop-parent-only", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1), stop(0)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Two agents in one thread: one has the floor at a time, and each is handed the other's
	// turns exactly once, in order, also when a crash cuts a message and the check finds it.
	{Config{Name: "orch-handoff", Threads: 1, Extra: []model.ThreadID{0}, Deliveries: 3,
		Script: []Cmd{send(0, 1), sendTo(0, 1, 2), send(0, 3)}, MaxPending: 1, ProcDeaths: 1,
		SelfTurns: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "orch-handoff-crash", Threads: 1, Extra: []model.ThreadID{0}, Deliveries: 2,
		Script: []Cmd{send(0, 1), sendTo(0, 1, 2)}, MaxPending: 2, Crashes: 1, ProcDeaths: 1,
		Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// The tree's ceilings: a spawn past the depth is refused; agents' turns wait while the tree
	// runs MaxRunning of them; a chain of agents' turns past the hop limit waits for a person.
	{Config{Name: "orch-depth", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}, {1, 2}}, MaxDepth: 1, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "orch-running", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}, {0, 2}}, MaxRunning: 1, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "orch-hops", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}, {1, 2}}, HopLimit: 2, Persons: 1, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A retried spawn with room for a second child: the key must make it a no-op.
	{Config{Name: "orch-spawn-retry", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 1, Retries: 1, NaturalEnd: true, CheckProgress: true}, ""},
	{Config{Name: "orch-handoff-no-history", Threads: 1, Extra: []model.ThreadID{0}, Deliveries: 3,
		Script: []Cmd{send(0, 1), sendTo(0, 1, 2), send(0, 3)}, MaxPending: 1, ProcDeaths: 1, Persons: 1,
		NoHistory: true, NaturalEnd: true, CheckProgress: true}, ""},
	// A child answers its parent only after its own child's reply arrived and it took it in;
	// and a grandchild that already replied starts a turn by itself, which its parent's answer
	// waits for too.
	{Config{Name: "orch-grandchild-self-turn", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Spawns: []SpawnCall{{0, 1}, {1, 2}}, MaxPending: 1, SelfTurns: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Stop, Force stop, then a new message while the kill is pending: the kill still ends the
	// hung process, the message goes to the next one, and nothing is continued.
	{Config{Name: "v2-stop-force-send", Threads: 1, Deliveries: 2,
		Script:     []Cmd{send(0, 1), stop(0), force(0), send(0, 2)},
		MaxPending: 2, Hangs: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A process that hangs before it answers anything (starting, opening, taking the Prompt):
	// no turn runs, and Force stop still ends it.
	{Config{Name: "v2-force-hung-before-accept", Threads: 1, Deliveries: 1,
		Script: []Cmd{send(0, 1), stop(0), force(0)}, MaxPending: 1, ProcHangs: 1}, ""},
	// A shared process hangs while another thread's message is on its way in: Force stop
	// ends it at once; that message is checked once on the next process.
	{Config{Name: "v2-shared-force-sibling-dispatching", Threads: 2, Deliveries: 2, Shared: true,
		Script: []Cmd{send(0, 1), send(1, 2), stop(0), force(0)}, MaxPending: 1, ProcHangs: 1,
		Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A stopped child whose brief was cut on its way in: the brief is checked, and the
	// child replies.
	{Config{Name: "orch-child-uncertain-stopped", Threads: 1, Deliveries: 1,
		Script: []Cmd{send(0, 1), stopAll(0)}, Spawns: []SpawnCall{{0, 1}}, MaxPending: 1, ProcDeaths: 1,
		NaturalEnd: true}, ""},
	// Idle release: only an unwatched session with no turn, message or background task, and
	// a later message reopens it.
	{Config{Name: "idle-release", Threads: 2, Deliveries: 3, Script: []Cmd{send(0, 1), send(1, 2), send(1, 3)},
		Open: []bool{true, false}, IdleAfter: 1, Ticks: 2, Tasks: 1, MaxPending: 1,
		NaturalEnd: true, CheckProgress: true}, ""},
	// More quiet sessions nobody shows than the warm set holds: the least recently active go,
	// never a shown or busy one.
	{Config{Name: "warm-set", Threads: 3, Deliveries: 3, Script: []Cmd{send(0, 1), send(1, 2), send(2, 3)},
		Open: []bool{false, true, false}, WarmMax: 1, Ticks: 1, MaxPending: 1,
		NaturalEnd: true, CheckProgress: true}, ""},
	// An archived thread's session is released once quiet, and work a crash cut there is
	// left to its person, not continued.
	{Config{Name: "archive-cut", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1), archive(0)},
		MaxPending: 1, ProcDeaths: 1, Persons: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A turn streams an item while its process may die and the daemon may crash: each change is
	// a put of the item's fields or an append from its old length.
	{Config{Name: "items-stream", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)}, MaxPending: 2, Items: 3,
		Tasks: 1, Crashes: 1, ProcDeaths: 1, NaturalEnd: true}, ""},
	// A turn waits on its person's answer: Stop answers it cancelled so the turn can end, the
	// person's answer goes out once, also when it crosses the Stop.
	{Config{Name: "request-stop", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1), stop(0)}, MaxPending: 2,
		Requests: 1, NaturalEnd: true}, ""},
	{Config{Name: "request-stop-answer", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1), stop(0)}, MaxPending: 2,
		Requests: 1, Persons: 1, NaturalEnd: true}, ""},
	{Config{Name: "request-answer", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)}, MaxPending: 2,
		Requests: 1, Persons: 1, ProcDeaths: 1, Crashes: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// The person and the agent both change the session's two settings, the agent may refuse
	// the person's, its process may die and the daemon may crash: each setting ends as its
	// last change in the agent's order, and the session has it.
	{Config{Name: "config", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)}, MaxPending: 2, Configs: 2,
		Crashes: 1, ProcDeaths: 1, NaturalEnd: true}, ""},
	// A fork of a finished turn, with its first message, opens as a native fork, or, when the
	// provider can't fork the source session, as a new session that its first message hands
	// the copied turns to. Its process may die and the daemon may crash; either way its agent
	// has every copied turn once.
	{Config{Name: "fork", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), fork(1, 1, 2)}, Fork: true,
		MaxPending: 2, OpenFails: 1, ProcDeaths: 1, Crashes: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A provider that can't fork: the fork's first message hands its agent the copied turns.
	{Config{Name: "fork-history", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), fork(1, 1, 2)},
		MaxPending: 2, Crashes: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// An import opens, or fails and leaves nothing; its process may die and the daemon crash.
	{Config{Name: "import", Threads: 1, Script: []Cmd{{Kind: model.CImport, Thread: 1, Text: "k"}}, MaxPending: 2,
		OpenFails: 1, ProcDeaths: 1, Crashes: 1, CheckProgress: true}, ""},
	// Deleting a working tree stops its turns, cancels its messages and releases its sessions.
	{Config{Name: "delete-tree", Threads: 1, Deliveries: 2, Script: []Cmd{send(0, 1), send(0, 2), remove(0)},
		Spawns: []SpawnCall{{0, 1}}, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A steer in flight when its thread is deleted or stopped is canceled/held if rejected.
	{Config{Name: "steer-delete", Threads: 1, Deliveries: 2, Steer: true,
		Script: []Cmd{send(0, 1), steer(0, 2), remove(0)}, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// A provider that can't reopen a session never has one released for it.
	{Config{Name: "idle-not-resumable", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		Open: []bool{false}, IdleAfter: 1, Ticks: 2, Pressures: 1, MaxPending: 1, NoResume: true, NoHistory: true,
		NaturalEnd: true}, ""},
	// A draft a client shows opens its session, so the agent's options are live; once no
	// client shows it, the session goes, even on an agent that can't reopen one.
	{Config{Name: "draft", Threads: 1, Script: []Cmd{{Kind: model.CCreate, Thread: 1}},
		Views: 2, IdleAfter: 1, Ticks: 2, MaxPending: 1, NoResume: true, NaturalEnd: true, CheckProgress: true}, ""},
	// Archiving a shown draft releases its session and does not reopen it in a loop.
	{Config{Name: "draft-archived", Threads: 1, Script: []Cmd{{Kind: model.CCreate, Thread: 1}, archive(1)},
		Views: 2, IdleAfter: 1, Ticks: 1, MaxPending: 1, NoResume: true, NaturalEnd: true, CheckProgress: true}, ""},
	// Its first message makes it a chat, whose session such an agent keeps.
	{Config{Name: "draft-send", Threads: 1, Deliveries: 1, Script: []Cmd{{Kind: model.CCreate, Thread: 1}, send(1, 1)},
		Views: 2, IdleAfter: 1, Ticks: 2, MaxPending: 1, NoResume: true, NaturalEnd: true, CheckProgress: true}, ""},
	// A session such a provider loses is gone: the next message opens a new one and hands it
	// every turn, the agent's own included, and the lost session is never checked.
	{Config{Name: "lost", Threads: 1, Extra: []model.ThreadID{0}, Deliveries: 3,
		Script: []Cmd{send(0, 1), sendTo(0, 1, 2), send(0, 3)}, MaxPending: 1, ProcDeaths: 1, Persons: 1,
		NoResume: true, NaturalEnd: true, CheckProgress: true}, ""},
	// Memory pressure takes an unwatched session before a watched one.
	{Config{Name: "pressure-release", Threads: 2, Deliveries: 2, Script: []Cmd{send(0, 1), send(1, 2)},
		Open: []bool{true, false}, Ticks: 1, Pressures: 2, MaxPending: 1,
		NaturalEnd: true}, ""},
	// Open returning Failed resets the session and holds the thread until the person acts,
	// neither wedging in SOpening nor spinning in a retry loop.
	{Config{Name: "v2-open-failed", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		OpenFails: 1, Persons: 1, MaxPending: 1, NaturalEnd: true, CheckProgress: true}, ""},
	// Releasing effects before their commit: a crash then sends a message twice.
	{Config{Name: "act-before-commit (counterfactual)", Threads: 1, Deliveries: 1, Script: []Cmd{send(0, 1)},
		MaxPending: 2, Crashes: 1, NaturalEnd: true, ActBeforeCommit: true}, "exactly-once"},
}

// Mutants pair each seeded bug (kernel.Mutation, in builds with the mutants tag) with the
// case that must catch it.
var Mutants = []struct{ Mutation, Config string }{
	{"stop-edge-triggered", "v2-stop"},
	{"recover-requeues", "v2-crash-exactly-once"},
	{"cut-always-holds", "v2-crash-auto-continue"},
	{"continue-finished", "v2-crash-auto-continue"},
	{"continue-twice", "v2-crash-cut-twice"},
	{"continue-when-stopped", "v2-stop-then-crash"},
	{"continue-stale", "v2-continue-stale"},
	{"send-now-keeps-hold", "v2-check-cut"},
	{"send-keeps-stop", "v2-send-continues"},
	{"stop-keeps-queue", "v2-stop-holds-queue"},
	{"check-again", "v2-check-cut"},
	{"no-seq-dedupe", "v2-shared-retries-hang"},
	{"no-fence", "v2-selfturn-death"},
	{"accept-without-turn", "v2-stop"},
	{"force-ignored", "v2-stop-hung-agent"},
	{"stop-all-own-only", "orch-tree-stop-hung"},
	{"stop-cascades", "orch-stop-parent-only"},
	{"force-waits-for-turn", "v2-force-hung-before-accept"},
	{"send-cancels-kill", "v2-stop-force-send"},
	{"force-crashes-self", "v2-stop-force-send"},
	{"dispatch-while-draining", "v2-shared-force-sibling-dispatching"},
	{"open-fail-wedges", "v2-open-failed"},
	{"open-fail-loops", "v2-open-failed"},
	{"open-death-restarts", "v2-open-dies"},
	{"open-on-released-proc", "idle-release"},
	{"release-ignores-tasks", "idle-release"},
	{"release-open-thread", "idle-release"},
	{"release-not-resumable", "idle-not-resumable"},
	{"pressure-ignores-open", "pressure-release"},
	{"warm-releases-newest", "warm-set"},
	{"continue-archived", "archive-cut"},
	{"archive-keeps-session", "archive-cut"},
	{"send-keeps-archived", "archive-cut"},
	{"depth-ignored", "orch-depth"},
	{"running-ignored", "orch-running"},
	{"hops-ignored", "orch-hops"},
	{"hops-kept-after-person", "orch-hops"},
	{"dispatch-while-stopped", "orch-stop-parent-only"},
	{"no-dispatching-state", "v2-stop"},
	{"steer-into-stopping", "v2-steer-stopping"},
	{"stale-keeps-session", "v2-stale-session"},
	{"spawn-no-key", "orch-spawn-retry"},
	{"reply-early", "orch-spawn-reply"},
	{"seen-at-dispatch", "orch-handoff"},
	{"seen-ignores-probe", "orch-handoff"},
	{"no-floor", "orch-handoff"},
	{"dirty-skips-ancestors", "orch-grandchild-self-turn"},
	{"reply-before-grandchild", "orch-grandchild-self-turn"},
	{"dirty-skips-slots", "v2-stop"},
	{"undo-skips-threads", "v2-stop"},
	{"changes-miss-added", "v2-stop"},
	{"delete-not-stopped", "delete-tree"},
	{"append-offset-after", "items-stream"},
	{"stop-leaves-requests", "request-stop"},
	{"answer-twice", "request-stop-answer"},
	{"agent-config-overrides", "config"},
	{"configure-replaces-all", "config"},
	{"refusal-drops-newer", "config"},
	{"op-not-wanted", "import"},
	{"failed-import-stays", "import"},
	{"failed-fork-holds", "fork"},
	{"native-fork-unseen", "fork"},
	{"draft-not-opened", "draft"},
	{"draft-archived-opens", "draft-archived"},
	{"draft-kept", "draft"},
	{"draft-stays", "draft-send"},
	{"lost-keeps-seen", "lost"},
	{"lost-skips-own", "lost"},
	{"lost-checked", "lost"},
	{"title-while-draining", "v2-shared-stop-hung"},
	{"title-lost-when-closed", "v2-shared-stop-hung"},
	{"fork-ignores-caps", "fork-history"},
	{"reply-to-first-agent", "orch-second-agent-spawns"},
}

// CaseByName returns a case's config.
func CaseByName(name string) Config {
	for _, c := range Cases {
		if c.Cfg.Name == name {
			return c.Cfg
		}
	}
	panic("no case " + name)
}
