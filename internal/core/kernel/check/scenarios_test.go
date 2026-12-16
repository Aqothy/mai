package check

import (
	"errors"
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
)

func boot(s *k.State, seq int, to k.ParticipantID, delivery k.DeliveryID) k.Batch {
	return s.Step(k.Input{Kind: k.ICommand, Seq: seq, Cmd: k.CSend, Part: to, Delivery: delivery})
}

func has(b k.Batch, kind k.EKind) bool {
	for _, e := range b.Effects {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

func effect(b k.Batch, kind k.EKind) k.Effect {
	for _, e := range b.Effects {
		if e.Kind == kind {
			return e
		}
	}
	panic("no such effect")
}

// running starts thread 0's process, opens its session and accepts delivery 1 as turn 1.
func running(s *k.State) {
	boot(s, 1, 0, 1)
	b := s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 1})
	b = s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvOpened, Effect: effect(b, k.EOpen).ID})
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvAccepted, Effect: effect(b, k.EPrompt).ID, Delivery: 1, Turn: 1})
}

// An agent hung before it accepted the Prompt: Force stop still kills it.
func TestForceHungBeforeAccept(t *testing.T) {
	s := k.New(1, 1, 1, false)
	boot(&s, 1, 0, 1)
	b := s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 1})
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvOpened, Effect: b.Effects[0].ID})
	if s.Deliveries[1].State != k.DDispatching || s.Parts[0].Running != 0 {
		t.Fatalf("setup: d1 %v, running %d", s.Deliveries[1].State, s.Parts[0].Running)
	}
	s.Step(k.Input{Kind: k.ICommand, Seq: 2, Cmd: k.CStop, Thread: 0})
	if b := s.Step(k.Input{Kind: k.ICommand, Seq: 3, Cmd: k.CStop, Thread: 0, Force: true}); !has(b, k.EKill) {
		t.Fatalf("Force stop issued %v, want a kill", b.Effects)
	}
	// The message is checked once, against the agent's record, on a new process.
	if b := s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1}); s.Deliveries[1].State != k.DUncertain || !has(b, k.EStart) {
		t.Fatalf("after the kill: d1 %v, effects %v", s.Deliveries[1].State, b.Effects)
	}
}

// A shared process hung while another thread's Prompt was out: the kill doesn't wait for
// that Prompt.
func TestForceSharedSiblingDispatching(t *testing.T) {
	s := k.New(2, 2, 1, true)
	boot(&s, 1, 0, 1)
	b := s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 1})
	b = s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvOpened, Effect: b.Effects[0].ID})
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvAccepted, Effect: b.Effects[0].ID, Delivery: 1, Turn: 1})
	b = boot(&s, 2, 1, 2)
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 1, Ev: k.EvOpened, Effect: b.Effects[0].ID})
	if s.Deliveries[2].State != k.DDispatching {
		t.Fatalf("setup: d2 %v", s.Deliveries[2].State)
	}
	s.Step(k.Input{Kind: k.ICommand, Seq: 3, Cmd: k.CStop, Thread: 0})
	if b := s.Step(k.Input{Kind: k.ICommand, Seq: 4, Cmd: k.CStop, Thread: 0, Force: true}); !has(b, k.EKill) {
		t.Fatalf("Force stop issued %v, want a kill", b.Effects)
	}
	b = s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1})
	// t1's work is cut as by a crash: its message is checked once on the next process, and
	// nothing else is sent to it until the check answers.
	if s.Deliveries[2].State != k.DUncertain || s.Parts[1].Cut != k.CutMessage || !has(b, k.EStart) {
		t.Fatalf("after the kill: d2 %v, t1 cut %v, effects %v", s.Deliveries[2].State, s.Parts[1].Cut, b.Effects)
	}
}

// Force stop followed by a new message while the kill runs: the killed process's end is the
// person's doing, so nothing is checked, continued or held, and the message starts the next
// process at once.
func TestForceThenSendDuringKillProceedsOnExit(t *testing.T) {
	s := k.New(1, 2, 1, false)
	running(&s)
	s.Step(k.Input{Kind: k.ICommand, Seq: 2, Cmd: k.CStop, Thread: 0})
	if b := s.Step(k.Input{Kind: k.ICommand, Seq: 3, Cmd: k.CStop, Thread: 0, Force: true}); !has(b, k.EKill) {
		t.Fatalf("Force stop issued %v, want EKill", b.Effects)
	}
	s.Step(k.Input{Kind: k.ICommand, Seq: 4, Cmd: k.CSend, Part: 0, Delivery: 2})
	b := s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1})
	if th := s.Threads[0]; th.Hold != k.HoldNone || s.Parts[0].Cut != k.CutNone || !has(b, k.EStart) {
		t.Fatalf("after the killed process exited: hold %v cut %v effects %v, want none, none and EStart", th.Hold, s.Parts[0].Cut, b.Effects)
	}
}

// Open returning EvFailed resets the session, holds the thread (openFailed), and politely
// shuts down the unused process; sending the waiting message now is the retry.
func TestOpenFailedResetsSessionAndHolds(t *testing.T) {
	s := k.New(1, 1, 1, false)
	boot(&s, 1, 0, 1)
	b := s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 1})
	b = s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvFailed, Effect: b.Effects[0].ID})
	if s.Parts[0].Session != k.SNone || s.Threads[0].Hold != k.HoldOpenFailed || !has(b, k.EStop) {
		t.Fatalf("after EOpen EvFailed: session=%v hold=%v effects=%v, want SNone, openFailed, and EStop",
			s.Parts[0].Session, s.Threads[0].Hold, b.Effects)
	}
	s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1})
	b = s.Step(k.Input{Kind: k.ICommand, Seq: 2, Cmd: k.CSendNow, Delivery: 1})
	if s.Threads[0].Hold != k.HoldNone || !has(b, k.EStart) {
		t.Fatalf("after send now: hold=%v effects=%v, want none and EStart", s.Threads[0].Hold, b.Effects)
	}
	b = s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 2})
	if !has(b, k.EOpen) {
		t.Fatalf("after ProcStarted(gen=2): effects=%v, want EOpen", b.Effects)
	}
}

// Per-session ERelease EvDone arriving before IProcExited must not send EOpen to the dying
// process; the new message waits for IProcExited and opens on the next generation.
func TestReleaseEvDoneBeforeProcExitedWaitsForNextProc(t *testing.T) {
	s := k.New(1, 2, 1, false)
	s.Resumable = true
	s.IdleAfter = 1
	running(&s)
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvTurnEnded, Turn: 1})
	b := s.Step(k.Input{Kind: k.ITick})
	if !has(b, k.ERelease) {
		t.Fatalf("expected ERelease, got %v", b.Effects)
	}
	relID := b.Effects[0].ID
	boot(&s, 2, 0, 2)
	b = s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvDone, Effect: relID})
	if has(b, k.EOpen) {
		t.Fatalf("sent EOpen to dying gen=1 process: %v", b.Effects)
	}
	b = s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1})
	if !has(b, k.EStart) || s.Procs[0].Gen != 2 {
		t.Fatalf("after IProcExited: gen=%d effects=%v, want gen=2 and EStart", s.Procs[0].Gen, b.Effects)
	}
}

// Sending a held message now puts it at the front of the queue, ahead of messages queued
// behind it before the crash.
func TestSendNowPrependsAheadOfQueued(t *testing.T) {
	s := k.New(1, 2, 1, false)
	s.NoHistory = true
	boot(&s, 1, 0, 1)
	boot(&s, 2, 0, 2)
	b := s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 1})
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: k.EvOpened, Effect: b.Effects[0].ID})
	// d1 is DDispatching, d2 is DQueued behind it. The process crashes: d1 may not have arrived.
	s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1})
	if d := s.Deliveries[1]; d.State != k.DHeld || d.Held != k.HeldMaybe || len(s.Threads[0].Queue) != 1 || s.Threads[0].Hold != k.HoldCut {
		t.Fatalf("setup: d1=%v/%v queue=%v hold=%v", d.State, d.Held, s.Threads[0].Queue, s.Threads[0].Hold)
	}
	s.Step(k.Input{Kind: k.ICommand, Seq: 3, Cmd: k.CSendNow, Delivery: 1})
	if q := s.Threads[0].Queue; len(q) != 2 || q[0] != 1 || q[1] != 2 || s.Deliveries[1].Resends != 1 {
		t.Fatalf("after send now: queue=%v resends=%d, want [1 2] and 1", q, s.Deliveries[1].Resends)
	}
}

// A cut turn the agent's record shows unfinished is continued by maiD once, ahead of what was
// queued; cut again before it finished, the thread waits for its person.
func TestAutoContinueOnce(t *testing.T) {
	s := k.New(1, 2, 1, false)
	running(&s)
	boot(&s, 2, 0, 2)
	s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1})
	if s.Parts[0].Cut != k.CutTurn {
		t.Fatalf("after the death: cut %v, want CutTurn", s.Parts[0].Cut)
	}
	b := s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 2})
	probe := effect(b, k.EProbe)
	b = s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: k.EvProbed, Effect: probe.ID, Finished: false})
	q := s.Threads[0].Queue
	if len(q) != 2 || s.Deliveries[q[0]].Kind != k.DContinue || q[1] != 2 || !s.Parts[0].AutoContinued {
		t.Fatalf("after the check: queue %v, want the Continue ahead of d2", q)
	}
	cont := q[0]
	b = s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: k.EvOpened, Effect: effect(b, k.EOpen).ID})
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: k.EvAccepted, Effect: effect(b, k.EPrompt).ID, Delivery: cont, Turn: 2})
	// Cut again before the continued work finished: checked once more, then left to the person.
	s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 2})
	b = s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 3})
	s.Step(k.Input{Kind: k.IEvent, Slot: 0, Gen: 3, Part: 0, Ev: k.EvProbed, Effect: effect(b, k.EProbe).ID, Finished: false})
	if th := s.Threads[0]; th.Hold != k.HoldCut || len(th.Queue) != 1 || th.Queue[0] != 2 {
		t.Fatalf("after the second cut: hold %v queue %v, want cut and d2 waiting", th.Hold, th.Queue)
	}
}

// A process that exits while opening a session, not killed or stopped by maiD, holds the
// thread as openFailed instead of starting the agent again: a provider that dies on every
// start can't restart-loop.
func TestOpenDeathHolds(t *testing.T) {
	s := k.New(1, 1, 1, false)
	boot(&s, 1, 0, 1)
	s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 1})
	b := s.Step(k.Input{Kind: k.IProcExited, Slot: 0, Gen: 1})
	if s.Threads[0].Hold != k.HoldOpenFailed || has(b, k.EStart) {
		t.Fatalf("hold %v effects %v, want openFailed and no new process", s.Threads[0].Hold, b.Effects)
	}
}

// A frozen thread: the failed step is undone, only the threads it touched freeze, the
// command's result says so, a per-session process is ended, and the others carry on.
func TestContainedFreezesOnlyTouchedThreads(t *testing.T) {
	s := k.New(2, 3, 1, false)
	boot(&s, 1, 0, 1)
	boot(&s, 2, 1, 2)
	s.Step(k.Input{Kind: k.IProcStarted, Slot: 0, Gen: 1})
	s.Step(k.Input{Kind: k.IProcStarted, Slot: 1, Gen: 1})
	before := s.Clone()
	failOn1 := func(s *k.State, _ int, _ k.Batch) error {
		if len(s.Threads[1].Queue) > 1 {
			return errors.New("seeded self-check failure")
		}
		return nil
	}
	b, err := s.Contained(k.Input{Kind: k.ICommand, Seq: 3, Cmd: k.CSend, Part: 1, Delivery: 3}, failOn1)
	if err == nil || s.Threads[1].Hold != k.HoldFrozen || s.Deliveries[3].State != k.DNone {
		t.Fatalf("err %v, t1 hold %v, d3 %v: want a frozen t1 and the send undone", err, s.Threads[1].Hold, s.Deliveries[3].State)
	}
	if len(b.Replies) != 1 || b.Replies[0].Result != k.RFrozen || s.Clients[0].LastSeq != 3 {
		t.Fatalf("replies %v, lastSeq %d: want the command answered frozen", b.Replies, s.Clients[0].LastSeq)
	}
	if !has(b, k.EKill) || s.Procs[1].KillGen != 1 {
		t.Fatalf("effects %v: want t1's per-session process ended", b.Effects)
	}
	var e1, e2 k.Enc
	e1.State(&k.State{Threads: before.Threads[:1], Parts: before.Parts[:1]})
	e2.State(&k.State{Threads: s.Threads[:1], Parts: s.Parts[:1]})
	if string(e1.B) != string(e2.B) {
		t.Fatal("t0 changed")
	}
	if b := s.Step(k.Input{Kind: k.ICommand, Seq: 4, Cmd: k.CSend, Part: 1, Delivery: 3}); b.Replies[0].Result != k.RFrozen {
		t.Fatalf("a frozen thread took a message: %v", b.Replies)
	}
	if b := s.Step(k.Input{Kind: k.ICommand, Seq: 5, Cmd: k.CRebuild, Thread: 1}); b.Replies[0].Result != k.ROK || s.Threads[1].Hold != k.HoldNone {
		t.Fatalf("rebuild: %v, hold %v", b.Replies, s.Threads[1].Hold)
	}
}
