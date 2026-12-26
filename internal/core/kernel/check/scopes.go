package check

import (
	"slices"
	"strings"
	"sync"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Scopes are what the checker explores: every provider shape, in every situation, against
// every kind of trouble. They are generated, so a new command, event or budget meets all the
// others without anyone thinking of the scenario that breaks it.
var Scopes = sync.OnceValue(func() []Config {
	shapes := []Config{
		{Name: "acp", Shared: true, NoResume: true},
		{Name: "codex", Shared: true, Steer: true, Fork: true},
		{Name: "claude", Steer: true, Fork: true},
	}
	// The largest scopes are the last: Go starts a test's parallel subtests from there, and a run is
	// as long as the one that ends last.
	var out []Config
	for _, sh := range shapes {
		sh.MaxPending, sh.IdleAfter = 1, 1
		add := func(c Config, name string, troubles ...int) {
			c.Name += "/" + name
			for _, b := range troubles {
				if b >= 0 {
					c.Budget[b]++
					c.Name += "+" + budgetNames[b]
				}
			}
			out = append(out, c)
		}

		one := sh
		one.Threads, one.Script = 1, []model.Input{send(0)}

		// One thread, and any two troubles, a command its person gives at any moment among them:
		// with its person answering what a trouble leaves to them, and one trouble without.
		for a := range budgets {
			add(one, "one", a)
			for b := range a + 1 {
				add(one, "one", a, b, Persons)
			}
		}

		// Situations one thread doesn't make by itself, each with any trouble.
		tree := one // a subagent, with one of its own, under every ceiling
		tree.Spawns = []SpawnCall{{0, 1}, {1, 2}}
		tree.MaxDepth, tree.MaxRunning = 1, 1
		if sh.Shared { // with a process each, a third agent has too many states to exhaust
			tree.MaxDepth, tree.MaxRunning = 2, 2
		}
		chat := one // a chat between two agents
		chat.Extra = []model.ThreadID{0}
		chat.Script = []model.Input{send(0), {Cmd: model.CSend, Thread: 0, Part: 1, Delivery: newDelivery}}
		two := one // two threads, one of them shown, over the warm set
		two.Threads, two.WarmMax = 2, 1
		two.Script = []model.Input{send(0), send(1)}
		fork := one // a fork with its first message
		fork.Script = []model.Input{send(0), {Cmd: model.CFork, Thread: 1, Turn: 1, Delivery: newDelivery}}
		imported := one // an import, then its first message
		imported.Script = []model.Input{{Cmd: model.CImport, Thread: 1, Project: model.NoProject, Text: "k"}, send(1)}
		forkChat := fork // another agent works in a fork that hasn't opened
		add2 := model.Input{Cmd: model.CPartAdd, Thread: 1}
		speak := model.Input{Cmd: model.CSend, Thread: 1, Part: 2, Delivery: newDelivery}
		forkChat.Script = []model.Input{send(0), {Cmd: model.CFork, Thread: 1, Turn: 1}, add2, speak, send(1)}
		draft := one // a draft, shown or not, then its first message
		draft.Script = []model.Input{{Cmd: model.CCreate, Thread: 1, Project: model.NoProject}, send(1)}
		draft.Budget[Views] = 1
		for _, s := range []struct {
			name string
			cfg  Config
		}{{"chat", chat}, {"two", two}, {"fork", fork}, {"import", imported}, {"fork chat", forkChat}, {"draft", draft}, {"tree", tree}} {
			for b := range budgets {
				add(s.cfg, s.name, b, Persons)
			}
		}
	}
	return out
})

// situations is the first scope of each shape and situation.
var situations = sync.OnceValue(func() []Config {
	return slices.CompactFunc(slices.Clone(Scopes()), func(a, b Config) bool {
		x, _, _ := strings.Cut(a.Name, "+")
		y, _, _ := strings.Cut(b.Name, "+")
		return x == y
	})
})

// Swarm makes a config no scope has: a scope's shape and situation with many troubles at
// once, several commands, a disk that lags, and the kernel's bounds. Each config leaves some
// troubles out, so that none hides what the others do (Groce et al., "Swarm Testing", 2012).
func Swarm(pick func(n int) int) Config {
	all := situations()
	c := all[pick(len(all))]
	for b := range c.Budget {
		if pick(2) == 0 {
			c.Budget[b] += int8(pick(4))
		}
	}
	c.Budget[Free] += int8(pick(8))
	c.Patience = pick(32)
	c.MaxPending = 1 + pick(4)
	if pick(2) == 0 {
		c.WarmMax, c.MaxRunning = pick(3), pick(3)
	}
	c.Mixed, c.Gaps, c.Vague = pick(2) == 0, pick(2) == 0, pick(4) == 0
	c.IdleAfter = int64(1 + pick(2))
	if pick(2) == 0 {
		c.Spawns = [][]SpawnCall{{{0, 1}, {0, 2}, {1, 3}}, {{0, 1}, {1, 2}, {1, 3}}}[pick(2)]
		c.MaxDepth = pick(3)
	}
	return c
}

var budgetNames = [budgets]string{Crashes: "crash", ProcDeaths: "death", Hangs: "hang", SelfTurns: "self turn",
	Retries: "retry", Persons: "answer", Free: "command", ProcHangs: "process hang", Fails: "refusal", Faults: "fault",
	Tasks: "task", Ticks: "tick", Outside: "outside turn", Views: "view", Items: "item",
	Requests: "request", Configs: "setting", Titles: "title", Gone: "gone"}

// send is a new message to thread t's first participant, in a config with no Extra ones.
func send(t model.ThreadID) model.Input {
	return model.Input{Cmd: model.CSend, Thread: t, Part: model.ParticipantID(t), Delivery: newDelivery}
}
