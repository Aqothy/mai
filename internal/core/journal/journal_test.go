package journal

import (
	"bytes"
	"errors"
	"hash/fnv"
	"math/rand/v2"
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

// recorded walks a scope at random, its daemon crashing after the first run took 20 inputs, if
// it may, and returns the journal of its runs with the kernel's last state.
func recorded(name string) ([]Segment, *k.State) {
	scopes := check.Scopes()
	cfg := scopes[slices.IndexFunc(scopes, func(c check.Config) bool { return c.Name == name })]
	cfg.Journal = true
	r := rand.New(rand.NewPCG(1, 0))
	n := check.Initial(&cfg)
	for succ := slices.Concat(check.Successors(&cfg, n, true)...); len(succ) > 0; succ = slices.Concat(check.Successors(&cfg, n, true)...) {
		e := succ[r.IntN(len(succ))]()
		if len(e.Next.Segs) > len(n.Segs) && len(n.Segs[0].Inputs) < 20 {
			e = succ[0]() // the crash is offered last
		}
		n = e.Next
	}
	var out []Segment
	for _, s := range n.Segs {
		out = append(out, Segment(s))
	}
	return out, &n.K.State
}

// A journal of two daemon runs replays to the state the kernel reached, and survives its file
// format but for the content that is taken out.
func TestReplayAcrossCrash(t *testing.T) {
	segs, end := recorded("codex/tree+crash+answer")
	if len(segs) != 2 {
		t.Fatalf("a journal of %d runs, want 2", len(segs))
	}
	if v := Replay(segs, func(s *k.State, _ model.Input, b model.Batch) error { return s.Asserts(b) }); v != nil {
		t.Fatal(v)
	}
	var e model.Enc
	end.Encode(&e)
	h := fnv.New64a()
	h.Write(e.B)
	if prints := Fingerprints(segs); prints[len(prints)-1] != h.Sum64() {
		t.Fatal("replaying the journal didn't reach the kernel's state")
	}
	got, err := Decode(Encode(segs))
	if err != nil || !slices.Equal(Fingerprints(got), Fingerprints(Redact(segs))) {
		t.Fatalf("the journal didn't survive its file format: %v", err)
	}
}

// A bug report replays to the failure it reports, at its last input, and shrinks to the few
// inputs that make it.
func TestReportAndMinimize(t *testing.T) {
	segs, _ := recorded("codex/one+view+tick+answer")
	bug := errors.New("a turn ended")
	newCheck := func() Check {
		return func(s *k.State, _ model.Input, b model.Batch) error {
			if len(s.Threads[0].Log) > 0 {
				return bug
			}
			return s.Asserts(b)
		}
	}
	v := Replay(segs, newCheck())
	if v == nil {
		t.Fatal("no turn ended")
	}
	r := Report{Check: v.Err.Error(), Journal: Segment{segs[0].Snapshot, segs[0].Inputs[:v.Step+1]}, Frozen: []model.ThreadID{0}}
	got, err := DecodeReport(r.Encode())
	if err != nil || got.Check != r.Check || !slices.Equal(got.Frozen, r.Frozen) {
		t.Fatalf("the report didn't survive its file format: %+v, %v", got, err)
	}
	if w := Replay([]Segment{got.Journal}, newCheck()); w == nil || w.Step != v.Step || !errors.Is(w.Err, bug) {
		t.Fatalf("the report replays to %v, want %v", w, v)
	}
	small := Minimize(got.Journal, newCheck).Inputs
	for i := range small {
		if v := Replay([]Segment{{segs[0].Snapshot, slices.Delete(slices.Clone(small), i, i+1)}}, newCheck()); v != nil && errors.Is(v.Err, bug) {
			t.Fatalf("input %d of %d isn't needed", i, len(small))
		}
	}
	if len(small) == len(got.Journal.Inputs) {
		t.Fatalf("none of %d inputs was dropped", len(small))
	}
}

// TestRedacted checks that a journal file holds no content, and that its replay makes the same
// decisions as the run it records: the same effects, and texts that match where the run's did.
func TestRedacted(t *testing.T) {
	s := k.New(1, 1, 1, false)
	s.IdleAfter = 1 << 40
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
	for _, in := range append(ins, model.Input{Kind: model.IEvent, Ev: model.EvTitle, Slot: 0, Gen: 1, Part: 0, Text: "secret name"}) {
		mid.Step(in)
		var was, is model.Enc
		mid.Encode(&was)
		if bytes.Contains(Encode([]Segment{{Snapshot: mid}}), []byte("secret")) {
			t.Fatalf("after %+v, the journal file holds content", in)
		}
		if mid.Encode(&is); !bytes.Equal(was.B, is.B) {
			t.Fatalf("after %+v, writing the journal changed the state", in)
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
	// A long append is its length.
	huge := strings.Repeat("secret", 10_000)
	bigSeg := []Segment{{Snapshot: s.Clone(), Inputs: []model.Input{
		{Kind: model.IEvent, Ev: model.EvItem, Slot: 0, Gen: 1, Part: 0, Item: 1},
		{Kind: model.IEvent, Ev: model.EvAppend, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: huge},
	}}}
	if encoded := Encode(bigSeg); len(encoded) > 4096 {
		t.Fatalf("redacted journal with 60 KiB append took %d bytes; want compact length encoding", len(encoded))
	}
}
