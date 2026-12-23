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
	if len(r.s.Threads[0].Queue) != 1 {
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
			child := r.brief(0, 1, 2, caps)
			answer := r.only(r.end(child), model.EPrompt)
			b := r.do(model.Input{Cmd: model.CDelete})
			i := slices.IndexFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EInterrupt })
			r.end(0)
			r.ev(0, model.Input{Ev: model.EvDone, Effect: b.Effects[i].ID})
			r.ev(0, model.Input{Ev: model.EvRejected, Effect: answer.ID})
		},
	} {
		r := newRig(t, 1)
		r.run(0, 1, caps)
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

// A removed agent's cut work is nobody's: it isn't checked, continued, nor left to the person.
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

	// One it waits for may hang as it starts, opens a session, or checks a cut.
	for _, kind := range []model.EKind{model.EStart, model.EOpen, model.EProbe} {
		r := newRig(t, 0)
		r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
		r.do(model.Input{Cmd: model.CCreate, Instance: 1, Project: model.NoProject, Delivery: 1})
		switch kind {
		case model.EOpen:
			r.started(0, resumable)
		case model.EProbe:
			e := r.only(r.started(0, resumable), model.EOpen)
			r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID})
			r.exits(0)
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

	r = newRig(t, 1) // nor does one whose process ended before its call came
	r.run(0, 1, resumable)
	r.end(0)
	r.exits(0)
	call(r, 0, 1)

	r = newRig(t, 0) // a failed import deletes its thread
	r.do(model.Input{Cmd: model.CImport, Project: model.NoProject, Text: "k"})
	r.do(model.Input{Cmd: model.CPartAdd})
	e := r.only(r.started(0, resumable), model.EOpen)
	r.run(1, 1, resumable)
	r.end(1)
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: e.ID})
	r.only(r.ev(1, model.Input{Ev: model.EvTurnStarted, Turn: 2}), model.EInterrupt) // before its release arrives
	call(r, 1, 1)
}

// A process that dies whenever its session is open and idle is started again once, then left to
// the person.
func TestIdleDeathsEnd(t *testing.T) {
	for name, setup := range map[string]func() (rig, model.ParticipantID){
		"a shown draft": func() (rig, model.ParticipantID) {
			r := newRig(t, 0)
			r.draft()
			return r, 0
		},
		"a message waiting its turn": func() (rig, model.ParticipantID) {
			r := newRig(t, 1)
			r.do(model.Input{Cmd: model.CPartAdd})
			r.run(0, 1, resumable)
			r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 2})
			r.ev(1, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(1, resumable), model.EOpen).ID})
			return r, 1
		},
	} {
		r, p := setup()
		r.only(r.exits(p), model.EStart)
		r.ev(p, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(p, resumable), model.EOpen).ID})
		if b := r.exits(p); len(b.Effects) != 0 || r.s.Threads[0].Hold != model.HoldOpenFailed {
			t.Errorf("%s: effects %v, hold %d after a second death", name, b.Effects, r.s.Threads[0].Hold)
		}
	}
}

// Only a death that work waited out counts as that one restart: a later cut is still continued.
func TestOtherDeathsDontCount(t *testing.T) {
	for name, first := range map[string]func(r rig){
		"idle, with nothing waiting": func(r rig) { r.end(0) },
		"in a stopped turn": func(r rig) {
			r.do(model.Input{Cmd: model.CStop})
			r.do(model.Input{Cmd: model.CSend, Delivery: 2})
		},
	} {
		r := newRig(t, 1)
		r.run(0, 1, resumable)
		first(r)
		r.exits(0)
		if r.s.Parts[0].AutoContinued {
			t.Errorf("a death %s counts", name)
		}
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

// A provider may refuse to end even a deleted thread's session. The next tick asks again, as for
// any its person ended.
func TestDeletedReleaseRefused(t *testing.T) {
	for _, frozen := range []bool{false, true} {
		r := newRig(t, 1)
		r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance})
		r.do(model.Input{Cmd: model.CCreate, Thread: 1, Instance: 1, Project: model.NoProject})
		r.s.IdleAfter = 100
		r.run(1, 1, resumable)
		r.end(1)
		r.do(model.Input{Cmd: model.CDelete, Thread: 1})
		release := r.s.Inflight[0]
		if frozen {
			r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{1})
		}
		r.ev(1, model.Input{Ev: model.EvItem, Item: 1, ItemKind: model.ItemTask})
		if b := r.ev(1, model.Input{Ev: model.EvFailed, Effect: release.ID}); b.Wake != 100 {
			t.Fatalf("frozen %v: woken at %d", frozen, b.Wake)
		}
		if e := r.only(r.tick(100), model.ERelease); e.Why != model.WhyPerson {
			t.Fatalf("frozen %v: released as %v", frozen, e.Why)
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

// A cut's age counts from the process's death, however long its turn ran, and after a restart,
// which can't know when that was, from the last activity.
func TestCutAge(t *testing.T) {
	for _, restart := range []bool{false, true} {
		r := newRig(t, 1)
		r.s.ContinueWithin = 100
		r.run(0, 1, resumable)
		r.tick(100)
		if restart {
			r.step(model.Input{Kind: model.IRecovered})
		} else {
			r.exits(0)
		}
		e := r.only(r.started(0, resumable), model.EProbe)
		r.ev(0, model.Input{Ev: model.EvProbed, Effect: e.ID, Probe: model.ProbeTaken})
		if held := r.s.Threads[0].Hold == model.HoldCut; held != restart {
			t.Errorf("restart %v: held %v", restart, held)
		}
	}
}

// cutAgain answers the check of p's cut, and returns what that sends.
func (r rig) cutAgain(p model.ParticipantID, finished bool) model.Batch {
	r.Helper()
	r.exits(p)
	e := r.only(r.started(p, resumable), model.EProbe)
	return r.ev(p, model.Input{Ev: model.EvProbed, Effect: e.ID, Probe: model.ProbeTaken, Finished: finished})
}

// A message sent before maiD's own Continue goes replaces it.
func TestPersonReplacesContinue(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	e := r.only(r.cutAgain(0, false), model.EOpen)
	r.do(model.Input{Cmd: model.CSend, Delivery: 9})
	if e = r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt); e.Delivery != 9 || len(r.s.Threads[0].Queue) != 1 {
		t.Fatalf("d%d goes, queue %v", e.Delivery, r.s.Threads[0].Queue)
	}

	r = newRig(t, 1)
	r.run(0, 1, resumable)
	e = r.only(r.cutAgain(0, false), model.EOpen)
	r.do(model.Input{Cmd: model.CSendNow, Delivery: r.s.Threads[0].Queue[0]}) // the Continue itself
	r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
}

// Whether maiD may still continue is asked as its Continue goes: a daemon that was down for
// days, or a thread archived since, leaves it to the person, who may send it themselves.
func TestContinueTooLate(t *testing.T) {
	for _, archived := range []bool{true, false} {
		r := newRig(t, 1)
		r.s.ContinueWithin = 100
		r.run(0, 1, resumable)
		open := r.only(r.cutAgain(0, false), model.EOpen)
		if archived {
			r.do(model.Input{Cmd: model.CUpdate, Fields: model.FieldArchive, Archive: true})
		} else {
			r.step(model.Input{Kind: model.IRecovered, At: 200})
			open = r.only(r.started(0, resumable), model.EOpen)
		}
		b := r.ev(0, model.Input{Ev: model.EvOpened, Effect: open.ID})
		if th := r.s.Threads[0]; sends(b, model.EPrompt, 0) || th.Hold != model.HoldCut || len(th.Queue) != 0 {
			t.Fatalf("archived %v: effects %v, thread %+v", archived, b.Effects, th)
		}
	}

	r := newRig(t, 1)
	r.s.ContinueWithin = 100
	r.run(0, 1, resumable)
	open := r.only(r.cutAgain(0, false), model.EOpen)
	r.tick(200)
	r.do(model.Input{Cmd: model.CSendNow, Delivery: r.s.Threads[0].Queue[0]})
	r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: open.ID}), model.EPrompt)
}

// A Continue its agent didn't take isn't sent again once the person has written.
func TestRejectedContinueReplaced(t *testing.T) {
	for _, stale := range []bool{true, false} {
		r := newRig(t, 1)
		r.run(0, 1, resumable)
		open := r.only(r.cutAgain(0, false), model.EOpen)
		own := r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: open.ID}), model.EPrompt)
		r.do(model.Input{Cmd: model.CSend, Delivery: 9})
		r.ev(0, model.Input{Ev: model.EvRejected, Effect: own.ID, Stale: stale})
		if d := r.s.Deliveries[own.Delivery]; d.State != model.DCanceled || r.s.Threads[0].Hold != model.HoldNone || r.s.head(0) != 9 {
			t.Fatalf("stale %v: the Continue is %+v, the thread %+v", stale, d, r.s.Threads[0])
		}
	}
}

// An answer joins the turn that waits for it, ahead of what is meant for after that turn.
func TestAnswerJoinsBeforeQueued(t *testing.T) {
	for _, steer := range []bool{true, false} {
		r := newRig(t, 1)
		caps := model.Caps{Resumable: true, Steer: steer}
		r.run(0, 1, caps)
		child := r.brief(0, 1, 2, caps)
		r.do(model.Input{Cmd: model.CSend, Delivery: 9})
		if b := r.end(child); sends(b, model.EPrompt, 0) != steer || steer == (r.s.head(0) == 9) {
			t.Fatalf("steer %v: effects %v, queue %v", steer, b.Effects, r.s.Threads[0].Queue)
		}
	}
}

// A Force stop spares a shared process that starts for another thread, whose check would be
// lost with it, but ends one that starts for nobody.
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
		return r.s.Procs[slot].KillGen == r.s.Procs[slot].Gen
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

// A deleted thread's agent that ignores its interrupt can still be ended.
func TestForceStopDeleted(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, resumable)
	r.do(model.Input{Cmd: model.CDelete})
	r.do(model.Input{Cmd: model.CStop, Force: true})
	r.exits(0)
	if pt := r.s.Parts[0]; pt.Running != 0 || pt.Session != model.SNone || r.s.Procs[0].State != model.PDown {
		t.Fatalf("%+v on %+v", pt, r.s.Procs[0])
	}
}

// What the person sends now is as it was, but for maiD's Continue, which becomes theirs: also one
// they had replaced, which then goes like any message.
func TestSendNowKeepsKind(t *testing.T) {
	r := newRig(t, 1)
	r.s.HopLimit = 1
	r.run(0, 1, resumable)
	r.s.Threads[0].Hops = 1
	r.step(model.Input{Kind: model.IAgent, Part: 0, Slot: r.s.Parts[0].Slot, Gen: 1, Key: 1, Thread: 1})
	brief := r.s.Threads[1].Queue[0]
	r.do(model.Input{Cmd: model.CSendNow, Delivery: brief})
	if k := r.s.Deliveries[brief].Kind; k != model.DBrief {
		t.Fatalf("the brief is of kind %d", k)
	}

	r = newRig(t, 1)
	r.run(0, 1, resumable)
	open := r.only(r.cutAgain(0, false), model.EOpen)
	own := r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: open.ID}), model.EPrompt).Delivery
	r.do(model.Input{Cmd: model.CSend, Delivery: 9})
	r.exits(0)
	probe := r.only(r.started(0, resumable), model.EProbe)
	r.ev(0, model.Input{Ev: model.EvProbed, Effect: probe.ID, Probe: model.ProbeNotTaken})
	r.exits(0) // nothing else may go, so its process ends
	r.do(model.Input{Cmd: model.CSendNow, Delivery: own})
	open = r.only(r.started(0, resumable), model.EOpen)
	prompt := r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: open.ID}), model.EPrompt)
	r.ev(0, model.Input{Ev: model.EvRejected, Effect: prompt.ID, Stale: true})
	if d := r.s.Deliveries[own]; prompt.Delivery != own || d.State != model.DQueued {
		t.Fatalf("d%d went; the Continue is %+v", prompt.Delivery, d)
	}
}

// A turn its agent's record shows finished ends the work continued once: a later cut is the first.
func TestFinishedThenCut(t *testing.T) {
	r := newRig(t, 1)
	take := func(b model.Batch, turn model.TurnID) {
		t.Helper()
		e := r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: r.only(b, model.EOpen).ID}), model.EPrompt)
		r.ev(0, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: turn})
	}
	r.run(0, 1, resumable)
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	take(r.cutAgain(0, false), 10)
	take(r.cutAgain(0, true), 11)
	r.only(r.cutAgain(0, false), model.EOpen)
}

// A thread past the hop limit that maiD continues isn't held: it answers once that work ends.
func TestContinuePastHops(t *testing.T) {
	r := newRig(t, 1)
	r.s.HopLimit = 1
	r.run(0, 1, resumable)
	child := r.brief(0, 1, 2, resumable)
	near, far := r.brief(child, 2, 3, resumable), r.brief(child, 3, 4, resumable)
	r.s.Threads[2].Hops = 1
	r.end(child)
	r.end(near)
	r.ev(child, model.Input{Ev: model.EvTurnStarted, Turn: 5})
	r.exits(child)
	r.end(far)
	e := r.only(r.started(child, resumable), model.EProbe)
	r.ev(child, model.Input{Ev: model.EvProbed, Effect: e.ID, Probe: model.ProbeTaken})
	if !r.s.Threads[1].Owes {
		t.Fatal("it answered before its continued work ran")
	}
}

// The hop count goes on from a brief that never went, or refusing one would start it again.
func TestHopsPastAHeldBrief(t *testing.T) {
	r := newRig(t, 1)
	r.s.HopLimit = 1
	r.run(0, 1, resumable)
	call := func(p model.ParticipantID, key int, child model.ThreadID) {
		r.step(model.Input{Kind: model.IAgent, Part: p, Slot: r.s.Parts[p].Slot, Gen: 1, Key: key, Thread: child})
	}
	call(0, 1, 1)
	e := r.only(r.started(1, resumable), model.EOpen)
	e = r.only(r.ev(1, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
	r.ev(1, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 2})
	call(1, 2, 2)
	r.started(2, resumable)
	if b := r.end(1); sends(b, model.EPrompt, 1) || r.s.Threads[1].Hold != model.HoldHops {
		t.Fatalf("effects %v, hold %d", b.Effects, r.s.Threads[1].Hold)
	}

	// A person who sends to a thread, into its running turn too, starts the count again.
	r.s.Threads[0].Hops = 1
	r.do(model.Input{Cmd: model.CSend, Delivery: 9, Steer: true})
	if h := r.s.Threads[0].Hops; h != 0 {
		t.Fatalf("%d hops", h)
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
	r.s.Procs[0].KillGen = 0 // as on a process it shares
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
	r.s.Procs[0].KillGen = 0
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: release.ID})
	r.only(r.do(model.Input{Cmd: model.CRebuild}), model.ERelease)

	r = newRig(t, 1) // one that never opened has nothing to reopen
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	open := r.only(r.started(0, resumable), model.EOpen)
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
	r.s.Procs[0].KillGen = 0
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
	release := r.only(r.do(model.Input{Cmd: model.CDelete, Thread: 1}), model.ERelease)
	if res := adopt(5, 0, "k"); res != model.RInvalid {
		t.Fatalf("imported while its session is open: %v", res)
	}
	r.ev(1, model.Input{Ev: model.EvDone, Effect: release.ID})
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

// An update can give an agent, or take from it, what lets it reopen its sessions. Either way the
// next one starts empty, so it is given its own turns too.
func TestResumeChanges(t *testing.T) {
	cannot := model.Caps{NoHistory: true}
	for _, c := range []struct{ before, after model.Caps }{{resumable, cannot}, {cannot, resumable}} {
		r := newRig(t, 1)
		r.run(0, 1, c.before)
		r.end(0)
		r.exits(0)
		r.do(model.Input{Cmd: model.CSend, Delivery: 2})
		e := r.only(r.started(0, c.after), model.EOpen)
		if e = r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt); e.Own != 1 {
			t.Fatalf("%+v to %+v: prompt %+v", c.before, c.after, e)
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
