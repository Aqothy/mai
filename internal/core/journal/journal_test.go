package journal

import (
	"bytes"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/kernel/check"
	"github.com/Aqothy/maiD/internal/core/model"
)

// TestMain caps the heap as the checker's own tests do (check.MaxHeap).
func TestMain(m *testing.M) {
	debug.SetMemoryLimit(int64(check.MaxHeap))
	os.Exit(m.Run())
}

// kernelChecks are the assertions the daemon itself can run on a replay: the kernel's
// self-checks, and that no command is acknowledged as applied twice. None needs the world.
func kernelChecks() Check {
	acked := map[[2]int]int{}
	return func(s *k.State, in model.Input, b model.Batch) error {
		if err := s.Asserts(b); err != nil {
			return err
		}
		for _, r := range b.Replies {
			if r.Result == model.ROK && !r.Replay {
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
	var a, b model.Enc
	s.Encode(&a)
	n.K.Encode(&b)
	if string(a.B) != string(b.B) {
		t.Fatal("replaying the journal didn't reach the checker's state")
	}
	t.Logf("two runs, %d + %d inputs, %d bytes; the replay reaches the same state",
		len(segs[0].Inputs), len(segs[1].Inputs), len(Encode(segs)))
}

// TestRedacted checks that a journal file holds no content, and that its replay makes the same
// decisions as the run it records: the same effects, and texts that match where the run's did.
func TestRedacted(t *testing.T) {
	s := k.New(1, 1, 1, false)
	ins := []model.Input{
		{Kind: model.ICommand, Seq: 1, Cmd: model.CConfig, Part: 0, Settings: []model.Setting{{ID: "model", Value: "secret-model"}}},
		{Kind: model.ICommand, Seq: 2, Cmd: model.CSend, Part: 0, Delivery: 1},
		{Kind: model.IProcStarted, Slot: 0, Gen: 1},
		{Kind: model.IEvent, Ev: model.EvOpened, Slot: 0, Gen: 1, Part: 0, Effect: 2,
			Settings: []model.Setting{{ID: "model", Value: "secret-model"}}},
		{Kind: model.IEvent, Ev: model.EvItem, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: "secret-fields"},
		{Kind: model.IEvent, Ev: model.EvAppend, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: "secret answer"},
		{Kind: model.ICommand, Seq: 3, Cmd: model.CUpdate, Thread: 0, Fields: model.FieldTitle, Text: "secret-title"},
	}
	segs := []Segment{{Snapshot: s.Clone(), Inputs: ins}}
	mid := s.Clone() // snapshots with effects, and what they carry, in flight
	for _, in := range ins {
		mid.Step(in)
		if bytes.Contains(Encode([]Segment{{Snapshot: mid}}), []byte("secret")) {
			t.Fatalf("after %+v, the journal file holds what an effect carries", in)
		}
	}
	file := Encode(segs)
	if bytes.Contains(file, []byte("secret")) {
		t.Fatalf("the journal file holds content: %q", file)
	}
	got, err := Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	var effects [2][]model.EKind
	for i, seg := range [][]model.Input{ins, got[0].Inputs} {
		r := s.Clone()
		for _, in := range seg {
			for _, e := range r.Step(in).Effects {
				effects[i] = append(effects[i], e.Kind)
			}
		}
		if pt := r.Parts[0]; len(pt.Pending) != 0 || len(pt.Settings) != 1 || r.Items[1].Len != len("secret answer") {
			t.Fatalf("replay %d: participant %+v, item length %d", i, pt, r.Items[1].Len)
		}
	}
	if !slices.Equal(effects[0], effects[1]) {
		t.Fatalf("effects %v, replayed %v", effects[0], effects[1])
	}
	// Large appends redact to a varint length rather than writing N placeholder bytes.
	huge := strings.Repeat("secret", 10_000)
	bigSeg := []Segment{{Snapshot: s.Clone(), Inputs: []model.Input{
		{Kind: model.IEvent, Ev: model.EvItem, Slot: 0, Gen: 1, Part: 0, Item: 1},
		{Kind: model.IEvent, Ev: model.EvAppend, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: huge},
	}}}
	if encoded := Encode(bigSeg); len(encoded) > 4096 {
		t.Fatalf("redacted journal with 60 KiB append took %d bytes; want compact length encoding", len(encoded))
	}
}
