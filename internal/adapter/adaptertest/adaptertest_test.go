package adaptertest_test

import (
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
	"github.com/Aqothy/maiD/internal/core/kernel/check"
	"github.com/Aqothy/maiD/internal/core/model"
	"github.com/Aqothy/maiD/internal/sim"
)

func TestMain(m *testing.M) {
	flag.Parse()
	log.SetOutput(io.Discard) // the made-up adapter's bugs
	os.Exit(m.Run())
}

// madeUp is the made-up agent as seed has it.
func madeUp(seed uint64) adaptertest.Agent {
	r := rand.New(rand.NewPCG(seed, 2))
	may := func() bool { return r.IntN(2) == 0 }
	a := sim.New(seed)
	a.Caps = model.Caps{Steer: may(), Resumable: may(), StopTask: may(), Fork: may()}
	a.Dies, a.Hangs = may(), may()
	var d sim.Driver
	if r.IntN(4) == 0 {
		d.Buggy = func() bool { return rand.IntN(200) == 0 }
	}
	x := through(d, a)
	x.Panics = d.Buggy != nil
	return x
}

// through is a behind d.
func through(d adapter.Driver, a *sim.Agent) adaptertest.Agent {
	return adaptertest.Agent{Driver: d, Caps: a.Caps, Hangs: a.Hangs, Sessions: a.Sessions,
		Run: func(d adapter.Driver) adaptertest.Supervisor { return a.Run(d) }}
}

func TestMadeUp(all *testing.T) {
	// How often each command had each outcome, so that nobody takes chats in which little happens for a proof.
	var mu sync.Mutex
	outcomes := map[string]int{}
	all.Cleanup(func() {
		for _, x := range []string{
			"Open SessionOpened", "Open Failed", "Prompt InputAccepted", "Prompt InputRejected", "Interrupt Done",
			"Release Done", "StopTask Done", "Respond Done", "Respond Failed", "Configure Done", "Configure Failed",
			"Rename Done", "Rename Failed",
		} {
			if outcomes[x] == 0 && !all.Failed() && !testing.Short() {
				all.Errorf("no %s in any chat, only %v", x, outcomes)
			}
		}
	})
	runs := 400
	if testing.Short() {
		runs = 100
	}
	for range runs {
		seed := rand.Uint64()
		all.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			if all.Failed() {
				return // one is enough to look into
			}
			var r *adaptertest.Recording
			synctest.Test(t, func(t *testing.T) { r = adaptertest.Test(t, seed, madeUp(seed)) })
			mu.Lock()
			defer mu.Unlock()
			asked := map[model.EffectID]adapter.Do{}
			for _, c := range r.Crossed {
				if c.Command != nil {
					asked[c.Command.ID] = c.Command.Do
				} else if c.Event != nil && c.Event.Command != 0 {
					outcomes[strings.ReplaceAll(fmt.Sprintf("%T %T", asked[c.Event.Command], c.Event.Says), "adapter.", "")]++
				}
			}
		})
	}
}

var recording = flag.String("recording", "", "a chat that failed, to judge again")

func TestRecording(t *testing.T) {
	if *recording == "" {
		t.Skip("no -recording")
	}
	r, err := adaptertest.Load(*recording)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.Crossed {
		t.Log(c)
	}
	for i, seg := range r.Segments {
		for k, in := range seg.Inputs {
			t.Logf("segment %d, input %d: %s", i, k, check.InputName(in))
		}
	}
	if err := r.Judge(); err != nil {
		t.Error(err)
	}
}
