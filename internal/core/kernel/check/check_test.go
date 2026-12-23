package check

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"testing"

	"github.com/Aqothy/maiD/internal/core/model"
)

// TestMain collects garbage only as the heap nears a limit: so little of it is live that a
// percentage of that would have every core stop for the collector most of the time.
func TestMain(m *testing.M) {
	debug.SetGCPercent(-1)
	debug.SetMemoryLimit(512 << 20)
	os.Exit(m.Run())
}

func TestScopes(t *testing.T) {
	for _, c := range Scopes() {
		if testing.Short() && c.Budget[Free] > 0 {
			continue // these hold most of the states, and the walks give any command too
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if r := Run(c); r.Violation != "" {
				t.Fatal(r)
			} else {
				t.Log(r)
			}
		})
	}
}

// Releasing effects before their commit sends a message twice after a crash: the checker sees
// what commit-then-act is for.
func TestActBeforeCommit(t *testing.T) {
	r := Run(Config{Threads: 1, Script: []model.Input{send(0)}, MaxPending: 2, ActBeforeCommit: true,
		IdleAfter: 1, ContinueWithin: 1, Budget: Budget{Crashes: 1}})
	if !strings.Contains(r.Violation, "exactly-once") {
		t.Fatal(r)
	}
}

// The walks also reach every kind of input and effect, and every command both done and refused:
// a kind added to the model that the world never makes fails here, not in use.
func TestSwarm(t *testing.T) {
	seeds := 40_000
	if testing.Short() {
		seeds = 2_000
	}
	const shards = 16
	first := rand.Uint64()
	var saw sync.Map
	t.Run("walks", func(t *testing.T) {
		for shard := range uint64(shards) {
			t.Run(fmt.Sprint(shard), func(t *testing.T) {
				t.Parallel()
				for i := range uint64(seeds / shards) {
					seed := first + shard<<32 + i
					r := rand.New(rand.NewPCG(seed, 0))
					c := Swarm(r.IntN)
					c.Saw = func(in model.Input, b model.Batch) { note(&saw, in, b) }
					if res := Walk(c, r.IntN); res.Violation != "" {
						t.Fatalf("seed %d, %s: %s", seed, c.Name, res)
					}
				}
			})
		}
	})
	if testing.Short() || t.Failed() {
		return
	}
	want := func(what any) {
		if _, ok := saw.Load(what); !ok {
			t.Errorf("no walk has %v", what)
		}
	}
	for k := model.IKind(0); known(k); k++ {
		want(k)
	}
	for k := model.EvKind(0); known(k); k++ {
		want(k)
	}
	for k := model.EKind(0); known(k); k++ {
		want(k)
	}
	for k := model.CKind(0); known(k); k++ {
		want(answered{k, model.ROK})
		if k != model.CStop { // any thread takes one, also deleted
			want(answered{k, model.RInvalid})
		}
	}
}

type answered struct {
	cmd model.CKind
	as  model.Result
}

func note(saw *sync.Map, in model.Input, b model.Batch) {
	saw.Store(in.Kind, true)
	switch in.Kind {
	case model.ICommand:
		saw.Store(answered{in.Cmd, b.Replies[0].Result}, true)
	case model.IEvent:
		saw.Store(in.Ev, true)
	}
	for _, e := range b.Effects {
		saw.Store(e.Kind, true)
	}
}

func known(k fmt.Stringer) bool { return !strings.HasPrefix(k.String(), "kind ") }

// FuzzKernel is TestSwarm with the fuzzer choosing, led by the code it reaches.
func FuzzKernel(f *testing.F) {
	f.Add([]byte("a seed"))
	f.Fuzz(func(t *testing.T, choices []byte) {
		pick := func(n int) int {
			x := 0
			for range 1 + n>>8 {
				if len(choices) == 0 {
					return 0
				}
				x, choices = x<<8|int(choices[0]), choices[1:]
			}
			return x % n
		}
		c := Swarm(pick)
		if r := Walk(c, pick); r.Violation != "" {
			t.Fatalf("%s: %s", c.Name, r)
		}
	})
}

// The guards hold: a heap cap stops a run, and so does a path past MaxPath, with the journal
// on.
func TestGuards(t *testing.T) {
	heap, path := MaxHeap, MaxPath
	defer func() { MaxHeap, MaxPath = heap, path }()
	c := Scopes()[0]
	c.Budget[Free] = 2
	MaxHeap = 1
	if r := Run(c); !strings.Contains(r.Violation, "heap over") {
		t.Fatalf("the heap cap didn't stop the run: %s", r)
	}
	MaxHeap, MaxPath, c.Journal = heap, 20, true
	if r := Run(c); !strings.Contains(r.Violation, "a path longer than 20 steps") || len(r.Journal) == 0 {
		t.Fatalf("the path cap didn't stop the run with its journal: %s", r)
	}
}
