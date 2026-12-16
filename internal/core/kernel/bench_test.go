package kernel

import (
	"slices"
	"testing"
	"time"

	"github.com/Aqothy/maiD/internal/core/model"
)

// busy makes a state of n threads on one shared process, each with one finished turn, and
// thread 0 with a turn running that streams item 1.
func busy(tb testing.TB, n int) State {
	s := New(n, n+1, 1, true)
	check := func(b model.Batch) model.Batch {
		if err := s.Asserts(s.undo.deliveries.n, b); err != nil {
			tb.Fatal(err)
		}
		return b
	}
	cmd := func(in model.Input) model.Batch {
		in.Kind, in.Seq = model.ICommand, s.Clients[0].LastSeq+1
		return check(s.Step(in))
	}
	ev := func(in model.Input) model.Batch {
		in.Kind, in.Slot, in.Gen = model.IEvent, 0, 1
		return check(s.Step(in))
	}
	turn := model.TurnID(0)
	run := func(t model.ThreadID, d model.DeliveryID, b model.Batch) {
		i := slices.IndexFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EOpen && e.Thread == t })
		b = ev(model.Input{Ev: model.EvOpened, Part: model.ParticipantID(t), Effect: b.Effects[i].ID})
		turn++
		ev(model.Input{Ev: model.EvAccepted, Part: model.ParticipantID(t), Effect: b.Effects[0].ID, Delivery: d, Turn: turn})
	}
	cmd(model.Input{Cmd: model.CSend, Part: 0, Delivery: 1})
	b := check(s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1}))
	run(0, 1, b)
	for t := 1; t < n; t++ {
		b := cmd(model.Input{Cmd: model.CSend, Part: model.ParticipantID(t), Delivery: model.DeliveryID(t + 1)})
		run(model.ThreadID(t), model.DeliveryID(t+1), b)
		ev(model.Input{Ev: model.EvTurnEnded, Part: model.ParticipantID(t), Turn: turn})
	}
	ev(model.Input{Ev: model.EvItem, Part: 0, Item: 1, Turn: 1, ItemKind: model.ItemMessage})
	return s
}

func delta() model.Input {
	return model.Input{Kind: model.IEvent, Ev: model.EvAppend, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: "token "}
}

func contained(s *State, in model.Input) error {
	_, err := s.Contained(in, func(s *State, before int, b model.Batch) error { return s.Asserts(before, b) })
	return err
}

// BenchmarkDelta measures a streamed delta's step with the self-checks the daemon runs on it,
// among 2,000 threads, and reports its p99.
func BenchmarkDelta(b *testing.B) {
	s := busy(b, 2000)
	in := delta()
	ds := make([]time.Duration, 0, b.N)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		t0 := time.Now()
		if err := contained(&s, in); err != nil {
			b.Fatal(err)
		}
		ds = append(ds, time.Since(t0))
	}
	b.StopTimer()
	slices.Sort(ds)
	b.ReportMetric(float64(ds[len(ds)*99/100].Nanoseconds()), "p99-ns")
}
