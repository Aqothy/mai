package check

import (
	"bytes"
	"fmt"
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

func TestWalkLarge(t *testing.T) {
	big := []Config{
		{Name: "shared-3x6", Threads: 3, Deliveries: 6, Shared: true, Steer: true, Outside: 1, ContinueWithin: 3,
			Script:     []Cmd{send(0, 1), steer(1, 2), send(2, 3), send(0, 4), stop(1), force(1), steer(1, 5), send(2, 6), stopAll(2), force(2)},
			MaxPending: 4, Crashes: 3, ProcDeaths: 3, SelfTurns: 3, Hangs: 1, Retries: 3, Persons: 3,
			ProcHangs: 1, Tasks: 2, Ticks: 3, Pressures: 2, Resumable: true, IdleAfter: 2, Open: []bool{true, false, false},
			NaturalEnd: true, CheckProgress: true},
		{Name: "per-session-3x6", Threads: 3, Deliveries: 6,
			Script:     []Cmd{send(0, 1), send(0, 2), send(1, 3), stop(0), force(0), sendNow(2), send(1, 4), send(2, 5), send(0, 6)},
			MaxPending: 4, Crashes: 3, ProcDeaths: 4, SelfTurns: 2, Hangs: 2, Retries: 3, ProcHangs: 1, Persons: 4,
			Tasks: 2, Ticks: 4, Pressures: 2, Resumable: true, IdleAfter: 1, WarmMax: 1,
			NaturalEnd: true, CheckProgress: true},
		{Name: "per-session-3x6-no-history", Threads: 3, Deliveries: 6,
			Script:     []Cmd{send(0, 1), send(0, 2), send(1, 3), stop(0), force(0), send(1, 4), send(2, 5), send(2, 6)},
			MaxPending: 4, Crashes: 3, ProcDeaths: 4, SelfTurns: 2, Hangs: 2, Retries: 3, Persons: 3,
			NoHistory: true, NaturalEnd: true, CheckProgress: true},
		{Name: "stop-everything-hung", Threads: 3, Deliveries: 3, Shared: true,
			Script:     []Cmd{send(0, 1), send(1, 2), send(2, 3), stop(0), stop(1), stop(2), force(0), force(1), force(2), sendNow(2)},
			MaxPending: 3, Crashes: 1, ProcDeaths: 1, SelfTurns: 2, Hangs: 3, Retries: 2, Persons: 2},
	}
	walks := 20000
	if testing.Short() {
		walks = 500
	}
	// Every seed is independent, so they all run in parallel.
	for _, c := range big {
		for seed := uint64(1); seed <= 5; seed++ {
			t.Run(fmt.Sprintf("%s/seed-%d", c.Name, seed), func(t *testing.T) {
				t.Parallel()
				r := Walk(c, seed*0x9e3779b97f4a7c15, walks/5, 5000)
				if r.Violation != "" {
					t.Fatalf("%s", r)
				}
				t.Logf("%d walks, %d steps, longest %d", walks/5, r.States, r.MaxDepth)
			})
		}
	}
}

// The kernel is a pure function: the same inputs give byte-identical states and batches.
func TestDeterminism(t *testing.T) {
	inputs := []model.Input{
		{Kind: model.ICommand, Seq: 1, Cmd: model.CSend, Part: 0, Delivery: 1},
		{Kind: model.IProcStarted, Slot: 0, Gen: 1},
		{Kind: model.IEvent, Ev: model.EvOpened, Slot: 0, Gen: 1, Effect: 2},
		{Kind: model.ICommand, Seq: 2, Cmd: model.CStop, Thread: 0},
		{Kind: model.IEvent, Ev: model.EvAccepted, Slot: 0, Gen: 1, Effect: 3, Part: 0, Delivery: 1, Turn: 1},
		{Kind: model.ICommand, Seq: 3, Cmd: model.CStop, Thread: 0, Force: true},
		{Kind: model.ICommand, Seq: 4, Cmd: model.CSendNow, Delivery: 1},
		{Kind: model.ITick},
		{Kind: model.IPressure},
		{Kind: model.IRecovered},
	}
	run := func() []byte {
		s := k.New(2, 3, 1, true)
		var e model.Enc
		for _, in := range inputs {
			e.Batch(s.Step(in))
			s.Encode(&e)
		}
		return e.B
	}
	if !bytes.Equal(run(), run()) {
		t.Fatal("kernel is not deterministic")
	}
}

// FuzzKernel lets the fuzzer choose the interleaving: each byte picks the next action.
func FuzzKernel(f *testing.F) {
	c := Config{Threads: 2, Deliveries: 3, Shared: true,
		Script:     []Cmd{send(0, 1), send(1, 2), stop(0), send(0, 3), sendNow(1), {Kind: model.CFork, Thread: 3}},
		Spawns:     []SpawnCall{{0, 1}},
		MaxPending: 3, Crashes: 2, ProcDeaths: 2, SelfTurns: 2, Hangs: 1, Retries: 2, Persons: 2,
		Items: 2, Requests: 1, Configs: 2, Tasks: 1, OpenFails: 1,
		NoHistory: true, Steer: true, NaturalEnd: true}
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Fuzz(func(t *testing.T, choices []byte) {
		n := Initial(&c)
		for i := 0; ; i++ {
			succ := Successors(&c, n)
			if len(succ) == 0 {
				if err := goals(&c, n); err != nil {
					t.Fatal(err)
				}
				return
			}
			pick := 0
			if i < len(choices) {
				pick = int(choices[i]) % len(succ)
			}
			if succ[pick].Err != nil {
				t.Fatal(succ[pick].Err)
			}
			n = succ[pick].Next
			if i > MaxPath {
				t.Fatal("no terminal state")
			}
		}
	})
}
