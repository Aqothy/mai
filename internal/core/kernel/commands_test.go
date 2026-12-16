package kernel

import (
	"testing"

	"github.com/Aqothy/maiD/internal/core/model"
)

// do applies a command as client 0's next and returns its result.
func do(t *testing.T, s *State, in model.Input) model.Result {
	t.Helper()
	in.Kind, in.Seq = model.ICommand, s.Clients[0].LastSeq+1
	b := s.Step(in)
	if err := s.Asserts(s.undo.deliveries.n, b); err != nil {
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
