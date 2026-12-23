package kernel

import (
	"slices"
	"testing"
	"time"

	"github.com/Aqothy/maiD/internal/core/model"
)

// provider answers every effect as a well-behaved provider and supervisor would: processes
// start, sessions open, a prompt is taken and its turn ends at once, releases and stops end what
// they name. Each step runs with the self-checks the daemon runs (Contained with Asserts).
type provider struct {
	tb   testing.TB
	s    *State
	seq  int
	turn model.TurnID
	keep bool // turns keep running instead of ending at once
	todo []model.Effect
	took []time.Duration
}

// history makes n threads on one instance (shared: one process for all, as Codex), each with
// a turn that ran and ended, under the daemon's bounds: so all but the warm set's sessions are
// released, as after a day's use.
func history(tb testing.TB, n int, shared bool) *provider {
	s := New(n, 0, 1, shared)
	s.ContinueWithin = 1 << 40
	s.IdleAfter, s.WarmMax, s.MaxRunning, s.HopLimit = 60, 8, 4, 8
	w := &provider{tb: tb, s: &s}
	for t := range n {
		w.send(model.ThreadID(t))
	}
	w.took = w.took[:0]
	return w
}

func (w *provider) step(in model.Input) model.Batch {
	t0 := time.Now()
	b, err := w.s.Contained(in, (*State).Asserts)
	w.took = append(w.took, time.Since(t0))
	if err != nil {
		w.tb.Fatal(err)
	}
	w.todo = append(w.todo, b.Effects...)
	return b
}

// send sends a message to t and answers everything that follows until the kernel waits.
func (w *provider) send(t model.ThreadID) {
	w.seq++
	w.step(model.Input{Kind: model.ICommand, Seq: w.seq, Cmd: model.CSend, Thread: t, Part: model.NoPart,
		Delivery: model.DeliveryID(len(w.s.Deliveries))})
	w.settle()
}

func (w *provider) settle() {
	for len(w.todo) > 0 {
		e := w.todo[0]
		w.todo = w.todo[1:]
		ev := func(in model.Input) {
			in.Kind, in.Slot, in.Gen, in.Part, in.Effect = model.IEvent, e.Slot, e.Gen, e.Part, e.ID
			w.step(in)
		}
		switch e.Kind {
		case model.EStart:
			w.step(model.Input{Kind: model.IProcStarted, Slot: e.Slot, Gen: e.Gen, Caps: model.Caps{Steer: true, Resumable: true}})
		case model.EStop, model.EKill:
			w.step(model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen})
		case model.EOpen:
			ev(model.Input{Ev: model.EvOpened})
		case model.EPrompt:
			if e.Steer {
				ev(model.Input{Ev: model.EvAccepted, Turn: e.Turn})
				break
			}
			w.turn++
			ev(model.Input{Ev: model.EvAccepted, Turn: w.turn})
			if !w.keep {
				w.step(model.Input{Kind: model.IEvent, Slot: e.Slot, Gen: e.Gen, Part: e.Part, Ev: model.EvTurnEnded, Turn: w.turn})
			}
		case model.ERelease:
			ev(model.Input{Ev: model.EvDone})
			if w.s.perSession(e.Part) {
				w.step(model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen}) // it exits at stdin EOF
			}
		default:
			ev(model.Input{Ev: model.EvDone})
		}
	}
}

func p99(ds []time.Duration) time.Duration {
	ds = slices.Clone(ds)
	slices.Sort(ds)
	return ds[len(ds)*99/100]
}

// BenchmarkSend measures every step of a message to a thread whose session was released,
// among 10,000 threads: the open, the turn, and the warm set releasing the oldest session.
func BenchmarkSend(b *testing.B) {
	for _, shared := range []bool{false, true} {
		name := map[bool]string{false: "per-session", true: "shared"}[shared]
		b.Run(name, func(b *testing.B) {
			w := history(b, 10_000, shared)
			b.ResetTimer()
			for i := range b.N {
				w.send(model.ThreadID(i * 7919 % 10_000))
			}
			b.StopTimer()
			b.ReportMetric(float64(p99(w.took).Nanoseconds()), "p99-ns/step")
		})
	}
}

// BenchmarkTick measures the clock's tick among 10,000 threads.
func BenchmarkTick(b *testing.B) {
	w := history(b, 10_000, true)
	b.ResetTimer()
	for range b.N {
		w.step(model.Input{Kind: model.ITick, At: w.s.Now + 1})
		w.settle()
	}
	b.StopTimer()
	b.ReportMetric(float64(p99(w.took).Nanoseconds()), "p99-ns/step")
}

// BenchmarkDelta measures a streamed delta among 10,000 threads.
func BenchmarkDelta(b *testing.B) {
	w := history(b, 10_000, true)
	w.keep = true
	w.send(0)
	slot := w.s.Parts[0].Slot
	ev := model.Input{Kind: model.IEvent, Slot: slot, Gen: w.s.Procs[slot].Gen, Part: 0, Item: 1, Turn: w.turn}
	ev.Ev = model.EvItem
	w.step(ev)
	ev.Ev, ev.Text = model.EvAppend, "token "
	in := ev
	w.took = w.took[:0]
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		w.step(in)
	}
	b.StopTimer()
	b.ReportMetric(float64(p99(w.took).Nanoseconds()), "p99-ns/step")
}

// BenchmarkTreeSend measures sending into a 16-thread subagent tree under MaxRunning.
func BenchmarkTreeSend(b *testing.B) {
	s := New(1, 0, 1, true)
	s.ContinueWithin = 1 << 40
	s.IdleAfter, s.WarmMax, s.MaxRunning, s.HopLimit = 60, 8, 4, 8
	w := &provider{tb: b, s: &s}
	for child := model.ThreadID(1); child < 16; child++ {
		w.seq++
		w.step(model.Input{Kind: model.ICommand, Seq: w.seq, Cmd: model.CSpawn, Part: 0, Thread: child, Instance: 0})
		w.settle()
	}
	w.took = w.took[:0]
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		w.send(model.ThreadID(i % 16))
	}
	b.StopTimer()
	b.ReportMetric(float64(p99(w.took).Nanoseconds()), "p99-ns/step")
}

// BenchmarkFanOut measures an agent that calls 100 subagents at once, four of which may run at
// a time, until all have answered.
func BenchmarkFanOut(b *testing.B) {
	for range b.N {
		s := New(1, 0, 1, true)
		s.IdleAfter, s.ContinueWithin, s.WarmMax, s.MaxRunning, s.HopLimit = 60, 1<<40, 8, 4, 8
		w := &provider{tb: b, s: &s, keep: true}
		w.send(0)
		for child := model.ThreadID(1); child <= 100; child++ {
			w.step(model.Input{Kind: model.IAgent, Slot: s.Parts[0].Slot, Gen: 1, Key: int(child), Thread: child})
		}
		w.settle()
		for done := 0; done < 100; {
			for p := 1; p < len(s.Parts); p++ {
				if r := s.Parts[p].Running; r != 0 {
					w.step(model.Input{Kind: model.IEvent, Slot: s.Parts[p].Slot, Gen: 1, Part: model.ParticipantID(p), Ev: model.EvTurnEnded, Turn: r})
					w.settle()
					done++
				}
			}
		}
	}
}

// TestStepCostFlat fails if a step's cost grows with the number of threads: the median step of
// the same work among 10,000 threads must stay within a small factor of it among 1,000. A rule
// that scans every thread or participant makes it about ten times slower.
func TestStepCostFlat(t *testing.T) {
	if testing.Short() {
		t.Skip("builds 11,000 threads")
	}
	median := func(n int, shared bool) time.Duration {
		w := history(t, n, shared)
		for i := range 500 {
			w.send(model.ThreadID(i * 7919 % n))
			w.step(model.Input{Kind: model.ITick, At: w.s.Now + 1})
			w.settle()
		}
		slices.Sort(w.took)
		return w.took[len(w.took)/2]
	}
	for _, shared := range []bool{false, true} {
		small, large := median(1_000, shared), median(10_000, shared)
		t.Logf("shared=%v: median step %v among 1,000 threads, %v among 10,000", shared, small, large)
		if large > 4*small {
			t.Errorf("shared=%v: median step %v among 10,000 threads, %v among 1,000", shared, large, small)
		}
	}
}
