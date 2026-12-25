package check

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/Aqothy/maiD/internal/core/model"
)

const asWorker = "MAID_CHECK_WORKER"

func TestMain(m *testing.M) {
	if os.Getenv(asWorker) != "" {
		Work(Task.Do)
		return
	}
	os.Exit(m.Run())
}

var pool = NewPool(func() *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), asWorker+"=1")
	cmd.Stderr = os.Stderr
	return cmd
})

func do(t *testing.T, task Task) Answer {
	t.Helper()
	a, err := pool.Do(task)
	if err != nil {
		t.Fatal(err)
	}
	if a.Violation != "" {
		t.Fatal(a.Result)
	}
	return a
}

func TestScopes(t *testing.T) {
	t.Parallel()
	for i, c := range Scopes() {
		run := func(name, first string) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				t.Log(do(t, Task{Scope: i, First: first}).Result)
			})
		}
		switch {
		case c.Budget[Free] == 0:
			run(c.Name, "")
		case !testing.Short(): // the walks give any command too
			// These hold most of the states. A search uses one core, so each is split to use them all.
			for k := model.CKind(0); known(k); k++ {
				run(c.Name+"/"+k.String(), k.String())
			}
		}
	}
}

// Releasing effects before their commit sends a message twice after a crash: the checker sees
// what commit-then-act is for.
func TestActBeforeCommit(t *testing.T) {
	r := Run(Config{Threads: 1, Script: []model.Input{send(0)}, MaxPending: 2, ActBeforeCommit: true,
		IdleAfter: 1, Budget: Budget{Crashes: 1}})
	if !strings.Contains(r.Violation, "exactly-once") {
		t.Fatal(r)
	}
}

// The walks also reach every kind of input and effect, and every command both done and refused:
// a kind added to the model that the world never makes fails here, not in use.
func TestSwarm(t *testing.T) {
	t.Parallel()
	blocks := 200 // of 200 walks
	if testing.Short() {
		blocks = 10
	}
	first := rand.Uint64()
	var saw sync.Map
	t.Run("walks", func(t *testing.T) {
		for i := range uint64(blocks) {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				for _, kind := range do(t, Task{Walks: 200, Seed: first + i}).Saw {
					saw.Store(kind, true)
				}
			})
		}
	})
	if testing.Short() || t.Failed() {
		return
	}
	want := func(what any) {
		if _, ok := saw.Load(kindName(what)); !ok {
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
		want(answered{k, model.RInvalid})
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
