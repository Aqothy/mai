package kernel

import (
	"errors"
	"slices"
	"testing"

	"github.com/Aqothy/maiD/internal/core/model"
)

// do applies a command as client 0's next and returns its result.
func do(t *testing.T, s *State, in model.Input) model.Result {
	t.Helper()
	in.Kind, in.Seq = model.ICommand, s.Clients[0].LastSeq+1
	b := s.Step(in)
	if err := s.Asserts(b); err != nil {
		t.Fatal(err)
	}
	return b.Replies[0].Result
}

func TestThreadCommands(t *testing.T) {
	s := New(1, 4, 1, false)
	ok := func(r model.Result) {
		t.Helper()
		if r != model.ROK {
			t.Fatalf("result %v", r)
		}
	}
	ok(do(t, &s, model.Input{Cmd: model.CProjectAdd, Project: 0, Text: "maiD", Path: "/src/maid"}))
	ok(do(t, &s, model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance, Text: "codex"}))
	ok(do(t, &s, model.Input{Cmd: model.CCreate, Thread: 1, Instance: 1, Project: 0, Text: "Fix", Delivery: 1}))
	th := s.Threads[1]
	if !th.Exists || th.Title != "Fix" || th.Project != 0 || len(th.Parts) != 1 || s.Deliveries[1].To != th.Address {
		t.Fatalf("created %+v, d1 %+v", th, s.Deliveries[1])
	}
	if p := s.Parts[th.Address]; p.Slot != s.Instances[1].Slot {
		t.Fatalf("participant on slot %d, want the instance's %d", p.Slot, s.Instances[1].Slot)
	}
	if do(t, &s, model.Input{Cmd: model.CCreate, Thread: 1, Instance: 1}) != model.RInvalid {
		t.Fatal("created thread 1 twice")
	}

	// A second agent joins; handoff makes it the default; removing it moves the default back.
	ok(do(t, &s, model.Input{Cmd: model.CPartAdd, Thread: 1, Instance: 0}))
	second := s.Threads[1].Parts[1]
	ok(do(t, &s, model.Input{Cmd: model.CHandoff, Thread: 1, Part: second}))
	ok(do(t, &s, model.Input{Cmd: model.CSend, Thread: 1, Part: model.NoPart, Delivery: 2}))
	ok(do(t, &s, model.Input{Cmd: model.CSend, Thread: 1, Part: model.NoPart, Delivery: 3}))
	if s.Deliveries[2].To != second {
		t.Fatalf("d2 to p%d, want the handed-off p%d", s.Deliveries[2].To, second)
	}
	ok(do(t, &s, model.Input{Cmd: model.CMove, Delivery: 3, Index: 0}))
	if q := s.Threads[1].Queue; q[0] != 3 {
		t.Fatalf("queue %v: d3 not moved to the front", q)
	}
	if do(t, &s, model.Input{Cmd: model.CInstanceRemove, Instance: 0}) != model.RInvalid {
		t.Fatal("removed an instance a participant uses")
	}
	ok(do(t, &s, model.Input{Cmd: model.CPartRemove, Part: second}))
	if s.Threads[1].Address == second || s.Deliveries[2].State != model.DCanceled || s.Deliveries[3].State != model.DCanceled {
		t.Fatalf("after remove: address p%d, d2 %v, d3 %v", s.Threads[1].Address, s.Deliveries[2].State, s.Deliveries[3].State)
	}
	if do(t, &s, model.Input{Cmd: model.CPartRemove, Part: s.Threads[1].Address}) != model.RInvalid {
		t.Fatal("removed a thread's last agent")
	}

	ok(do(t, &s, model.Input{Cmd: model.CUpdate, Thread: 1, Fields: model.FieldTitle | model.FieldPin, Text: "Fixed", Pin: true}))
	if th := s.Threads[1]; th.Title != "Fixed" || !th.Pinned || th.Archived {
		t.Fatalf("updated %+v", th)
	}
	ok(do(t, &s, model.Input{Cmd: model.CProjectUpdate, Project: 0, Text: "maid", Path: "/src/maid2"}))
	ok(do(t, &s, model.Input{Cmd: model.CInstanceUpdate, Instance: 1, Text: "codex --fast"}))
	if s.Projects[0].Path != "/src/maid2" || s.Instances[1].Settings != "codex --fast" {
		t.Fatalf("project %+v, instance %+v", s.Projects[0], s.Instances[1])
	}
	b := s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CDelete, Thread: 1})
	if !s.Threads[1].Deleted || b.Changes[0].Row != model.RowThread || b.Changes[0].Op != model.OpDelete {
		t.Fatalf("delete: %+v, changes %v", s.Threads[1], b.Changes)
	}
	if do(t, &s, model.Input{Cmd: model.CSend, Thread: 1, Part: model.NoPart, Delivery: 4}) != model.RInvalid {
		t.Fatal("sent to a deleted thread")
	}
	ok(do(t, &s, model.Input{Cmd: model.CProjectRemove, Project: 0}))
}

func TestItemStop(t *testing.T) {
	s := New(1, 1, 1, false)
	s.StopTask = true
	ev := func(in model.Input) model.Batch {
		in.Kind, in.Slot, in.Gen = model.IEvent, 0, 1
		return s.Step(in)
	}
	if do(t, &s, model.Input{Cmd: model.CSend, Part: 0, Delivery: 1}) != model.ROK {
		t.Fatal("send")
	}
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1})
	b = ev(model.Input{Ev: model.EvOpened, Effect: b.Effects[0].ID})
	ev(model.Input{Ev: model.EvAccepted, Effect: b.Effects[0].ID, Delivery: 1, Turn: 1})
	ev(model.Input{Ev: model.EvTaskStarted, Item: 3, Turn: 1})
	if it := s.Items[3]; it.Kind != model.ItemTask || it.Status != model.ItemRunning || s.Parts[0].Tasks != 1 {
		t.Fatalf("task item %+v", it)
	}
	ev(model.Input{Ev: model.EvItem, Item: 4, Turn: 1, ItemKind: model.ItemMessage})
	b = ev(model.Input{Ev: model.EvAppend, Item: 4, Text: "héllo"})
	if c := b.Changes; len(c) != 1 || c[0].Op != model.OpAppend || c[0].Offset != 0 || s.Items[4].Text() != "héllo" {
		t.Fatalf("append: changes %v, text %q", c, s.Items[4].Text())
	}
	if do(t, &s, model.Input{Cmd: model.CItemStop, Item: 4}) != model.RInvalid {
		t.Fatal("stopped an item that isn't a task")
	}
	in := model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CItemStop, Item: 3}
	if b := s.Step(in); len(b.Effects) != 1 || b.Effects[0].Kind != model.EStopTask || b.Effects[0].Item != 3 {
		t.Fatalf("item.stop effects %v", b.Effects)
	}
	ev(model.Input{Ev: model.EvTaskEnded, Item: 3})
	if s.Items[3].Status != model.ItemDone || s.Parts[0].Tasks != 0 {
		t.Fatalf("after the task ended: %+v, tasks %d", s.Items[3], s.Parts[0].Tasks)
	}
}

func TestConfig(t *testing.T) {
	s := New(1, 1, 1, false)
	ev := func(in model.Input) model.Batch {
		in.Kind, in.Slot, in.Gen = model.IEvent, 0, 1
		return s.Step(in)
	}
	if do(t, &s, model.Input{Cmd: model.CConfig, Part: 0, Text: "opus"}) != model.ROK ||
		do(t, &s, model.Input{Cmd: model.CSend, Part: 0, Delivery: 1}) != model.ROK {
		t.Fatal("commands")
	}
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1})
	if e := b.Effects[0]; e.Kind != model.EOpen || e.Text != "opus" {
		t.Fatalf("open %+v", e)
	}
	ev(model.Input{Ev: model.EvOpened, Effect: b.Effects[0].ID, Text: "opus"})
	if pt := s.Parts[0]; pt.Applied != "opus" || pt.Configuring {
		t.Fatalf("after open: %+v", pt)
	}
	ev(model.Input{Ev: model.EvConfig, Text: "plan"})
	if s.Parts[0].Config != "plan" {
		t.Fatalf("the agent's own change wasn't kept: %+v", s.Parts[0])
	}
	in := model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CConfig, Part: 0, Text: "bogus"}
	b = s.Step(in)
	i := slices.IndexFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EConfigure })
	if i < 0 || b.Effects[i].Text != "bogus" {
		t.Fatalf("configure effects %v", b.Effects)
	}
	ev(model.Input{Ev: model.EvFailed, Effect: b.Effects[i].ID})
	if pt := s.Parts[0]; pt.Config != "plan" || pt.Configuring {
		t.Fatalf("after a refused configure: %+v", pt)
	}
}

func TestOperations(t *testing.T) {
	s := New(1, 2, 1, true)
	if do(t, &s, model.Input{Cmd: model.CFork, Thread: 1, Part: 0, Turn: 7}) != model.RInvalid {
		t.Fatal("forked after a turn that isn't the participant's")
	}
	if do(t, &s, model.Input{Cmd: model.CImport, Thread: 1, Text: "native-1"}) != model.ROK {
		t.Fatal("import")
	}
	o := s.Threads[1].Op
	if op := s.Ops[o]; op.Kind != model.OpImport || op.Key != "native-1" || op.Part != 1 || op.State != model.OpRunning {
		t.Fatalf("operation %+v", op)
	}
	if do(t, &s, model.Input{Cmd: model.CImport, Thread: 1}) != model.RInvalid {
		t.Fatal("retried an operation that hasn't failed")
	}
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1})
	if len(b.Effects) != 1 || b.Effects[0].Kind != model.EOpen || b.Effects[0].Op != o {
		t.Fatalf("effects %v", b.Effects)
	}
	s.Step(model.Input{Kind: model.IEvent, Ev: model.EvFailed, Effect: b.Effects[0].ID, Slot: 0, Gen: 1, Part: 1})
	if s.Ops[o].State != model.OpFailed || s.Threads[1].Hold != model.HoldNone {
		t.Fatalf("after the open failed: %+v, hold %d", s.Ops[o], s.Threads[1].Hold)
	}
	if do(t, &s, model.Input{Cmd: model.CImport, Thread: 1}) != model.ROK || s.Ops[o].State != model.OpRunning {
		t.Fatal("retry")
	}
	if do(t, &s, model.Input{Cmd: model.CDelete, Thread: 1}) != model.ROK || s.Ops[o].State != model.OpFailed {
		t.Fatalf("delete left operation %+v", s.Ops[o])
	}
}

func TestSignedIn(t *testing.T) {
	s := New(2, 0, 1, true)
	s.Parts[0].Session = model.SLive
	s.Step(model.Input{Kind: model.ISignedIn, Instance: 0})
	if !s.Parts[0].Stale || s.Parts[1].Stale {
		t.Fatalf("stale: %v %v", s.Parts[0].Stale, s.Parts[1].Stale)
	}
}

// TestContainedUndoesACreatedThread: a failed step that made a thread is undone with it, and
// has nothing to freeze.
func TestContainedUndoesACreatedThread(t *testing.T) {
	s := New(1, 1, 1, false)
	in := model.Input{Kind: model.ICommand, Seq: 1, Cmd: model.CCreate, Thread: 1, Delivery: 1}
	b, err := s.Contained(in, func(*State, model.Batch) error { return errors.New("seeded") })
	if err == nil || len(s.Threads) != 1 || len(s.Parts) != 1 || len(b.Changes) != 0 {
		t.Fatalf("err %v, %d threads, %d participants, changes %v", err, len(s.Threads), len(s.Parts), b.Changes)
	}
}
