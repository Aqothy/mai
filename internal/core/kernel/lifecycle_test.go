package kernel

import (
	"slices"
	"testing"

	"github.com/Aqothy/maiD/internal/core/model"
)

// end ends p's running turn.
func (r rig) end(p model.ParticipantID) model.Batch {
	r.Helper()
	return r.ev(p, model.Input{Ev: model.EvTurnEnded, Turn: r.s.Parts[p].Running})
}

func (r rig) tick(at int64) model.Batch {
	r.Helper()
	return r.step(model.Input{Kind: model.ITick, At: at})
}

func (r rig) exits(p model.ParticipantID) model.Batch {
	r.Helper()
	return r.step(model.Input{Kind: model.IProcExited, Slot: r.s.Parts[p].Slot})
}

// brief has p's person spawn child, whose brief starts turn id.
func (r rig) brief(p model.ParticipantID, child model.ThreadID, id model.TurnID, caps model.Caps) model.ParticipantID {
	r.Helper()
	q := model.ParticipantID(len(r.s.Parts))
	r.do(model.Input{Cmd: model.CSpawn, Part: p, Thread: child})
	e := r.only(r.started(q, caps), model.EOpen)
	e = r.only(r.ev(q, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
	r.ev(q, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: id})
	return q
}

// draft makes t0, a draft a client shows, with its session open.
func (r rig) draft() {
	r.Helper()
	r.do(model.Input{Cmd: model.CCreate, Project: model.NoProject})
	r.step(model.Input{Kind: model.IView, Open: true})
	r.ev(0, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(0, model.Caps{}), model.EOpen).ID})
}

// shared makes t0 and t1, whose agents share a process, with t1's session open, so t0's
// deletion doesn't end it, and t0's turn 1 running.
func shared(t *testing.T, caps model.Caps) rig {
	r := newRig(t, 0)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
	for id := range model.ThreadID(2) {
		r.do(model.Input{Cmd: model.CCreate, Thread: id, Instance: 1, Project: model.NoProject})
	}
	r.run(1, 2, caps)
	r.end(1)
	e := r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 1}), model.EOpen)
	e = r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
	r.ev(0, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 1})
	return r
}

func sends(b model.Batch, kind model.EKind, p model.ParticipantID) bool {
	return slices.ContainsFunc(b.Effects, func(e model.Effect) bool { return e.Kind == kind && e.Part == p })
}

var resumable = model.Caps{Resumable: true}

// The clock may jump with any input (a laptop wakes), so a session can be due for release in the
// step that brings its thread work.
func TestReleaseBesideWork(t *testing.T) {
	r := newRig(t, 1)
	r.s.IdleAfter = 100
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(0, 1, resumable)
	r.end(0)
	r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 2})
	e := r.only(r.started(1, resumable), model.EOpen)
	if b := r.ev(1, model.Input{Ev: model.EvOpened, Effect: e.ID, At: 100}); !sends(b, model.EPrompt, 1) {
		t.Fatalf("d2 wasn't sent: %v", b.Effects)
	}

	r = newRig(t, 0)
	r.s.IdleAfter = 100
	r.draft()
	child := r.brief(0, 1, 1, model.Caps{})
	r.step(model.Input{Kind: model.IView})
	r.ev(child, model.Input{Ev: model.EvTurnEnded, Turn: 1, At: 100})
	if r.s.Threads[0].Sending == 0 {
		t.Fatalf("the draft has no answer waiting: %+v", r.s.Threads[0])
	}
}

// The warm set is trimmed once the answers a step brings have all come: here t3's lets t2, which
// is stopped, answer t0, so t0 is no longer the thread used least.
func TestTrimAfterAnswers(t *testing.T) {
	r := newRig(t, 2)
	r.s.WarmMax = 2
	for p := range model.ParticipantID(2) {
		r.run(p, model.DeliveryID(p+1), resumable)
		r.tick(int64(10 * (p + 1)))
		r.end(p)
	}
	r.do(model.Input{Cmd: model.CSpawn, Part: 0, Thread: 2})
	last := r.brief(2, 3, 3, resumable)
	r.do(model.Input{Cmd: model.CStop, Thread: 2})
	r.tick(30)
	if b := r.end(last); !sends(b, model.EPrompt, 0) || sends(b, model.ERelease, 0) {
		t.Fatalf("t0 didn't take its answer: %v", b.Effects)
	}
}

func TestDeepTreeAnswers(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	p := model.ParticipantID(0)
	for i := range 3 * MaxRounds {
		q := r.brief(p, model.ThreadID(i+1), model.TurnID(100+i), resumable)
		r.end(p)
		p = q
	}
	r.do(model.Input{Cmd: model.CStop, Tree: true})
	if r.end(p); r.s.Threads[1].Owes {
		t.Fatal("the answers didn't reach the root")
	}
}

// Deleting a thread ends its session whatever still waits or runs in it but a turn, which it
// stops: nothing can reach the thread to end it later.
func TestDeleteReleases(t *testing.T) {
	caps := model.Caps{Resumable: true, Steer: true, StopTask: true}
	for name, left := range map[string]func(r rig){
		"a task": func(r rig) {
			r.ev(0, model.Input{Ev: model.EvItem, Item: 1, Turn: 1, ItemKind: model.ItemTask})
			r.end(0)
			r.do(model.Input{Cmd: model.CDelete})
		},
		"a request of no turn": func(r rig) {
			r.end(0)
			r.ev(0, model.Input{Ev: model.EvRequest, Request: 1})
			r.do(model.Input{Cmd: model.CDelete})
		},
		"an answer its ended turn didn't take": func(r rig) {
			child := model.ParticipantID(2)
			r.do(model.Input{Cmd: model.CSpawn, Thread: 2, Instance: 1})
			e := r.only(r.ev(child, model.Input{Ev: model.EvOpened, Effect: r.s.Inflight[0].ID}), model.EPrompt)
			r.ev(child, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 3})
			answer := r.only(r.end(child), model.EPrompt)
			b := r.do(model.Input{Cmd: model.CDelete})
			i := slices.IndexFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EInterrupt })
			r.end(0)
			r.ev(0, model.Input{Ev: model.EvDone, Effect: b.Effects[i].ID})
			r.ev(0, model.Input{Ev: model.EvRejected, Effect: answer.ID})
		},
	} {
		r := shared(t, caps)
		if left(r); r.s.Parts[0].Session != model.SClosing {
			t.Errorf("%s keeps a deleted thread's session open", name)
		}
	}
}

// A deleted thread frozen since stays frozen when its parent is deleted too.
func TestDeleteTwice(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CSpawn, Thread: 1})
	r.do(model.Input{Cmd: model.CDelete, Thread: 1})
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{1})
	r.do(model.Input{Cmd: model.CDelete})
	if h := r.s.Threads[1].Hold; h != model.HoldFrozen {
		t.Fatalf("hold %d", h)
	}
}

// A removed agent's cut work is nobody's: it isn't left to the person.
func TestRemovedAgentIsCut(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(0, 1, resumable)
	r.ev(0, model.Input{Ev: model.EvItem, Item: 1, Turn: 1, ItemKind: model.ItemTask})
	r.end(0)
	r.do(model.Input{Cmd: model.CPartRemove, Part: 0})
	r.ev(0, model.Input{Ev: model.EvTurnStarted, Turn: 2})
	if b := r.exits(0); len(b.Effects) != 0 || r.s.Threads[0].Hold != model.HoldNone {
		t.Fatalf("effects %v, hold %d", b.Effects, r.s.Threads[0].Hold)
	}
}

// Force stop spares a shared process the thread has nothing on.
func TestForceStopReach(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
	r.do(model.Input{Cmd: model.CPartAdd, Instance: 1})
	r.do(model.Input{Cmd: model.CCreate, Thread: 1, Instance: 1, Project: model.NoProject})
	r.run(2, 1, resumable)
	r.run(0, 2, resumable)
	b := r.do(model.Input{Cmd: model.CStop, Force: true})
	if e := r.only(b, model.EKill); e.Slot != r.s.Parts[0].Slot {
		t.Fatalf("killed slot %d", e.Slot)
	}

	// One it waits for may hang as it starts, or opens a session.
	for _, kind := range []model.EKind{model.EStart, model.EOpen} {
		r := newRig(t, 0)
		r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
		r.do(model.Input{Cmd: model.CCreate, Instance: 1, Project: model.NoProject, Delivery: 1})
		if kind == model.EOpen {
			r.started(0, resumable)
		}
		if got := r.s.Inflight[0].Kind; got != kind {
			t.Fatalf("waits for %v, want %v", got, kind)
		}
		r.only(r.do(model.Input{Cmd: model.CStop, Force: true}), model.EKill)
	}
}

// A stopped turn's agent starts no work, whatever its person has sent since, nor does one of a
// deleted thread.
func TestStoppedAgentsCall(t *testing.T) {
	call := func(r rig, p model.ParticipantID, child model.ThreadID) {
		t.Helper()
		r.step(model.Input{Kind: model.IAgent, Part: p, Slot: r.s.Parts[p].Slot, Gen: 1, Key: 1, Thread: child})
		if len(r.s.Spawns) != 0 {
			t.Errorf("p%d's call made a thread", p)
		}
	}
	for _, force := range []bool{false, true} {
		r := newRig(t, 1)
		r.run(0, 1, resumable)
		r.do(model.Input{Cmd: model.CStop, Force: force})
		r.do(model.Input{Cmd: model.CSend, Delivery: 2})
		call(r, 0, 1)
	}

	r := newRig(t, 1) // the call may arrive before word that the message did
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(1, 3, resumable)
	r.end(1)
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	r.ev(0, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(0, resumable), model.EOpen).ID})
	r.do(model.Input{Cmd: model.CStop})
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	call(r, 0, 1)
	r.step(model.Input{Kind: model.IAgent, Part: 1, Slot: r.s.Parts[1].Slot, Gen: 1, Key: 2, Thread: 1})
	if len(r.s.Spawns) != 1 {
		t.Error("another agent of the thread, which nobody stopped, can't make one")
	}

	r = shared(t, resumable) // nor one whose process another thread's Force stop is ending
	r.do(model.Input{Cmd: model.CStop, Thread: 1, Force: true})
	call(r, 0, 2)

	r = newRig(t, 1) // nor does one whose process ended before its call came
	r.run(0, 1, resumable)
	r.end(0)
	r.exits(0)
	call(r, 0, 1)
}

// A process that ends by itself while its idle session has something waiting is left to the
// person, or one that dies whenever it is idle would start forever. A person's Stop is no such end:
// what they send after it goes on.
func TestIdleDeaths(t *testing.T) {
	r := newRig(t, 0)
	r.draft()
	if b := r.exits(0); len(b.Effects) != 0 || r.s.Threads[0].Hold != model.HoldOpenFailed {
		t.Errorf("a shown draft: effects %v, hold %d", b.Effects, r.s.Threads[0].Hold)
	}

	r = newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(0, 1, resumable)
	r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 2})
	r.ev(1, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(1, resumable), model.EOpen).ID})
	if b := r.exits(1); len(b.Effects) != 0 || r.s.Threads[0].Hold != model.HoldOpenFailed {
		t.Errorf("a message waiting its turn: effects %v, hold %d", b.Effects, r.s.Threads[0].Hold)
	}

	r = newRig(t, 1)
	r.run(0, 1, resumable)
	r.do(model.Input{Cmd: model.CStop})
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	r.only(r.exits(0), model.EStart)

	r = newRig(t, 1) // the same for a message on its way in
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	r.ev(0, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(0, resumable), model.EOpen).ID})
	r.do(model.Input{Cmd: model.CStop})
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	r.only(r.exits(0), model.EStart)
	if d := r.s.Deliveries[1]; d.Held != model.HeldMaybe {
		t.Fatalf("%+v", d)
	}
}

// A shared process's end, and its need, are its own sessions' alone.
func TestSlotsApart(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
	for th := range model.ThreadID(2) {
		r.do(model.Input{Cmd: model.CCreate, Thread: th + 1, Instance: 1, Project: model.NoProject})
	}
	r.run(0, 1, resumable)
	r.run(1, 2, resumable)
	r.end(1)
	e := r.only(r.do(model.Input{Cmd: model.CPartRelease, Part: 1}), model.ERelease)
	r.only(r.ev(1, model.Input{Ev: model.EvDone, Effect: e.ID}), model.EStop)
	r.exits(1)
	if r.s.Parts[0].Running != 1 {
		t.Fatal("another process's end cut t0's turn")
	}
}

// What a process being ended, or an agent that can't, would never do is refused.
func TestCantTake(t *testing.T) {
	refused := func(r rig, in model.Input, want model.Result) {
		t.Helper()
		if _, res := r.try(in); res != want {
			t.Errorf("%v: result %v, want %v", in.Cmd, res, want)
		}
	}
	r := newRig(t, 2)
	r.run(1, 1, resumable)
	r.ev(1, model.Input{Ev: model.EvItem, Item: 1, Turn: 1, ItemKind: model.ItemTask})
	r.ev(1, model.Input{Ev: model.EvRequest, Request: 1})
	refused(r, model.Input{Cmd: model.CItemStop, Item: 1}, model.RInvalid)
	r.do(model.Input{Cmd: model.CStop, Thread: 1, Force: true})
	refused(r, model.Input{Cmd: model.CAnswer, Request: 1}, model.RInvalid)
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{1})
	refused(r, model.Input{Cmd: model.CItemStop, Item: 1}, model.RFrozen)
}

// A frozen thread's items leave memory, but for a background task, whose end is still to come.
func TestFrozenItems(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.ev(0, model.Input{Ev: model.EvItem, Item: 1, Turn: 1, ItemKind: model.ItemTask})
	r.ev(0, model.Input{Ev: model.EvItem, Item: 2, Turn: 1})
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
	if r.s.Items[1] == nil || r.s.Items[2] != nil {
		t.Fatalf("items %v", r.s.Items)
	}
}

// A provider may refuse to end even a deleted or archived thread's session. The next tick asks
// again, as for any its person ended.
func TestReleaseRefused(t *testing.T) {
	archive := model.Input{Cmd: model.CUpdate, Fields: model.FieldArchive, Archive: true}
	for i := range 4 {
		end, frozen := []model.Input{{Cmd: model.CDelete}, archive}[i/2], i%2 == 1
		r := shared(t, resumable)
		r.step(model.Input{Kind: model.IView, Thread: 1, Open: true})
		r.s.IdleAfter = 100
		r.end(0)
		release := r.only(r.do(end), model.ERelease)
		if frozen {
			r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
		}
		r.ev(0, model.Input{Ev: model.EvItem, Item: 1, ItemKind: model.ItemTask})
		if b := r.ev(0, model.Input{Ev: model.EvFailed, Effect: release.ID}); b.Wake != 100 {
			t.Fatalf("%v, frozen %v: woken at %d", end.Cmd, frozen, b.Wake)
		}
		if e := r.only(r.tick(100), model.ERelease); e.Why != model.WhyPerson {
			t.Fatalf("%v, frozen %v: released as %v", end.Cmd, frozen, e.Why)
		}
	}
}

// A session its provider wouldn't close to reopen is asked again once the person acts.
func TestReopenAskedAgain(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.end(0)
	e := r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 2}), model.EPrompt)
	e = r.only(r.ev(0, model.Input{Ev: model.EvRejected, Effect: e.ID, Stale: true}), model.ERelease)
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: e.ID})
	r.only(r.do(model.Input{Cmd: model.CSendNow, Delivery: 2}), model.ERelease)
}

// An answer joins the turn that waits for it, ahead of what is meant for after that turn.
func TestAnswerJoinsBeforeQueued(t *testing.T) {
	for _, steer := range []bool{true, false} {
		r := newRig(t, 1)
		caps := model.Caps{Resumable: true, Steer: steer}
		r.run(0, 1, caps)
		child := r.brief(0, 1, 2, caps)
		r.do(model.Input{Cmd: model.CSend, Delivery: 9})
		if b := r.end(child); sends(b, model.EPrompt, 0) != steer || !slices.Contains(r.s.Threads[0].Queue, 9) {
			t.Fatalf("steer %v: effects %v, queue %v", steer, b.Effects, r.s.Threads[0].Queue)
		}
	}
}

// A Force stop spares a shared process that starts for another thread, but ends one that starts
// for nobody.
func TestForceStopSparesStart(t *testing.T) {
	r := newRig(t, 0)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
	for id := range model.ThreadID(2) {
		r.do(model.Input{Cmd: model.CCreate, Thread: id, Instance: 1, Project: model.NoProject})
	}
	r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 1})
	slot := r.s.Parts[1].Slot
	killed := func(id model.ThreadID) bool {
		r.do(model.Input{Cmd: model.CStop, Thread: id, Force: true})
		return r.s.Procs[slot].State == model.PKilling
	}
	if r.s.Procs[slot].State != model.PStarting || killed(0) {
		t.Fatalf("t0's Force stop ended the start t1 waits for: %+v", r.s.Procs[slot])
	}
	r.do(model.Input{Cmd: model.CStop, Thread: 1})
	if !killed(0) {
		t.Fatal("a start nobody waits for goes on")
	}
}

// A stopped import opens again only once its person sends: an agent that hangs as it opens
// would otherwise start again at every Force stop.
func TestForceStoppedImport(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CImport, Thread: 1, Project: model.NoProject, Text: "k"})
	r.only(r.started(1, resumable), model.EOpen)
	r.do(model.Input{Cmd: model.CStop, Thread: 1, Force: true})
	if b := r.exits(1); len(b.Effects) != 0 {
		t.Fatalf("effects %v", b.Effects)
	}
	r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 9})
	if e := r.only(r.started(1, resumable), model.EOpen); e.Origin.Key != "k" {
		t.Fatalf("opens %+v", e)
	}
}

// Deleting a thread ends the process only it used, whatever hangs on it. One that others use goes
// on, until they are deleted too.
func TestDeleteEndsProcess(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	r.only(r.do(model.Input{Cmd: model.CDelete}), model.EKill) // before it has started

	r = newRig(t, 0)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
	for id := range model.ThreadID(2) {
		r.do(model.Input{Cmd: model.CCreate, Thread: id, Instance: 1, Project: model.NoProject})
	}
	r.do(model.Input{Cmd: model.CCreate, Thread: 2, Project: model.NoProject}) // on a process of its own
	r.run(2, 3, resumable)
	r.run(0, 1, resumable)
	e := r.only(r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 2}), model.EOpen)
	r.ev(1, model.Input{Ev: model.EvOpened, Effect: e.ID})
	r.only(r.do(model.Input{Cmd: model.CDelete}), model.EInterrupt)
	r.only(r.do(model.Input{Cmd: model.CDelete, Thread: 1}), model.EKill)
	if b := r.exits(0); len(b.Effects) != 0 || r.s.Parts[0].Session != model.SNone {
		t.Fatalf("effects %v, %+v", b.Effects, r.s.Parts[0])
	}
}

// An answer refused after a Stop holds nothing: the person has acted since.
func TestRefusedAnswerAfterStop(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	child := r.brief(0, 1, 2, resumable)
	r.end(0)
	e := r.only(r.end(child), model.EPrompt)
	r.do(model.Input{Cmd: model.CStop})
	r.do(model.Input{Cmd: model.CSend, Delivery: 9})
	b := r.ev(0, model.Input{Ev: model.EvRejected, Effect: e.ID})
	if e := r.only(b, model.EPrompt); e.Delivery != 9 {
		t.Fatalf("d%d goes", e.Delivery)
	}
}

// A turn can be forked wherever a thread still shows it, its agent there or not.
func TestForkShownTurn(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.end(0)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.do(model.Input{Cmd: model.CPartRemove, Part: 0})
	r.do(model.Input{Cmd: model.CFork, Thread: 1, Turn: 1})
	r.do(model.Input{Cmd: model.CDelete})
	r.do(model.Input{Cmd: model.CFork, Thread: 2, Turn: 1})
}

// Memory pressure leaves a draft a client shows open: it would open again at once.
func TestPressureSparesDraft(t *testing.T) {
	r := newRig(t, 0)
	r.draft()
	if b := r.step(model.Input{Kind: model.IPressure}); len(b.Effects) != 0 {
		t.Fatalf("effects %v", b.Effects)
	}
	r.step(model.Input{Kind: model.IView})
	r.only(r.step(model.Input{Kind: model.IPressure}), model.ERelease)
}

// A frozen thread answers at once, though its turn, on a process others share, still ends.
func TestFrozenAnswers(t *testing.T) {
	r := shared(t, resumable)
	r.do(model.Input{Cmd: model.CSpawn, Part: 1, Thread: 2, Instance: 1})
	e := r.only(r.ev(2, model.Input{Ev: model.EvOpened, Effect: r.s.Inflight[0].ID}), model.EPrompt)
	r.ev(2, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 3})
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{2})
	if r.s.Threads[2].Owes {
		t.Fatal("its parent isn't told")
	}
}

// A process whose last session closes stays up for an answer the same step makes.
func TestAnswerKeepsProcess(t *testing.T) {
	r := newRig(t, 0)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
	r.do(model.Input{Cmd: model.CCreate, Instance: 1, Project: model.NoProject})
	r.do(model.Input{Cmd: model.CSpawn, Thread: 1, Instance: 1})
	open := r.only(r.started(0, resumable), model.EOpen)
	if e := r.only(r.ev(1, model.Input{Ev: model.EvFailed, Effect: open.ID}), model.EOpen); e.Part != 0 {
		t.Fatalf("p%d's session opens", e.Part)
	}
}

// Another agent's turn since the fork isn't one the fork's own session lacks.
func TestForkAfterAnotherSpoke(t *testing.T) {
	caps := model.Caps{Fork: true, Resumable: true}
	r := newRig(t, 1)
	r.run(0, 1, caps)
	r.end(0)
	r.do(model.Input{Cmd: model.CFork, Thread: 1, Turn: 1})
	r.do(model.Input{Cmd: model.CPartAdd, Thread: 1})
	r.run(2, 2, caps)
	r.end(2)
	r.do(model.Input{Cmd: model.CSend, Thread: 1, Part: 1, Delivery: 3})
	if e := r.only(r.started(1, caps), model.EOpen); e.Origin.Kind != model.OriginFork {
		t.Fatalf("the fork opens as %+v", e.Origin)
	}
}

// A rebuild reopens the session whatever it was doing: what its thread missed while frozen comes
// with the import.
func TestRebuildReopens(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.end(0)
	release := r.only(r.step(model.Input{Kind: model.IPressure}), model.ERelease)
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
	r.s.Procs[0].State = model.PUp // as on a process it shares
	interrupt := r.only(r.ev(0, model.Input{Ev: model.EvTurnStarted, Turn: 2}), model.EInterrupt)
	r.do(model.Input{Cmd: model.CRebuild})
	r.ev(0, model.Input{Ev: model.EvDone, Effect: interrupt.ID})
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: release.ID})
	if b := r.end(0); !sends(b, model.ERelease, 0) {
		t.Fatalf("effects %v, want the session reopened", b.Effects)
	}

	r = newRig(t, 1) // its provider refused to close it while it was frozen
	r.run(0, 1, resumable)
	r.end(0)
	release = r.only(r.step(model.Input{Kind: model.IPressure}), model.ERelease)
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
	r.s.Procs[0].State = model.PUp
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: release.ID})
	r.only(r.do(model.Input{Cmd: model.CRebuild}), model.ERelease)

	r = newRig(t, 1) // one that never opened has nothing to reopen
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	open := r.only(r.started(0, resumable), model.EOpen)
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
	r.s.Procs[0].State = model.PUp
	r.do(model.Input{Cmd: model.CRebuild})
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: open.ID})
	if r.s.Parts[0].Stale {
		t.Fatal("a session that failed to open is to be reopened")
	}
}

// The last naming wins: a name an adapter only repeats as its session opens again isn't one.
func TestTitles(t *testing.T) {
	r := newRig(t, 1)
	named := func(p model.ParticipantID, text, want string) {
		t.Helper()
		r.ev(p, model.Input{Ev: model.EvTitle, Text: text})
		if got := r.s.Threads[r.s.Parts[p].Thread].Title; got != want {
			t.Fatalf("titled %q, want %q", got, want)
		}
	}
	r.run(0, 1, resumable)
	r.end(0)
	named(0, "auto", "auto")
	rename := r.only(r.do(model.Input{Cmd: model.CUpdate, Fields: model.FieldTitle, Text: "mine"}), model.ETitle)
	named(0, "late", "mine")
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: rename.ID})
	named(0, "late", "mine") // it can't take a rename, and repeats its own
	named(0, "next", "next")

	rename = r.only(r.do(model.Input{Cmd: model.CUpdate, Fields: model.FieldTitle, Text: "again"}), model.ETitle)
	r.ev(0, model.Input{Ev: model.EvDone, Effect: rename.ID})
	named(0, "next", "next") // it was renamed since, so this is new

	// Another agent, or a new thread's first, is told the name the person sees.
	r.do(model.Input{Cmd: model.CPartAdd})
	r.do(model.Input{Cmd: model.CCreate, Thread: 1, Project: model.NoProject, Text: "chosen"})
	for p, want := range []string{1: "next", 2: "chosen"} {
		if p == 0 {
			continue
		}
		p := model.ParticipantID(p)
		r.do(model.Input{Cmd: model.CSend, Part: p, Delivery: model.DeliveryID(10 + p)})
		open := r.only(r.started(p, resumable), model.EOpen)
		b := r.ev(p, model.Input{Ev: model.EvOpened, Effect: open.ID})
		if !slices.ContainsFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.ETitle && e.Text == want }) {
			t.Fatalf("p%d isn't told %q: %v", p, want, b.Effects)
		}
	}
}

// Two clients that import one native session get one thread; once it is gone, it can be
// imported again.
func TestImportTwice(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeSession})
	adopt := func(id model.ThreadID, inst model.InstanceID, key string) model.Result {
		_, res := r.try(model.Input{Cmd: model.CImport, Thread: id, Instance: inst, Project: model.NoProject, Text: key})
		return res
	}
	for i, c := range []struct {
		inst model.InstanceID
		key  string
		want model.Result
	}{{0, "k", model.ROK}, {0, "k", model.RInvalid}, {1, "k", model.ROK}, {0, "other", model.ROK}} {
		if res := adopt(model.ThreadID(i+1), c.inst, c.key); res != c.want {
			t.Fatalf("import %d: %v", i, res)
		}
	}
	open := r.only(r.started(1, resumable), model.EOpen)
	r.ev(1, model.Input{Ev: model.EvOpened, Effect: open.ID})
	r.only(r.do(model.Input{Cmd: model.CDelete, Thread: 1}), model.EKill)
	if res := adopt(5, 0, "k"); res != model.RInvalid {
		t.Fatalf("imported while its session is open: %v", res)
	}
	r.exits(1)
	if res := adopt(5, 0, "k"); res != model.ROK {
		t.Fatalf("not imported again: %v", res)
	}
}

// A removed instance's or project's ID isn't used again: its process may still run.
func TestIDsUsedOnce(t *testing.T) {
	r := newRig(t, 1)
	for _, c := range []struct{ add, remove model.Input }{
		{model.Input{Cmd: model.CInstanceAdd, Instance: 1}, model.Input{Cmd: model.CInstanceRemove, Instance: 1}},
		{model.Input{Cmd: model.CProjectAdd, Project: 0}, model.Input{Cmd: model.CProjectRemove, Project: 0}},
	} {
		r.do(c.add)
		r.do(c.remove)
		if _, res := r.try(c.add); res != model.RInvalid {
			t.Fatalf("%+v taken again: %v", c.add, res)
		}
	}
}

// Nothing is sent to a session on its way out, or its person is told an answer arrived.
func TestAnswerToClosing(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, model.Caps{Resumable: true, StopTask: true})
	r.ev(0, model.Input{Ev: model.EvItem, Item: 1, Turn: 1, ItemKind: model.ItemTask})
	r.end(0)
	r.ev(0, model.Input{Ev: model.EvRequest, Request: 0})
	r.do(model.Input{Cmd: model.CPartRelease})
	for _, in := range []model.Input{{Cmd: model.CAnswer, Text: "yes"}, {Cmd: model.CItemStop, Item: 1}} {
		if _, res := r.try(in); res != model.RInvalid {
			t.Fatalf("command %d: %v", in.Cmd, res)
		}
	}
}

// A child's answer the stopped turn didn't take waits for the person's next message: a Stop holds
// only instructions.
func TestStopKeepsAnswer(t *testing.T) {
	caps := model.Caps{Steer: true}
	r := newRig(t, 1)
	r.run(0, 1, caps)
	e := r.only(r.end(r.brief(0, 1, 2, caps)), model.EPrompt)
	r.do(model.Input{Cmd: model.CStop})
	r.end(0)
	r.ev(0, model.Input{Ev: model.EvRejected, Effect: e.ID})
	if d := r.s.Deliveries[e.Delivery]; d.State != model.DQueued {
		t.Fatalf("the answer is %+v", d)
	}
}

// A process being killed fails what it still has in hand. That is no answer: the import, the
// message sent since and the fork go on in the next process.
func TestFailsAsItDies(t *testing.T) {
	for _, in := range []model.Input{
		{Cmd: model.CImport, Text: "k"},
		{Cmd: model.CCreate, Delivery: 3},
		{Cmd: model.CFork, Turn: 1, Delivery: 3},
	} {
		r := shared(t, model.Caps{Resumable: true, Fork: true})
		r.end(0)
		in.Thread, in.Instance, in.Project = 2, 1, model.NoProject
		e := r.only(r.do(in), model.EOpen)
		r.only(r.do(model.Input{Cmd: model.CStop, Force: true}), model.EKill)
		r.ev(2, model.Input{Ev: model.EvFailed, Effect: e.ID})
		r.only(r.exits(0), model.EStart)
		if o := r.only(r.started(0, model.Caps{Resumable: true, Fork: true}), model.EOpen); o.Origin != e.Origin {
			t.Errorf("%v opens from %+v, then from %+v", in.Cmd, e.Origin, o.Origin)
		}
	}
}

// Claude Code runs a steer that comes after its turn as a turn of its own, and folds a message
// into a turn it started itself.
func TestAgentPicksTheTurn(t *testing.T) {
	caps := model.Caps{Resumable: true, Steer: true}
	r := newRig(t, 1)
	r.run(0, 1, caps)
	e := r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 2, Steer: true}), model.EPrompt)
	r.end(0)
	r.ev(0, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 2})
	if r.s.Parts[0].Running != 2 {
		t.Fatalf("turn %d runs, want 2", r.s.Parts[0].Running)
	}
	r.end(0)

	e = r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 3}), model.EPrompt)
	r.do(model.Input{Cmd: model.CStop})
	r.do(model.Input{Cmd: model.CSend, Delivery: 4})
	r.ev(0, model.Input{Ev: model.EvTurnStarted, Turn: 7})
	r.only(r.ev(0, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 7}), model.EInterrupt) // the stopped message is in it
	if len(r.s.Turns) != 3 {
		t.Fatalf("turns %+v", r.s.Turns)
	}
}

// What an agent starts by itself while it is killed ends with it, and its thread goes on.
func TestStartsAsItDies(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.end(0)
	r.do(model.Input{Cmd: model.CStop, Force: true})
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	r.ev(0, model.Input{Ev: model.EvTurnStarted, Turn: 2})
	r.only(r.exits(0), model.EStart)
}

// What waits for the person in a held thread keeps no session open.
func TestHeldQueueReleases(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	child := r.brief(0, 1, 2, resumable)
	e := r.only(r.do(model.Input{Cmd: model.CStop}), model.EInterrupt)
	r.ev(0, model.Input{Ev: model.EvDone, Effect: e.ID})
	r.end(0)
	r.end(child) // its answer waits in t0
	if e := r.only(r.step(model.Input{Kind: model.IPressure}), model.ERelease); e.Part != 0 {
		t.Fatalf("p%d was released", e.Part)
	}
}

// A session the provider no longer has comes back empty, so its agent is handed its own turns.
func TestSessionGone(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.end(0)
	r.ev(0, model.Input{Ev: model.EvTitle, Text: "n"})
	r.exits(0)
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	open := r.only(r.started(0, resumable), model.EOpen)
	b := r.ev(0, model.Input{Ev: model.EvOpened, Effect: open.ID, New: true})
	if !sends(b, model.ETitle, 0) {
		t.Errorf("effects %v, want the new session named", b.Effects)
	}
	if e := b.Effects[len(b.Effects)-1]; e.Kind != model.EPrompt || e.Lo != 0 || e.Own != 1 {
		t.Errorf("%+v doesn't hand over turn 1", e)
	}
}

// An open that fails holds the thread only if something still waits for it.
func TestFailedOpenNobodyAwaits(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	open := r.only(r.started(0, resumable), model.EOpen)
	r.do(model.Input{Cmd: model.CCancel, Delivery: 1})
	r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 2})
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: open.ID})
	open = r.only(r.started(1, resumable), model.EOpen)
	r.only(r.ev(1, model.Input{Ev: model.EvOpened, Effect: open.ID}), model.EPrompt)
}

// A chat's first message goes first, though its session is still opening when the person sends
// more; and one sent now goes before all.
func TestFollowUpWhileOpening(t *testing.T) {
	r := newRig(t, 1)
	for d := range model.DeliveryID(4) {
		r.do(model.Input{Cmd: model.CSend, Delivery: d + 1, Steer: d > 1})
	}
	if q := r.s.Threads[0].Queue; !slices.Equal(q, []model.DeliveryID{1, 3, 4, 2}) {
		t.Fatalf("queue %v", q)
	}
	r.do(model.Input{Cmd: model.CSendNow, Delivery: 2})
	if q := r.s.Threads[0].Queue; !slices.Equal(q, []model.DeliveryID{2, 1, 3, 4}) {
		t.Fatalf("queue %v", q)
	}
}

// A message refused because its session changed outside maiD is still ahead of what was sent
// after it.
func TestStaleKeepsOrder(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.end(0)
	e := r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 2}), model.EPrompt)
	r.do(model.Input{Cmd: model.CSend, Delivery: 3, Steer: true})
	r.ev(0, model.Input{Ev: model.EvRejected, Effect: e.ID, Stale: true})
	r.do(model.Input{Cmd: model.CSend, Delivery: 4, Steer: true})
	if q := r.s.Threads[0].Queue; !slices.Equal(q, []model.DeliveryID{2, 3, 4}) {
		t.Fatalf("queue %v", q)
	}
}

// A child's answer that waits doesn't keep what the person says next from the agent.
func TestPersonBeforeAnswers(t *testing.T) {
	for _, steer := range []bool{false, true} {
		r := newRig(t, 1)
		r.run(0, 1, resumable)
		child := r.brief(0, 1, 2, resumable)
		r.do(model.Input{Cmd: model.CStop})
		r.end(0)
		r.end(child)
		if e := r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 9, Steer: steer}), model.EPrompt); e.Delivery != 9 {
			t.Fatalf("d%d goes before the person's", e.Delivery)
		}
	}
}

// It also joins while the other works too, woken by its background task.
func TestSteerBesideOtherTurn(t *testing.T) {
	caps := model.Caps{Resumable: true, Steer: true}
	for p := range model.ParticipantID(2) {
		r := newRig(t, 1)
		r.do(model.Input{Cmd: model.CPartAdd})
		r.run(1-p, 1, caps)
		r.end(1 - p)
		r.run(p, 2, caps)
		r.ev(1-p, model.Input{Ev: model.EvTurnStarted, Turn: 3})
		r.only(r.do(model.Input{Cmd: model.CSend, Part: p, Delivery: 9, Steer: true}), model.EPrompt)
	}
}

// An answer its person sends now is theirs: what they say next goes after it.
func TestAnswerSentNow(t *testing.T) {
	for _, steer := range []bool{false, true} {
		r := newRig(t, 1)
		r.run(0, 1, resumable)
		r.end(r.brief(0, 1, 2, resumable))
		answer := r.s.Threads[0].Queue[0]
		r.do(model.Input{Cmd: model.CSendNow, Delivery: answer})
		r.do(model.Input{Cmd: model.CSend, Delivery: 9, Steer: steer})
		if e := r.only(r.end(0), model.EPrompt); e.Delivery != answer {
			t.Fatalf("steer %v: d%d goes first", steer, e.Delivery)
		}
	}
}

// A steer stays behind a message on its way in, also if the agent hands that one back because it
// started a turn itself.
func TestSteerBehindSending(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.end(0)
	e := r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 2}), model.EPrompt)
	r.ev(0, model.Input{Ev: model.EvTurnStarted, Turn: 2})
	r.do(model.Input{Cmd: model.CSend, Delivery: 3, Steer: true})
	r.ev(0, model.Input{Ev: model.EvRejected, Effect: e.ID})
	if e := r.only(r.end(0), model.EPrompt); e.Delivery != 2 {
		t.Fatalf("d%d goes first", e.Delivery)
	}
}

// A steer goes next also where the agent can't take it into its turn.
func TestSteerWaitsFirst(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	r.do(model.Input{Cmd: model.CSend, Delivery: 3, Steer: true})
	if e := r.only(r.end(0), model.EPrompt); e.Delivery != 3 {
		t.Fatalf("d%d goes first", e.Delivery)
	}
}

// Continue takes up the cut work before what its person had queued for after it.
func TestContinueBeforeQueued(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.do(model.Input{Cmd: model.CSend, Delivery: 2, Steer: true})
	r.exits(0)
	r.do(model.Input{Cmd: model.CSend, Delivery: 3, Steer: true})
	if q := r.s.Threads[0].Queue; !slices.Equal(q, []model.DeliveryID{3, 2}) {
		t.Fatalf("queue %v", q)
	}
}

// Two agents share a chat: what waits for one keeps nothing from the other's running turn.
func TestSteerBesideOtherAgent(t *testing.T) {
	caps := model.Caps{Resumable: true, Steer: true}
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(0, 1, caps)
	a := r.brief(0, 1, 2, caps)
	r.end(0)
	r.run(1, 3, caps)
	b := r.brief(1, 2, 4, caps)
	if x := r.end(a); len(x.Effects) != 0 {
		t.Fatalf("effects %v while p1 has the floor", x.Effects)
	}
	e := r.only(r.end(b), model.EPrompt)
	r.ev(1, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: e.Turn})
	r.only(r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 9, Steer: true}), model.EPrompt)
}

// openOn opens p's session, and its message starts turn id.
func (r rig) openOn(p model.ParticipantID, open model.Effect, id model.TurnID) {
	r.Helper()
	e := r.only(r.ev(p, model.Input{Ev: model.EvOpened, Effect: open.ID}), model.EPrompt)
	r.ev(p, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: id})
}

// A deleted thread whose agent ignores its interrupt runs on while others use its process. It
// holds back nobody's answer, and a Force stop of the tree it was in spares that process.
func TestDeletedChildHangs(t *testing.T) {
	r := shared(t, resumable)
	r.do(model.Input{Cmd: model.CSpawn, Thread: 2, Instance: 0})
	r.openOn(2, r.only(r.started(2, resumable), model.EOpen), 3)
	r.openOn(3, r.only(r.do(model.Input{Cmd: model.CSpawn, Part: 2, Thread: 3, Instance: 1}), model.EOpen), 4)
	r.only(r.do(model.Input{Cmd: model.CDelete, Thread: 3}), model.EInterrupt)
	r.do(model.Input{Cmd: model.CStop, Thread: 2, Tree: true, Force: true})
	if r.s.Procs[r.s.Parts[0].Slot].State != model.PUp {
		t.Fatal("the process t0 works on is killed")
	}
	r.exits(2)
	if r.s.Threads[2].Owes {
		t.Fatal("t2 never answers t0")
	}
}

// A rebuild leaves open a session its agent can't reopen: there is no other record of it.
func TestRebuildKeepsOnlySession(t *testing.T) {
	r := shared(t, model.Caps{})
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
	r.end(0)
	if b := r.do(model.Input{Cmd: model.CRebuild}); sends(b, model.ERelease, 0) {
		t.Fatal("the session is closed")
	}
}

// An import its person stopped waits for them, also if its open then fails.
func TestStoppedImportFails(t *testing.T) {
	r := newRig(t, 0)
	r.do(model.Input{Cmd: model.CImport, Project: model.NoProject, Text: "k"})
	open := r.only(r.started(0, resumable), model.EOpen)
	r.do(model.Input{Cmd: model.CStop})
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: open.ID})
	if r.s.Threads[0].Deleted {
		t.Fatal("the stopped import is gone")
	}
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	r.only(r.exits(0), model.EStart)
}

// A fork whose process ends as it opens stays, unlike an import: it has its copied turns.
func TestForkOutlivesItsProcess(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, model.Caps{Resumable: true, Fork: true})
	r.end(0)
	r.do(model.Input{Cmd: model.CFork, Thread: 1, Turn: 1, Delivery: 2})
	r.only(r.started(1, model.Caps{Resumable: true, Fork: true}), model.EOpen)
	r.exits(1)
	if th := r.s.Threads[1]; th.Deleted || th.Hold != model.HoldOpenFailed {
		t.Fatalf("the fork: %+v", th)
	}
}

// Messages sent to a turn that takes none (Codex's review) go one turn each, in order, and none
// is offered to it again.
func TestTurnTakesNoSteer(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, model.Caps{Resumable: true, Steer: true})
	e := r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 2, Steer: true}), model.EPrompt)
	for _, b := range []model.Batch{r.ev(0, model.Input{Ev: model.EvRejected, Effect: e.ID}),
		r.do(model.Input{Cmd: model.CSend, Delivery: 3, Steer: true})} {
		if len(b.Effects) != 0 {
			t.Fatalf("effects %v during the turn", b.Effects)
		}
	}
	if e = r.only(r.end(0), model.EPrompt); e.Delivery != 2 || e.Steer {
		t.Fatalf("%+v, want message 2 to start a turn", e)
	}
	b := r.ev(0, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 2})
	if e = r.only(b, model.EPrompt); e.Delivery != 3 || !e.Steer {
		t.Fatalf("%+v, want message 3 to join it", e)
	}
}

// A message goes after every setting its person chose before it.
func TestSettingsBeforeMessage(t *testing.T) {
	r := newRig(t, 2)
	set := func(p model.ParticipantID, v string) model.Input {
		return model.Input{Cmd: model.CConfig, Part: p, Settings: []model.Setting{{ID: "mode", Value: v}}}
	}
	for p := range model.ParticipantID(2) {
		r.run(p, model.DeliveryID(p)+1, resumable)
		r.end(p)
	}
	first := r.only(r.do(set(0, "acceptEdits")), model.EConfigure)
	r.do(set(0, "plan"))
	r.only(r.do(set(1, "plan")), model.EConfigure) // the other agent having it says nothing of this one
	if b := r.do(model.Input{Cmd: model.CSend, Delivery: 3}); len(b.Effects) != 0 {
		t.Fatalf("effects %v before the agent has the last mode", b.Effects)
	}
	b := r.ev(0, model.Input{Ev: model.EvDone, Effect: first.ID, Settings: first.Settings})
	if len(b.Effects) != 2 || b.Effects[0].Kind != model.EConfigure || b.Effects[1].Kind != model.EPrompt {
		t.Fatalf("effects %v, want the last mode, then the message", b.Effects)
	}
}

// A process only a deleted thread still uses isn't ended if a draft is to open on it.
func TestDeletedNeighbour(t *testing.T) {
	r := shared(t, resumable)
	show := func(open bool) model.Batch { return r.step(model.Input{Kind: model.IView, Thread: 2, Open: open}) }
	r.do(model.Input{Cmd: model.CPartRelease, Part: 1})
	r.ev(1, model.Input{Ev: model.EvDone, Effect: r.s.Inflight[0].ID})
	r.do(model.Input{Cmd: model.CCreate, Thread: 2, Instance: 1, Project: model.NoProject})
	r.ev(2, model.Input{Ev: model.EvOpened, Effect: r.only(show(true), model.EOpen).ID})
	show(false)
	release := r.only(r.step(model.Input{Kind: model.IPressure}), model.ERelease)
	show(true)
	r.only(r.do(model.Input{Cmd: model.CDelete}), model.EInterrupt)
	r.only(r.ev(2, model.Input{Ev: model.EvDone, Effect: release.ID}), model.EOpen)
}
