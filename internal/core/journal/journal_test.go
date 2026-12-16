package journal

import (
	"fmt"
	"os"
	"runtime/debug"
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/kernel/check"
)

// TestMain caps the heap as the checker's own tests do (check.MaxHeap).
func TestMain(m *testing.M) {
	debug.SetMemoryLimit(int64(check.MaxHeap))
	os.Exit(m.Run())
}

// kernelChecks are the assertions the daemon itself can run on a replay: the checker's state
// invariants and per-step assertions, and that no command is acknowledged as applied twice.
// None of them needs the world.
func kernelChecks() Check {
	acked := map[[2]int]int{}
	before := -1
	return func(s *k.State, in k.Input, b k.Batch) error {
		if before < 0 || in.Kind == k.IRecovered {
			before = len(s.Deliveries)
		}
		if err := check.StepAsserts(s, before, b); err != nil {
			return err
		}
		before = len(s.Deliveries)
		if err := check.StateInvariants(s); err != nil {
			return err
		}
		for _, r := range b.Replies {
			if r.Result == k.ROK {
				acked[[2]int{r.Client, r.Seq}]++
				if acked[[2]int{r.Client, r.Seq}] > 1 {
					return fmt.Errorf("command seq %d acknowledged as applied twice", r.Seq)
				}
			}
		}
		return nil
	}
}

func fromChecker(in []check.Seg) []Segment {
	out := make([]Segment, len(in))
	for i, s := range in {
		out[i] = Segment(s)
	}
	return out
}

// TestJournalAcrossCrash checks a journal that spans a daemon crash: the second segment
// starts from the recovered state, and replaying both reaches the checker's final state.
func TestJournalAcrossCrash(t *testing.T) {
	cfg := check.CaseByName("v2-crash-exactly-once")
	cfg.Journal = true
	cfg.MaxStates = 2000
	n := check.Initial(&cfg)
	for depth := 0; depth < 200; depth++ {
		succ := check.Successors(&cfg, n)
		if len(succ) == 0 {
			break
		}
		// Take the crash as soon as it is offered, then the first successor.
		pick := succ[0]
		for _, e := range succ {
			if e.Label == "daemon crashes and restarts" && len(n.Segs) == 1 && len(n.Segs[0].Inputs) > 4 {
				pick = e
			}
		}
		if pick.Err != nil {
			t.Fatal(pick.Err)
		}
		n = pick.Next
	}
	segs := fromChecker(n.Segs)
	if len(segs) != 2 {
		t.Fatalf("want a journal of two runs, got %d", len(segs))
	}
	if v := Replay(segs, kernelChecks()); v != nil {
		t.Fatal(v)
	}
	last := segs[1]
	s := last.Snapshot.Clone()
	for _, in := range last.Inputs {
		s.Step(in)
	}
	var a, b k.Enc
	a.State(&s)
	b.State(&n.K)
	if string(a.B) != string(b.B) {
		t.Fatal("replaying the journal didn't reach the checker's state")
	}
	t.Logf("two runs, %d + %d inputs, %d bytes; the replay reaches the same state",
		len(segs[0].Inputs), len(segs[1].Inputs), len(Encode(segs)))
}
