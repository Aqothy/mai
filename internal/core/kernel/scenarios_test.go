package kernel

import (
	"errors"
	"slices"
	"testing"

	"github.com/Aqothy/maiD/internal/core/model"
)

func boot(s *State, seq int, to model.ParticipantID, delivery model.DeliveryID) model.Batch {
	return s.Step(model.Input{Kind: model.ICommand, Seq: seq, Cmd: model.CSend, Part: to, Delivery: delivery})
}

func has(b model.Batch, kind model.EKind) bool {
	for _, e := range b.Effects {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

func first(b model.Batch, kind model.EKind) model.Effect {
	for _, e := range b.Effects {
		if e.Kind == kind {
			return e
		}
	}
	panic("no such effect")
}

// running starts thread 0's process with caps, opens its session and accepts delivery 1 as turn 1.
func running(s *State, caps model.Caps) {
	boot(s, 1, 0, 1)
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1, Caps: caps})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: 1, Turn: 1})
}

// An agent hung before it accepted the Prompt: Force stop still kills it.
func TestForceHungBeforeAccept(t *testing.T) {
	s := New(1, 1, 1, false)
	boot(&s, 1, 0, 1)
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1, Caps: model.Caps{Resumable: true}})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvOpened, Effect: b.Effects[0].ID})
	if s.Deliveries[1].State != model.DDispatching || s.Parts[0].Running != 0 {
		t.Fatalf("setup: d1 %v, running %d", s.Deliveries[1].State, s.Parts[0].Running)
	}
	s.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CStop, Thread: 0})
	if b := s.Step(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CStop, Thread: 0, Force: true}); !has(b, model.EKill) {
		t.Fatalf("Force stop issued %v, want a kill", b.Effects)
	}
	// The message is checked once, against the agent's record, on a new process.
	if b := s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1}); s.Deliveries[1].State != model.DUncertain || !has(b, model.EStart) {
		t.Fatalf("after the kill: d1 %v, effects %v", s.Deliveries[1].State, b.Effects)
	}
}

// A shared process hung while another thread's Prompt was out: the kill doesn't wait for
// that Prompt.
func TestForceSharedSiblingDispatching(t *testing.T) {
	s := New(2, 2, 1, true)
	boot(&s, 1, 0, 1)
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1, Caps: model.Caps{Resumable: true}})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvOpened, Effect: b.Effects[0].ID})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvAccepted, Effect: b.Effects[0].ID, Delivery: 1, Turn: 1})
	b = boot(&s, 2, 1, 2)
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 1, Ev: model.EvOpened, Effect: b.Effects[0].ID})
	if s.Deliveries[2].State != model.DDispatching {
		t.Fatalf("setup: d2 %v", s.Deliveries[2].State)
	}
	s.Step(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CStop, Thread: 0})
	if b := s.Step(model.Input{Kind: model.ICommand, Seq: 4, Cmd: model.CStop, Thread: 0, Force: true}); !has(b, model.EKill) {
		t.Fatalf("Force stop issued %v, want a kill", b.Effects)
	}
	b = s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	// t1's work is cut as by a crash: its message is checked once on the next process, and
	// nothing else is sent to it until the check answers.
	if s.Deliveries[2].State != model.DUncertain || s.Parts[1].Cut != model.CutMessage || !has(b, model.EStart) {
		t.Fatalf("after the kill: d2 %v, t1 cut %v, effects %v", s.Deliveries[2].State, s.Parts[1].Cut, b.Effects)
	}
}

// Force stop followed by a new message while the kill runs: the killed process's end is the
// person's doing, so nothing is checked, continued or held, and the message starts the next
// process at once.
func TestForceThenSendDuringKillProceedsOnExit(t *testing.T) {
	s := New(1, 2, 1, false)
	running(&s, model.Caps{})
	s.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CStop, Thread: 0})
	if b := s.Step(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CStop, Thread: 0, Force: true}); !has(b, model.EKill) {
		t.Fatalf("Force stop issued %v, want EKill", b.Effects)
	}
	s.Step(model.Input{Kind: model.ICommand, Seq: 4, Cmd: model.CSend, Part: 0, Delivery: 2})
	b := s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	if th := s.Threads[0]; th.Hold != model.HoldNone || s.Parts[0].Cut != model.CutNone || !has(b, model.EStart) {
		t.Fatalf("after the killed process exited: hold %v cut %v effects %v, want none, none and EStart", th.Hold, s.Parts[0].Cut, b.Effects)
	}
}

// Open returning EvFailed resets the session, holds the thread (openFailed), and politely
// shuts down the unused process; sending the waiting message now is the retry.
func TestOpenFailedResetsSessionAndHolds(t *testing.T) {
	s := New(1, 1, 1, false)
	boot(&s, 1, 0, 1)
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvFailed, Effect: b.Effects[0].ID})
	if s.Parts[0].Session != model.SNone || s.Threads[0].Hold != model.HoldOpenFailed || !has(b, model.EStop) {
		t.Fatalf("after EOpen EvFailed: session=%v hold=%v effects=%v, want SNone, openFailed, and EStop",
			s.Parts[0].Session, s.Threads[0].Hold, b.Effects)
	}
	s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	b = s.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CSendNow, Delivery: 1})
	if s.Threads[0].Hold != model.HoldNone || !has(b, model.EStart) {
		t.Fatalf("after send now: hold=%v effects=%v, want none and EStart", s.Threads[0].Hold, b.Effects)
	}
	b = s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 2})
	if !has(b, model.EOpen) {
		t.Fatalf("after ProcStarted(gen=2): effects=%v, want EOpen", b.Effects)
	}
}

// Per-session ERelease EvDone arriving before IProcExited must not send EOpen to the dying
// process; the new message waits for IProcExited and opens on the next generation.
func TestReleaseEvDoneBeforeProcExitedWaitsForNextProc(t *testing.T) {
	s := New(1, 2, 1, false)
	s.IdleAfter = 1
	running(&s, model.Caps{Resumable: true})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	b := s.Step(model.Input{Kind: model.ITick})
	if !has(b, model.ERelease) {
		t.Fatalf("expected ERelease, got %v", b.Effects)
	}
	relID := b.Effects[0].ID
	boot(&s, 2, 0, 2)
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvDone, Effect: relID})
	if has(b, model.EOpen) {
		t.Fatalf("sent EOpen to dying gen=1 process: %v", b.Effects)
	}
	b = s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	if !has(b, model.EStart) || s.Procs[0].Gen != 2 {
		t.Fatalf("after IProcExited: gen=%d effects=%v, want gen=2 and EStart", s.Procs[0].Gen, b.Effects)
	}
}

// Sending a held message now puts it at the front of the queue, ahead of messages queued
// behind it before the crash.
func TestSendNowPrependsAheadOfQueued(t *testing.T) {
	s := New(1, 2, 1, false)
	boot(&s, 1, 0, 1)
	boot(&s, 2, 0, 2)
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1, Caps: model.Caps{NoHistory: true}})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvOpened, Effect: b.Effects[0].ID})
	// d1 is DDispatching, d2 is DQueued behind it. The process crashes: d1 may not have arrived.
	s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	if d := s.Deliveries[1]; d.State != model.DHeld || d.Held != model.HeldMaybe || len(s.Threads[0].Queue) != 1 || s.Threads[0].Hold != model.HoldCut {
		t.Fatalf("setup: d1=%v/%v queue=%v hold=%v", d.State, d.Held, s.Threads[0].Queue, s.Threads[0].Hold)
	}
	s.Step(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CSendNow, Delivery: 1})
	if q := s.Threads[0].Queue; len(q) != 2 || q[0] != 1 || q[1] != 2 || s.Deliveries[1].Resends != 1 {
		t.Fatalf("after send now: queue=%v resends=%d, want [1 2] and 1", q, s.Deliveries[1].Resends)
	}
}

// A cut turn the agent's record shows unfinished is continued by maiD once, ahead of what was
// queued; cut again before it finished, the thread waits for its person.
func TestAutoContinueOnce(t *testing.T) {
	s := New(1, 2, 1, false)
	running(&s, model.Caps{Resumable: true})
	boot(&s, 2, 0, 2)
	s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	if s.Parts[0].Cut != model.CutTurn {
		t.Fatalf("after the death: cut %v, want CutTurn", s.Parts[0].Cut)
	}
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 2, Caps: model.Caps{Resumable: true}})
	probe := first(b, model.EProbe)
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvProbed, Effect: probe.ID, Finished: false})
	q := s.Threads[0].Queue
	if len(q) != 2 || s.Deliveries[q[0]].Kind != model.DContinue || q[1] != 2 || !s.Parts[0].AutoContinued {
		t.Fatalf("after the check: queue %v, want the Continue ahead of d2", q)
	}
	cont := q[0]
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: cont, Turn: 2})
	// Cut again before the continued work finished: checked once more, then left to the person.
	s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 2})
	b = s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 3, Caps: model.Caps{Resumable: true}})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 3, Part: 0, Ev: model.EvProbed, Effect: first(b, model.EProbe).ID, Finished: false})
	if th := s.Threads[0]; th.Hold != model.HoldCut || len(th.Queue) != 1 || th.Queue[0] != 2 {
		t.Fatalf("after the second cut: hold %v queue %v, want cut and d2 waiting", th.Hold, th.Queue)
	}
}

// A process that exits while opening a session, not killed or stopped by maiD, holds the
// thread as openFailed instead of starting the agent again: a provider that dies on every
// start can't restart-loop.
func TestOpenDeathHolds(t *testing.T) {
	s := New(1, 1, 1, false)
	boot(&s, 1, 0, 1)
	s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1})
	b := s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	if s.Threads[0].Hold != model.HoldOpenFailed || has(b, model.EStart) {
		t.Fatalf("hold %v effects %v, want openFailed and no new process", s.Threads[0].Hold, b.Effects)
	}
}

// A frozen thread: the failed step is undone, only the threads it touched freeze, the
// command's result says so, a per-session process is ended, and the others carry on.
func TestContainedFreezesOnlyTouchedThreads(t *testing.T) {
	s := New(2, 3, 1, false)
	boot(&s, 1, 0, 1)
	boot(&s, 2, 1, 2)
	s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1})
	s.Step(model.Input{Kind: model.IProcStarted, Slot: 1, Gen: 1})
	before := s.Clone()
	failOn1 := func(s *State, _ model.Batch) error {
		if len(s.Threads[1].Queue) > 1 {
			return errors.New("seeded self-check failure")
		}
		return nil
	}
	b, err := s.Contained(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CSend, Part: 1, Delivery: 3}, failOn1)
	if err == nil || s.Threads[1].Hold != model.HoldFrozen || s.Deliveries[3].State != model.DNone {
		t.Fatalf("err %v, t1 hold %v, d3 %v: want a frozen t1 and the send undone", err, s.Threads[1].Hold, s.Deliveries[3].State)
	}
	if len(b.Replies) != 1 || b.Replies[0].Result != model.RFrozen || s.Clients[0].LastSeq != 3 {
		t.Fatalf("replies %v, lastSeq %d: want the command answered frozen", b.Replies, s.Clients[0].LastSeq)
	}
	if !has(b, model.EKill) || s.Procs[1].KillGen != 1 {
		t.Fatalf("effects %v: want t1's per-session process ended", b.Effects)
	}
	var e1, e2 model.Enc
	(&State{Threads: before.Threads[:1], Parts: before.Parts[:1]}).Encode(&e1)
	(&State{Threads: s.Threads[:1], Parts: s.Parts[:1]}).Encode(&e2)
	if string(e1.B) != string(e2.B) {
		t.Fatal("t0 changed")
	}
	if b := s.Step(model.Input{Kind: model.ICommand, Seq: 4, Cmd: model.CSend, Part: 1, Delivery: 3}); b.Replies[0].Result != model.RFrozen {
		t.Fatalf("a frozen thread took a message: %v", b.Replies)
	}
	if b := s.Step(model.Input{Kind: model.ICommand, Seq: 5, Cmd: model.CRebuild, Thread: 1}); b.Replies[0].Result != model.ROK || s.Threads[1].Hold != model.HoldNone {
		t.Fatalf("rebuild: %v, hold %v", b.Replies, s.Threads[1].Hold)
	}
}

// endTurn ends thread 0's turn 1, which running started.
func endTurn(s *State) {
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
}

// The person chooses model A, then B while A is on its way, and the agent refuses A: B still
// goes out.
func TestRefusedConfigKeepsANewerChoice(t *testing.T) {
	s := New(1, 1, 1, false)
	running(&s, model.Caps{})
	endTurn(&s)
	cfg := func(seq int, v string) model.Batch {
		return s.Step(model.Input{Kind: model.ICommand, Seq: seq, Cmd: model.CConfig, Part: 0,
			Settings: []model.Setting{{ID: "model", Value: v}}})
	}
	a := first(cfg(2, "A"), model.EConfigure)
	cfg(3, "B")
	b := s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvFailed, Effect: a.ID})
	if pt := s.Parts[0]; len(pt.Pending) != 1 || pt.Pending[0].Value != "B" || first(b, model.EConfigure).Settings[0].Value != "B" {
		t.Fatalf("after A was refused: %+v, effects %v", pt, b.Effects)
	}
}

// Connections end with the daemon: a thread a client showed before a restart isn't shown after
// it, so its session is released when idle.
func TestRestartClearsOpen(t *testing.T) {
	s := New(1, 1, 1, false)
	s.IdleAfter = 1
	s.Step(model.Input{Kind: model.IView, Thread: 0, Open: true})
	s.Step(model.Input{Kind: model.IRecovered})
	running(&s, model.Caps{Resumable: true})
	endTurn(&s)
	if b := s.Step(model.Input{Kind: model.ITick}); !has(b, model.ERelease) {
		t.Fatalf("open %v after the restart; tick effects %v", s.Threads[0].Open, b.Effects)
	}
}

// A release the provider refuses isn't tried again until the provider reports on the session
// A release the provider refuses counts as activity: the idle clock starts again.
func TestRefusedReleaseWaits(t *testing.T) {
	s := New(1, 1, 1, false)
	s.IdleAfter = 1
	running(&s, model.Caps{Resumable: true})
	endTurn(&s)
	rel := first(s.Step(model.Input{Kind: model.ITick}), model.ERelease)
	s.IdleAfter = 2
	if b := s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvFailed, Effect: rel.ID}); has(b, model.ERelease) {
		t.Fatal("released again at once after a refusal")
	}
	if b := s.Step(model.Input{Kind: model.ITick}); has(b, model.ERelease) {
		t.Fatal("released again before the idle clock ran out")
	}
	if b := s.Step(model.Input{Kind: model.ITick}); !has(b, model.ERelease) {
		t.Fatalf("not released once idle again: %v", b.Effects)
	}
}

// A person hands work to a new agent: the child starts on the person's brief, and its answer
// goes back to the participant that asked.
func TestPersonSpawn(t *testing.T) {
	s := New(1, 0, 1, false)
	b := s.Step(model.Input{Kind: model.ICommand, Seq: 1, Cmd: model.CSpawn, Part: 0, Thread: 1, Instance: 0})
	c := s.Threads[1]
	if b.Replies[0].Result != model.ROK || c.Parent != 0 || c.By != 0 || !c.Owes || len(c.Queue) != 1 ||
		s.Deliveries[c.Queue[0]].Kind != model.DPerson || !slices.Equal(s.Threads[0].Children, []model.ThreadID{1}) {
		t.Fatalf("result %v, child %+v", b.Replies[0].Result, c)
	}
	if b := s.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CSpawn, Part: 0, Thread: 1}); b.Replies[0].Result != model.RInvalid {
		t.Fatal("spawned onto a thread that exists")
	}
}

// A provider that can't reopen a session (ACP without session/load or session/resume) loses
// it with its process: the next message opens a new session and hands it every turn, the
// agent's own included.
func TestLostSessionHandsOverAll(t *testing.T) {
	s := New(1, 2, 1, false)
	running(&s, model.Caps{NoHistory: true})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	if pt := s.Parts[0]; pt.Seen != 0 || !pt.Lost || s.Threads[0].Hold != model.HoldNone {
		t.Fatalf("after the death: seen %d, lost %v, hold %v", pt.Seen, pt.Lost, s.Threads[0].Hold)
	}
	boot(&s, 2, 0, 2)
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 2, Caps: model.Caps{NoHistory: true}})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
	if e := first(b, model.EPrompt); e.Lo != 0 || e.Hi != 1 || !e.All {
		t.Fatalf("the next message carries %d..%d, all %v; want 0..1 with its own turn", e.Lo, e.Hi, e.All)
	}
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: 2, Turn: 2})
	if pt := s.Parts[0]; pt.Seen != 1 || pt.Lost {
		t.Fatalf("after it is taken: seen %d, lost %v", pt.Seen, pt.Lost)
	}
}

// The thread's title is the latest name, the agent's or the person's; a rename reaches the
// agent's session unless its process is being killed.
func TestTitleLatestWins(t *testing.T) {
	s := New(1, 1, 1, false)
	running(&s, model.Caps{})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTitle, Text: "agent's"})
	if s.Threads[0].Title != "agent's" {
		t.Fatalf("title %q after the agent named it", s.Threads[0].Title)
	}
	b := s.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CUpdate, Thread: 0, Fields: model.FieldTitle, Text: "mine"})
	if e := first(b, model.ETitle); s.Threads[0].Title != "mine" || e.Text != "mine" || e.Part != 0 {
		t.Fatalf("title %q, rename sent %+v", s.Threads[0].Title, e)
	}
	// Nothing goes into a process a Force stop is killing, and once the next session opens
	// the pending rename syncs to it so maiD and the provider never deviate.
	s.Step(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CStop, Thread: 0, Force: true})
	if b := s.Step(model.Input{Kind: model.ICommand, Seq: 4, Cmd: model.CUpdate, Thread: 0, Fields: model.FieldTitle, Text: "again"}); has(b, model.ETitle) {
		t.Fatalf("rename sent while killing: %v", b.Effects)
	}
	s.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	// Reopen on the next message: EvOpened triggers ETitle with "again".
	boot(&s, 5, 0, 2)
	b = s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 2})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
	if e := first(b, model.ETitle); e.Text != "again" || e.Part != 0 {
		t.Fatalf("after reopen: rename sent %+v, want again", e)
	}
	// Stale EvTitle arriving while a newer rename is pending must not overwrite the person's title.
	s.Step(model.Input{Kind: model.ICommand, Seq: 6, Cmd: model.CUpdate, Thread: 0, Fields: model.FieldTitle, Text: "newest"})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvTitle, Text: "stale-agent"})
	if s.Threads[0].Title != "newest" {
		t.Fatalf("stale EvTitle overwrote pending rename: %q", s.Threads[0].Title)
	}
	// Finishing the first ETitle ("again") leaves PendingTitle true and immediately sends "newest".
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvDone, Effect: first(b, model.ETitle).ID})
	if e := first(b, model.ETitle); e.Text != "newest" {
		t.Fatalf("newer rename after first completed: %+v", e)
	}
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 2, Part: 0, Ev: model.EvDone, Effect: first(b, model.ETitle).ID})
	if s.Parts[0].PendingTitle {
		t.Fatal("PendingTitle still set after latest ETitle completed")
	}
}
