package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime/debug"

	"github.com/Aqothy/maiD/internal/core/kernel/check"
)

// switchSource joins the worker to the mutated kernel; without it, this program has no
// mutants to run.
const switchSource = `package main

import "github.com/Aqothy/maiD/internal/core/kernel"

func init() {
	mutantOn = func(i int) { kernel.Mutant, kernel.Passed = i, 0 }
	differs = func() []bool {
		d := kernel.Differs
		clear(kernel.Differs[:])
		return d[:]
	}
}
`

var (
	mutantOn func(i int)
	differs  func() []bool // per mutant, whether it would have changed something since the last call
)

// probe is one thing to run the kernel through: a scope, or a block of random walks.
type probe struct {
	Scope int
	Walks uint64 // the block's number, counted from 1; 0 is a scope
}

// walksPerBlock is about what a small scope costs.
const walksPerBlock = 100

// task is one probe to run with one mutant switched on, or none (0).
type task struct {
	probe
	Mutant, MaxStates int
}

type answer struct {
	Violation string
	States    int
	Differs   []bool // without a mutant: per mutant, whether it would have changed something
}

// worker answers the tasks on its input.
func worker() {
	debug.SetGCPercent(400)
	debug.SetMemoryLimit(1 << 30)
	scopes := check.Scopes()
	out := json.NewEncoder(os.Stdout)
	for in := json.NewDecoder(bufio.NewReader(os.Stdin)); ; {
		var t task
		if in.Decode(&t) != nil {
			return
		}
		mutantOn(t.Mutant)
		var r check.Result
		if t.Walks == 0 {
			c := scopes[t.Scope]
			c.MaxStates = t.MaxStates
			r = check.Run(c)
		}
		for i := uint64(0); t.Walks > 0 && i < walksPerBlock && r.Violation == ""; i++ {
			pick := rand.New(rand.NewPCG(t.Walks, i)).IntN
			r = check.Walk(check.Swarm(pick), pick)
		}
		a := answer{Violation: r.Violation, States: r.States}
		if t.Mutant == 0 {
			a.Differs = differs()
		}
		if err := out.Encode(a); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
