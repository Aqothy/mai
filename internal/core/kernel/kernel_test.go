package kernel

import (
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/Aqothy/maiD/internal/core/model"
)

// These tests hold what the checker (kernel/check) can't see: exact payloads, IDs no client
// should send, sizes past its small scopes, and instances it doesn't mix. What the kernel does
// over time is the checker's.

// rig steps a kernel as its daemon does, self-checking every step.
type rig struct {
	*testing.T
	s *State
}

func (r rig) step(in model.Input) model.Batch {
	r.Helper()
	b := r.s.Step(in)
	if err := errors.Join(r.s.Asserts(b), r.s.Invariants()); err != nil {
		r.Fatal(err)
	}
	return b
}

// try applies client 0's next command, and do one that must work.
func (r rig) try(in model.Input) (model.Batch, model.Result) {
	r.Helper()
	in.Kind, in.Seq = model.ICommand, r.s.Clients[0].LastSeq+1
	b := r.step(in)
	return b, b.Replies[0].Result
}

func (r rig) do(in model.Input) model.Batch {
	r.Helper()
	b, res := r.try(in)
	if res != model.ROK {
		r.Fatalf("%v: result %v", in.Cmd, res)
	}
	return b
}

// ev is an event from p's process.
func (r rig) ev(p model.ParticipantID, in model.Input) model.Batch {
	r.Helper()
	slot := r.s.Parts[p].Slot
	in.Kind, in.Slot, in.Gen, in.Part = model.IEvent, slot, r.s.Procs[slot].Gen, p
	return r.step(in)
}

func (r rig) started(p model.ParticipantID, caps model.Caps) model.Batch {
	r.Helper()
	slot := r.s.Parts[p].Slot
	return r.step(model.Input{Kind: model.IProcStarted, Slot: slot, Gen: r.s.Procs[slot].Gen, Caps: caps})
}

// run sends message d to p, whose process isn't up, and has it taken as turn d.
func (r rig) run(p model.ParticipantID, d model.DeliveryID, caps model.Caps) {
	r.Helper()
	r.do(model.Input{Cmd: model.CSend, Thread: r.s.Parts[p].Thread, Part: p, Delivery: d})
	b := r.ev(p, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(p, caps), model.EOpen).ID})
	r.ev(p, model.Input{Ev: model.EvAccepted, Effect: r.only(b, model.EPrompt).ID, Turn: model.TurnID(d)})
}

// only returns b's one effect, which is of kind.
func (r rig) only(b model.Batch, kind model.EKind) model.Effect {
	r.Helper()
	if len(b.Effects) != 1 || b.Effects[0].Kind != kind {
		r.Fatalf("effects %v, want one %v", b.Effects, kind)
	}
	return b.Effects[0]
}

func newRig(t *testing.T, threads int) rig {
	s := New(threads, 0, 1, false)
	s.IdleAfter, s.ContinueWithin = 1<<40, 1<<40
	return rig{t, &s}
}

func TestCommandPayloads(t *testing.T) {
	r := newRig(t, 0)
	s := r.s
	r.do(model.Input{Cmd: model.CProjectAdd, Text: "maiD", Path: "/src/maid"})
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance, Provider: "codex", Text: "codex"})
	r.do(model.Input{Cmd: model.CCreate, Instance: 1, Project: 0, Text: "Fix", Delivery: 1})
	if th, p := s.Threads[0], s.Parts[0]; th.Title != "Fix" || th.Project != 0 || th.Draft || s.Deliveries[1].To != 0 ||
		p.Slot != s.Instances[1].Slot {
		t.Fatalf("created %+v with %+v", th, p)
	}
	if e, want := r.s.Inflight[0], (model.Effect{ID: 1, Kind: model.EStart, Slot: 0, Gen: 1, Part: model.NoPart, Thread: model.NoThread}); !reflect.DeepEqual(e, want) {
		t.Fatalf("effect %+v, want %+v", e, want)
	}
	for d := range model.DeliveryID(3) { // d2..d4 queue behind d1
		r.do(model.Input{Cmd: model.CSend, Part: model.NoPart, Delivery: d + 2})
	}
	r.do(model.Input{Cmd: model.CMove, Delivery: 4, Index: 1})
	if q := s.Threads[0].Queue; !slices.Equal(q, []model.DeliveryID{1, 4, 2, 3}) {
		t.Fatalf("queue %v after moving d4 to index 1", q)
	}
	r.do(model.Input{Cmd: model.CMove, Delivery: 4, Index: math.MaxInt})
	if q := s.Threads[0].Queue; !slices.Equal(q, []model.DeliveryID{1, 2, 3, 4}) {
		t.Fatalf("queue %v after moving d4 to the end", q)
	}
	r.step(model.Input{Kind: model.ITick, At: 1000})
	r.do(model.Input{Cmd: model.CSend, Part: model.NoPart, Delivery: 5, Steer: true})
	r.do(model.Input{Cmd: model.CSendNow, Delivery: 3})
	if th := s.Threads[0]; !slices.Equal(th.Queue, []model.DeliveryID{3, 5, 1, 2, 4}) || th.LastActive != 1000 {
		t.Fatalf("%+v after steering with d5, then sending d3 now", th)
	}
	r.do(model.Input{Cmd: model.CUpdate, Fields: model.FieldTitle | model.FieldPin, Text: "Fixed", Pin: true})
	if th := s.Threads[0]; th.Title != "Fixed" || !th.Pinned || th.Archived {
		t.Fatalf("updated %+v", th)
	}
	r.do(model.Input{Cmd: model.CProjectUpdate, Text: "maid", Path: "/src/maid2"})
	r.do(model.Input{Cmd: model.CInstanceUpdate, Instance: 1, Text: "codex --fast"})
	if p, in := s.Projects[0], s.Instances[1]; p.Name != "maid" || p.Path != "/src/maid2" || in.Settings != "codex --fast" || in.Provider != "codex" {
		t.Fatalf("project %+v, instance %+v", p, in)
	}

	gone := func(b model.Batch, row model.Row, key int) {
		t.Helper()
		if !slices.ContainsFunc(b.Changes, func(c model.Change) bool { return c.Row == row && c.Key == key && c.Op == model.OpDelete }) {
			t.Fatalf("changes %v leave no tombstone for row %v %d", b.Changes, row, key)
		}
	}
	b := r.do(model.Input{Cmd: model.CProjectRemove, Force: true})
	gone(b, model.RowProject, 0)
	gone(b, model.RowThread, 0)
	r.step(model.Input{Kind: model.IProcExited, Slot: s.Instances[1].Slot, Gen: 1})
	gone(r.do(model.Input{Cmd: model.CInstanceRemove, Instance: 1}), model.RowInstance, 1)
}

// A client's ID for a row that doesn't exist, or that it may not make, changes nothing.
func TestInvalidIDs(t *testing.T) {
	r := newRig(t, 2)
	r.run(0, 1, model.Caps{})
	r.ev(0, model.Input{Ev: model.EvRequest, Request: 3, Turn: 1})
	before := r.s.Clone()
	for _, in := range []model.Input{
		{Cmd: model.CSend, Thread: 99, Part: model.NoPart, Delivery: 2},
		{Cmd: model.CSend, Part: 99, Delivery: 2},
		{Cmd: model.CSend, Delivery: 1},
		{Cmd: model.CSend, Delivery: -1},
		{Cmd: model.CSend},
		{Cmd: model.CSendNow, Delivery: 99},
		{Cmd: model.CCancel},
		{Cmd: model.CMove, Delivery: -1},
		{Cmd: model.CMove, Delivery: 1}, // its agent has it
		{Cmd: model.CPartRemove, Part: 99},
		{Cmd: model.CPartRelease, Part: -1},
		{Cmd: model.CConfig, Part: 99},
		{Cmd: model.CSpawn, Part: 99, Thread: 2},
		{Cmd: model.CSpawn, Thread: 0},
		{Cmd: model.CSpawn, Thread: 2, Instance: 99},
		{Cmd: model.CAnswer, Request: 2, Text: "yes"},
		{Cmd: model.CAnswer, Request: 99, Text: "yes"},
		{Cmd: model.CItemStop, Item: 99},
		{Cmd: model.CStop, Thread: 99},
		{Cmd: model.CUpdate, Thread: -1, Fields: model.FieldPin, Pin: true},
		{Cmd: model.CDelete, Thread: 99},
		{Cmd: model.CHandoff, Part: 99},
		{Cmd: model.CHandoff, Part: 1},
		{Cmd: model.CPartAdd, Instance: 99},
		{Cmd: model.CProjectAdd, Project: -1},
		{Cmd: model.CProjectUpdate, Project: 99},
		{Cmd: model.CProjectRemove, Project: -1},
		{Cmd: model.CInstanceAdd, Instance: 0},
		{Cmd: model.CInstanceAdd, Instance: -1},
		{Cmd: model.CInstanceUpdate, Instance: 99},
		{Cmd: model.CInstanceRemove, Instance: -1},
		{Cmd: model.CCreate, Thread: -1, Project: model.NoProject},
		{Cmd: model.CCreate, Thread: 0, Project: model.NoProject},
		{Cmd: model.CCreate, Thread: 2, Project: 99},
		{Cmd: model.CCreate, Thread: 2, Project: model.NoProject, Instance: 99},
		{Cmd: model.CCreate, Thread: 2, Project: model.NoProject, Delivery: 1},
		{Cmd: model.CFork, Thread: 2, Turn: 99},
	} {
		if _, res := r.try(in); res != model.RInvalid {
			t.Errorf("%+v: result %v, want invalid", in, res)
		}
	}
	r.s.Clients, r.s.Rev = before.Clients, before.Rev
	if !reflect.DeepEqual(r.s.Clone(), before) {
		t.Errorf("invalid commands changed the state: %+v, was %+v", r.s, before)
	}
}

// The daemon may leave gaps in the IDs it gives out: a row grown for one is no row.
func TestIDGaps(t *testing.T) {
	r := newRig(t, 0)
	changed := func(b model.Batch, row model.Row, key int) {
		t.Helper()
		for _, c := range b.Changes {
			if c.Row == row && c.Key != key {
				t.Fatalf("changes %v, want of row %v only %d", b.Changes, row, key)
			}
		}
	}
	changed(r.do(model.Input{Cmd: model.CProjectAdd, Project: 4, Path: "/p"}), model.RowProject, 4)
	changed(r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 3}), model.RowInstance, 3)
	b := r.do(model.Input{Cmd: model.CCreate, Thread: 5, Instance: 3, Project: 4, Delivery: 7})
	changed(b, model.RowThread, 5)
	changed(b, model.RowDelivery, 7)
	b = r.ev(0, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(0, model.Caps{}), model.EOpen).ID})
	r.ev(0, model.Input{Ev: model.EvAccepted, Effect: r.only(b, model.EPrompt).ID, Turn: 9})
	changed(r.ev(0, model.Input{Ev: model.EvRequest, Request: 6, Turn: 9}), model.RowRequest, 6)
	changed(r.ev(0, model.Input{Ev: model.EvItem, Item: 8, Turn: 9}), model.RowItem, 8)
	r.do(model.Input{Cmd: model.CSend, Delivery: 3, Thread: 5}) // a gap's ID, given out before a later one
	for _, id := range []model.ThreadID{2, 99} {
		if b := r.step(model.Input{Kind: model.IView, Thread: id, Open: true}); len(b.Changes) != 0 {
			t.Fatalf("a client showing a thread that isn't there changed %v", b.Changes)
		}
	}
	for _, in := range []model.Input{
		{Cmd: model.CStop, Thread: 2},
		{Cmd: model.CCancel, Delivery: 4},
		{Cmd: model.CMove, Delivery: 4},
		{Cmd: model.CAnswer, Request: 5},
		{Cmd: model.CCreate, Thread: 6, Instance: 3, Project: 2},
		{Cmd: model.CCreate, Thread: 6, Instance: 1, Project: 4},
		{Cmd: model.CProjectRemove, Project: 4},
	} {
		if _, res := r.try(in); res != model.RInvalid {
			t.Errorf("%+v: result %v, want invalid", in, res)
		}
	}
	r.do(model.Input{Cmd: model.CProjectAdd, Project: 0, Path: "/q"})
	if b := r.do(model.Input{Cmd: model.CProjectRemove, Project: 0, Force: true}); slices.ContainsFunc(b.Changes, func(c model.Change) bool { return c.Row == model.RowThread }) {
		t.Fatalf("removing a project no thread is in changed %v", b.Changes)
	}
	r.do(model.Input{Cmd: model.CInstanceRemove, Instance: 0})
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 2})
	r.do(model.Input{Cmd: model.CPartAdd, Thread: 5, Instance: 2})
	r.do(model.Input{Cmd: model.CPartRemove, Part: model.ParticipantID(len(r.s.Parts) - 1)})
	r.do(model.Input{Cmd: model.CInstanceRemove, Instance: 2}) // only a removed agent was on it
	r.do(model.Input{Cmd: model.CDelete, Thread: 5})
	r.do(model.Input{Cmd: model.CProjectRemove, Project: 4})
	if b := r.s.Step(model.Input{Kind: model.ICommand, Client: 3, Seq: 1, Cmd: model.CDelete, Thread: 5}); len(b.Changes) != 1 || b.Changes[0].Key != 3 {
		t.Fatalf("client 3's first command changed %v, want its row alone", b.Changes)
	}
}

// Text streams as deltas at their offsets. An item leaves memory once its turn, or a background
// task, has ended.
func TestItemText(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, model.Caps{StopTask: true})
	item := func(id model.ItemID, kind model.ItemKind, st model.ItemStatus) {
		r.ev(0, model.Input{Ev: model.EvItem, Item: id, Turn: 1, ItemKind: kind, Status: st})
	}
	say := func(id model.ItemID, text string, offset int) {
		t.Helper()
		b := r.ev(0, model.Input{Ev: model.EvAppend, Item: id, Text: text})
		if c := b.Changes; len(c) != 1 || c[0].Op != model.OpAppend || c[0].Offset != offset || c[0].Text != text {
			t.Fatalf("append %q: changes %v", text, c)
		}
	}
	texts := func(want map[model.ItemID]string) {
		t.Helper()
		got := map[model.ItemID]string{}
		for i, it := range r.s.Items {
			got[i] = it.Text()
		}
		if !maps.Equal(got, want) {
			t.Fatalf("items %v in memory, want %v", got, want)
		}
	}
	item(3, model.ItemTask, model.ItemRunning)
	item(4, model.ItemMessage, model.ItemRunning)
	say(4, "hé", 0)
	say(4, "llo", 3)
	say(3, "out", 0)
	texts(map[model.ItemID]string{3: "out", 4: "héllo"})
	if turn := r.s.Items[4].Turn; turn != 1 {
		t.Fatalf("the message is of turn %d", turn)
	}
	if _, res := r.try(model.Input{Cmd: model.CItemStop, Item: 4}); res != model.RInvalid {
		t.Fatal("stopped an item that isn't a task")
	}
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	say(3, "put", 3)
	say(4, "!", 6) // it runs on after its turn
	texts(map[model.ItemID]string{3: "output", 4: "héllo!"})
	item(4, model.ItemMessage, model.ItemDone)
	texts(map[model.ItemID]string{3: "output"})
	item(3, model.ItemTask, model.ItemRunning) // its fields changed; it is still the one task
	item(3, model.ItemTask, model.ItemDone)
	item(3, model.ItemTask, model.ItemDone)
	if n := r.s.Parts[0].Tasks; n != 0 {
		t.Fatalf("%d tasks run", n)
	}
	texts(nil)

	// Text the daemon keeps elsewhere comes as its length alone; an item may belong to no turn.
	r.ev(0, model.Input{Ev: model.EvItem, Item: 5})
	if b := r.ev(0, model.Input{Ev: model.EvAppend, Item: 5, TextLen: 7}); b.Changes[0].Text != "" || len(r.s.Items[5].Segs) != 0 || r.s.Items[5].Len != 7 {
		t.Fatalf("changes %v, item %+v", b.Changes, r.s.Items[5])
	}
	r.ev(0, model.Input{Ev: model.EvItem, Item: 5, Status: model.ItemDone})
	if b := r.ev(0, model.Input{Ev: model.EvAppend, Item: 5, Text: "late"}); len(b.Changes) != 0 {
		t.Fatalf("text for an item that ended changed %v", b.Changes)
	}
	texts(nil)

	r.ev(0, model.Input{Ev: model.EvItem, Item: 6, ItemKind: model.ItemTask})
	r.do(model.Input{Cmd: model.CStop, Force: true})
	if _, res := r.try(model.Input{Cmd: model.CPartRelease}); res != model.RInvalid {
		t.Fatal("asked a process being killed to release its session")
	}
	if _, res := r.try(model.Input{Cmd: model.CItemStop, Item: 6}); res != model.RInvalid {
		t.Fatal("asked a process being killed to stop a task")
	}
}

// An agent that changes one setting leaves the others, and the person's pending changes, alone.
func TestSettingsMerge(t *testing.T) {
	r := newRig(t, 1)
	set := func(kv ...string) (out []model.Setting) {
		for i := 0; i < len(kv); i += 2 {
			out = append(out, model.Setting{ID: kv[i], Value: kv[i+1]})
		}
		return out
	}
	r.do(model.Input{Cmd: model.CConfig, Settings: set("model", "opus")})
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	e := r.only(r.started(0, model.Caps{}), model.EOpen)
	if !slices.Equal(e.Settings, set("model", "opus")) {
		t.Fatalf("open %+v", e)
	}
	r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID, Settings: set("mode", "default", "model", "opus")})
	e = r.only(r.do(model.Input{Cmd: model.CConfig, Settings: set("effort", "high")}), model.EConfigure)
	r.ev(0, model.Input{Ev: model.EvConfig, Settings: set("mode", "plan")})
	r.ev(0, model.Input{Ev: model.EvDone, Effect: e.ID, Settings: set("effort", "high")})
	if pt := r.s.Parts[0]; !slices.Equal(pt.Settings, set("effort", "high", "mode", "plan", "model", "opus")) || len(pt.Pending) != 0 {
		t.Fatalf("after both changes: %+v", pt)
	}
}

// A fork to another provider's agent opens a new session, which its first message hands the
// copied turns: only the agent that made a session can fork it.
func TestForkToAnotherProvider(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, model.Caps{Fork: true})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Provider: "other"})
	r.do(model.Input{Cmd: model.CFork, Thread: 1, Turn: 1, Instance: 1, Delivery: 2})
	e := r.only(r.started(1, model.Caps{Fork: true}), model.EOpen)
	if e.Origin.Kind != model.OriginNew || r.s.Threads[1].Origin.Via != model.ViaHistory {
		t.Fatalf("opened as %+v, via %v", e.Origin, r.s.Threads[1].Origin.Via)
	}
	if e := r.only(r.ev(1, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt); e.Lo != 0 || e.Hi != 1 {
		t.Fatalf("the first message carries turns %d..%d, want 0..1", e.Lo, e.Hi)
	}
}

// ACP agents run a process per folder, which its threads share.
func TestProcessPerFolder(t *testing.T) {
	r := newRig(t, 0)
	for p := range model.ProjectID(2) {
		r.do(model.Input{Cmd: model.CProjectAdd, Project: p, Path: "/p"})
	}
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstanceFolder})
	var slots []int
	for i, project := range []model.ProjectID{0, 0, 1} {
		r.do(model.Input{Cmd: model.CCreate, Thread: model.ThreadID(i), Instance: 1, Project: project})
		slots = append(slots, r.s.Parts[i].Slot)
	}
	if slots[0] != slots[1] || slots[0] == slots[2] || r.s.Procs[slots[2]].Project != 1 {
		t.Fatalf("slots %v, processes %+v", slots, r.s.Procs)
	}
}

// A retried command gets its first answer, for the last ClientResultWindow commands.
func TestClientResultWindow(t *testing.T) {
	r := newRig(t, 1)
	seqs := 3 * model.ClientResultWindow // past where the results' array is reallocated
	in := func(seq int) model.Input {    // every other one fails
		return model.Input{Kind: model.ICommand, Client: 2, Seq: seq, Cmd: model.CUpdate, Thread: model.ThreadID(seq % 2)}
	}
	var first []model.Reply
	for seq := 1; seq <= seqs; seq++ {
		first = append(first, r.step(in(seq)).Replies[0])
	}
	for seq := 1; seq <= seqs; seq++ {
		want := first[seq-1]
		want.Replay = true
		if seq <= seqs-model.ClientResultWindow {
			want.Result, want.Rev = model.RAlreadyApplied, r.s.Rev
		}
		if got := r.step(in(seq)).Replies[0]; got != want {
			t.Fatalf("retry of command %d: %+v, want %+v", seq, got, want)
		}
	}
}

// Contained undoes a failed step and takes it again with the threads it changed frozen, and
// without the input when it still fails; a step that fails with nothing to freeze is undone.
func TestContained(t *testing.T) {
	seeded := errors.New("seeded")
	r := newRig(t, 2)
	for p := range model.ParticipantID(2) {
		r.run(p, model.DeliveryID(p+1), model.Caps{})
	}
	send := model.Input{Kind: model.ICommand, Seq: r.s.Clients[0].LastSeq + 1, Cmd: model.CSend, Thread: 1, Part: 1, Delivery: 3}
	before := r.s.Clone()
	b, err := r.s.Contained(send, func(s *State, _ model.Batch) error {
		if s.Threads[1].Hold != model.HoldFrozen {
			return seeded
		}
		return s.Invariants()
	})
	if err != seeded || r.s.Threads[1].Hold != model.HoldFrozen || inRange(r.s.Deliveries, model.DeliveryID(3)) ||
		!reflect.DeepEqual(r.s.Threads[0], before.Threads[0]) {
		t.Fatalf("err %v, threads %+v, want only t1 frozen and d3 not made", err, r.s.Threads)
	}
	if b.Replies[0].Result != model.RFrozen || !slices.ContainsFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EKill && e.Slot == r.s.Parts[1].Slot }) {
		t.Fatalf("replies %v, effects %v, want frozen and its process ended", b.Replies, b.Effects)
	}

	// An event that fails even so is dropped.
	ended := model.Input{Kind: model.IEvent, Slot: r.s.Parts[0].Slot, Gen: 1, Ev: model.EvTurnEnded, Turn: 1}
	b, err = r.s.Contained(ended, func(s *State, _ model.Batch) error {
		switch {
		case s.Threads[0].Hold != model.HoldFrozen:
			return seeded
		case s.Parts[0].Running == 0:
			return errors.New("the second failure, which says less")
		}
		return s.Invariants()
	})
	if err != seeded || r.s.Threads[0].Hold != model.HoldFrozen || r.s.Parts[0].Running != 1 || len(b.Replies) != 0 {
		t.Fatalf("err %v, t0 %+v, want it frozen with its turn running", err, r.s.Threads[0])
	}

	// A command that fails even so isn't dropped, or its client would never learn of it.
	rename := model.Input{Kind: model.ICommand, Seq: r.s.Clients[0].LastSeq + 1, Cmd: model.CUpdate, Thread: 1, Fields: model.FieldTitle}
	r.do(model.Input{Cmd: model.CRebuild, Thread: 1})
	rename.Seq++
	before = r.s.Clone()
	b, err = r.s.Contained(rename, func(*State, model.Batch) error { return seeded })
	if err != seeded || len(b.Replies) != 0 || !reflect.DeepEqual(r.s.Clone(), before) {
		t.Fatalf("err %v, batch %+v, want the rename undone", err, b)
	}

	// So is text that fails, and a panic halfway freezes what it had touched.
	r.do(model.Input{Cmd: model.CRebuild, Thread: 0})
	for name, in := range map[string]model.Input{"text": {Ev: model.EvItem, Item: 1, Turn: 1}, "a panic": {Ev: model.EvDone, Effect: 999}} {
		c := r.s.Clone()
		in.Kind, in.Slot, in.Gen = model.IEvent, c.Parts[0].Slot, 1
		check := func(s *State, _ model.Batch) error {
			if s.Threads[0].Hold != model.HoldFrozen {
				return seeded
			}
			return s.Invariants()
		}
		c.Procs[in.Slot].KillGen = 0
		if _, err := c.Contained(in, check); err == nil || c.Threads[0].Hold != model.HoldFrozen {
			t.Errorf("%s: err %v, hold %d, want t0 frozen", name, err, c.Threads[0].Hold)
		}
	}

	// An agent's call that fails even so is dropped too: its caller is frozen, and isn't waiting.
	c := before.Clone()
	fails := 2
	b, err = c.Contained(model.Input{Kind: model.IAgent, Part: 1, Slot: c.Parts[1].Slot, Gen: 1, Key: 1, Thread: 2}, func(*State, model.Batch) error {
		if fails--; fails >= 0 {
			return seeded
		}
		return nil
	})
	if err != seeded || b.Rev == 0 {
		t.Fatalf("err %v, batch %+v, want the call dropped", err, b)
	}

	// The threads the rules reached count too: one whose session pressure releases, and one that
	// answers its parent since its child settled.
	r = newRig(t, 1)
	r.run(0, 1, model.Caps{Resumable: true})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	unless := func(t model.ThreadID) func(*State, model.Batch) error {
		return func(s *State, _ model.Batch) error {
			if s.Threads[t].Hold != model.HoldFrozen {
				return seeded
			}
			return nil
		}
	}
	if _, err = r.s.Contained(model.Input{Kind: model.IPressure}, unless(0)); err != seeded || r.s.Threads[0].Hold != model.HoldFrozen {
		t.Fatalf("pressure: err %v, %+v, want t0 frozen", err, r.s.Threads[0])
	}
	r = newRig(t, 1)
	r.do(model.Input{Cmd: model.CSpawn, Thread: 1})
	r.do(model.Input{Cmd: model.CSpawn, Part: 1, Thread: 2})
	r.do(model.Input{Cmd: model.CCancel, Delivery: 2}) // t2 answers t1 with d3
	r.do(model.Input{Cmd: model.CSend, Part: 2, Delivery: 9})
	r.do(model.Input{Cmd: model.CCancel, Delivery: 1})
	r.do(model.Input{Cmd: model.CCancel, Delivery: 3})
	last := model.Input{Kind: model.ICommand, Seq: r.s.Clients[0].LastSeq + 1, Cmd: model.CCancel, Delivery: 9}
	if _, err = r.s.Contained(last, unless(1)); err != seeded || r.s.Threads[1].Hold != model.HoldFrozen {
		t.Fatalf("an answer: err %v, %+v, want t1 frozen", err, r.s.Threads[1])
	}
	r = newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	before = r.s.Clone()

	// A thread the step made is gone with it, so nothing is left to freeze, and a panic is a
	// failure like any other.
	create := model.Input{Kind: model.ICommand, Seq: r.s.Clients[0].LastSeq + 1, Cmd: model.CCreate, Thread: 2, Project: model.NoProject}
	before = r.s.Clone()
	b, err = r.s.Contained(create, func(*State, model.Batch) error { return seeded })
	if err != seeded || len(b.Replies) != 0 || !reflect.DeepEqual(r.s.Clone(), before) {
		t.Fatalf("err %v, batch %+v, want the create undone", err, b)
	}
	// The thread that made one is frozen without it.
	r.run(0, 1, model.Caps{})
	child := model.ThreadID(len(r.s.Threads))
	spawn := model.Input{Kind: model.IAgent, Slot: r.s.Parts[0].Slot, Gen: 1, Key: 1, Thread: child}
	b, err = r.s.Contained(spawn, unless(0))
	if err != seeded || r.s.Threads[0].Hold != model.HoldFrozen || inRange(r.s.Threads, child) || len(b.Changes) == 0 {
		t.Fatalf("err %v, batch %+v, want t0 frozen and no child", err, b)
	}
	for _, kind := range []model.IKind{model.IProcExited, model.IEvent} { // no thread to freeze
		if b, err = r.s.Contained(model.Input{Kind: kind, Slot: 99}, (*State).Asserts); err == nil || !reflect.DeepEqual(b, model.Batch{}) {
			t.Fatalf("input %v: err %v, batch %+v, want the panic reported", kind, err, b)
		}
	}
}

// Past the warm set's bound the session used least goes, never one a client shows; under memory
// pressure one goes at a time, one a client shows last.
func TestWhichSessionGoes(t *testing.T) {
	r := newRig(t, 4)
	r.s.WarmMax = 2
	released := func(b model.Batch) (ps []model.ParticipantID) {
		for _, e := range b.Effects {
			if e.Kind == model.ERelease {
				ps = append(ps, e.Part)
			}
		}
		return ps
	}
	want := func(when string, b model.Batch, ps ...model.ParticipantID) {
		t.Helper()
		if got := released(b); !slices.Equal(got, ps) {
			t.Fatalf("%s: released %v, want %v", when, got, ps)
		}
	}
	for p := range model.ParticipantID(4) {
		r.run(p, model.DeliveryID(p+1), model.Caps{Resumable: true})
	}
	r.step(model.Input{Kind: model.IView, Thread: 3, Open: true})
	var b model.Batch
	for i, p := range []model.ParticipantID{3, 2, 0, 1} { // t3 was used first, but is shown
		r.step(model.Input{Kind: model.ITick, At: int64(10 * (i + 1))})
		b = r.ev(p, model.Input{Ev: model.EvTurnEnded, Turn: model.TurnID(p + 1)})
	}
	want("three unshown", b, 2)
	if due := 30 + r.s.IdleAfter; b.Wake != due {
		t.Fatalf("woken at %d, want when t0 has been idle long enough, %d", b.Wake, due)
	}
	want("pressure", r.step(model.Input{Kind: model.IPressure}), 0)
	want("pressure", r.step(model.Input{Kind: model.IPressure}), 1)
	want("pressure", r.step(model.Input{Kind: model.IPressure}), 3)
	want("pressure", r.step(model.Input{Kind: model.IPressure}))
}

// A fork opens natively only if its source's session has every turn copied: here p1's turn ended
// while p0's ran, so p0 was never given it.
func TestForkGap(t *testing.T) {
	caps := model.Caps{Fork: true, Resumable: true, Steer: true}
	fork := func(r rig, child model.ThreadID, at model.TurnID) model.Effect {
		p := model.ParticipantID(len(r.s.Parts))
		r.do(model.Input{Cmd: model.CFork, Thread: child, Turn: at, Delivery: model.DeliveryID(len(r.s.Deliveries))})
		return r.only(r.started(p, caps), model.EOpen)
	}
	chat := func() rig {
		r := newRig(t, 1)
		r.do(model.Input{Cmd: model.CPartAdd})
		r.run(1, 1, caps)
		r.ev(1, model.Input{Ev: model.EvTurnEnded, Turn: 1})
		r.run(0, 2, caps)
		return r
	}
	r := chat()
	r.ev(1, model.Input{Ev: model.EvTurnStarted, Turn: 3})
	r.ev(1, model.Input{Ev: model.EvTurnEnded, Turn: 3})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 2})
	if e := fork(r, 1, 2); e.Origin.Kind != model.OriginNew || r.s.Threads[1].Origin.Via != model.ViaHistory {
		t.Fatalf("a fork whose source lacks turn 3 opens as %+v", e.Origin)
	}

	// A turn its agent started by itself has all the agent had seen.
	r = newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(1, 1, caps)
	r.ev(1, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	r.run(0, 2, caps)
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 2})
	r.ev(0, model.Input{Ev: model.EvTurnStarted, Turn: 3})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 3})
	if e := fork(r, 1, 3); e.Origin.Kind != model.OriginFork {
		t.Fatalf("a fork at a turn its agent started by itself opens as %+v", e.Origin)
	}

	r.do(model.Input{Cmd: model.CDelete})
	r.do(model.Input{Cmd: model.CDelete, Thread: 1})
	if _, res := r.try(model.Input{Cmd: model.CFork, Thread: 2, Turn: 3}); res != model.RInvalid {
		t.Fatal("forked a turn no thread shows")
	}

	// A message steered into the turn brings it what it lacked.
	r = chat()
	r.ev(1, model.Input{Ev: model.EvTurnStarted, Turn: 3})
	r.ev(1, model.Input{Ev: model.EvTurnEnded, Turn: 3})
	b := r.do(model.Input{Cmd: model.CSend, Delivery: 3, Steer: true})
	r.ev(0, model.Input{Ev: model.EvAccepted, Effect: r.only(b, model.EPrompt).ID, Turn: 2})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 2})
	e := fork(r, 1, 2)
	if e.Origin.Kind != model.OriginFork {
		t.Fatalf("a fork whose source has every turn opens as %+v", e.Origin)
	}

	// The provider can't after all: a new session opens, and is handed the copied turns.
	b = r.ev(e.Part, model.Input{Ev: model.EvFailed, Effect: e.ID})
	e = r.only(b, model.EOpen)
	if e.Origin.Kind != model.OriginNew || r.s.Threads[1].Hold != model.HoldNone {
		t.Fatalf("after the provider refused the fork: open as %+v, hold %d", e.Origin, r.s.Threads[1].Hold)
	}
	if e = r.only(r.ev(e.Part, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt); e.Lo != 0 || e.Hi != 3 {
		t.Fatalf("the fork's first message hands over turns %d to %d, want all three", e.Lo, e.Hi)
	}
}

// Two of a chat's agents are cut at once, one in a turn and one with a message on its way in:
// each check answers for its own.
func TestTwoCuts(t *testing.T) {
	r := newRig(t, 1)
	caps := model.Caps{Resumable: true}
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(1, 1, caps)
	r.ev(1, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	r.ev(0, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(0, caps), model.EOpen).ID})
	r.ev(1, model.Input{Ev: model.EvTurnStarted, Turn: 2})
	r.step(model.Input{Kind: model.IRecovered})
	probe := r.only(r.started(1, caps), model.EProbe)
	if probe.Delivery != 0 {
		t.Fatalf("p1's check asks about d%d, which went to p0", probe.Delivery)
	}
	r.ev(1, model.Input{Ev: model.EvProbed, Effect: probe.ID, Probe: model.ProbeNotTaken, Finished: true})
	if st := r.s.Deliveries[2].State; st != model.DUncertain {
		t.Fatalf("p1's check settled p0's message: state %d", st)
	}
	probe = r.only(r.started(0, caps), model.EProbe)
	r.ev(0, model.Input{Ev: model.EvProbed, Effect: probe.ID, Probe: model.ProbeNotTaken})
	if d := r.s.Deliveries[2]; probe.Delivery != 2 || d.State != model.DHeld || d.Held != model.HeldNotArrived {
		t.Fatalf("checked d%d: %+v", probe.Delivery, d)
	}
}

// A process serves what its instance's scope says: one session, one folder's, or all of them.
func TestSlots(t *testing.T) {
	r := newRig(t, 0)
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeSession, Text: "a"})
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 2, Scope: model.ScopeInstanceFolder})
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 3, Scope: model.ScopeInstance})
	r.do(model.Input{Cmd: model.CInstanceAdd, Instance: 4, Scope: model.ScopeInstance})
	r.do(model.Input{Cmd: model.CProjectAdd, Project: 1})
	r.do(model.Input{Cmd: model.CProjectAdd, Project: 2})
	var slots []int
	for i, on := range []struct {
		inst    model.InstanceID
		project model.ProjectID
	}{{1, 1}, {1, 1}, {2, 1}, {2, 1}, {2, 2}, {3, 1}, {4, 1}, {4, 2}} {
		r.do(model.Input{Cmd: model.CCreate, Thread: model.ThreadID(i), Instance: on.inst, Project: on.project})
		slot := r.s.Parts[i].Slot
		pr := r.s.Procs[slot]
		if shared := on.inst >= 3; pr.Instance != on.inst || pr.Project != pick(shared, model.NoProject, on.project) {
			t.Errorf("t%d's process is of instance %d and project %d", i, pr.Instance, pr.Project)
		}
		slots = append(slots, slot)
	}
	if want := []int{2, 3, 4, 4, 5, 0, 1, 1}; !slices.Equal(slots, want) {
		t.Errorf("slots %v, want %v", slots, want)
	}
	if got := r.s.Instances[1].Settings; got != "a" {
		t.Errorf("instance 1's settings are %q", got)
	}
}

// Work waits at the tree's ceilings: agents' own turns and messages count, a person's don't.
func TestTreeCeilings(t *testing.T) {
	r := newRig(t, 2)
	r.s.MaxRunning, r.s.HopLimit = 1, 2
	r.run(0, 1, model.Caps{})
	call := func(key int, child model.ThreadID) model.Batch {
		return r.step(model.Input{Kind: model.IAgent, Part: 0, Slot: r.s.Parts[0].Slot, Gen: 1, Key: key, Thread: child})
	}
	call(1, 2) // while a person's turn runs
	first := r.only(r.started(2, model.Caps{}), model.EOpen)
	b := r.ev(2, model.Input{Ev: model.EvOpened, Effect: first.ID})
	prompt := r.only(b, model.EPrompt)
	call(2, 3)
	open := r.only(r.started(3, model.Caps{}), model.EOpen)
	if b = r.ev(3, model.Input{Ev: model.EvOpened, Effect: open.ID}); len(b.Effects) != 0 {
		t.Fatalf("a second brief went out beside one on its way in: %v", b.Effects)
	}
	if b = r.ev(2, model.Input{Ev: model.EvAccepted, Effect: prompt.ID, Turn: 2}); len(b.Effects) != 0 {
		t.Fatalf("a second brief went out beside a running one: %v", b.Effects)
	}
	r.run(1, model.DeliveryID(len(r.s.Deliveries)), model.Caps{}) // another tree has its own
	b = r.ev(2, model.Input{Ev: model.EvTurnEnded, Turn: 2})
	if !slices.ContainsFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EPrompt && e.Part == 3 }) {
		t.Fatalf("the second brief didn't follow the first: %v", b.Effects)
	}
}

// Only an agent's message on its way in counts toward the tree's ceiling: not a person's, nor
// one being checked after a cut.
func TestTreeCeilingWaitsForNone(t *testing.T) {
	r := newRig(t, 1)
	r.s.MaxRunning = 1
	r.run(0, 1, model.Caps{})
	for child := range model.ThreadID(3) {
		r.step(model.Input{Kind: model.IAgent, Part: 0, Slot: r.s.Parts[0].Slot, Gen: 1, Key: int(child), Thread: child + 1})
	}
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	r.only(r.do(model.Input{Cmd: model.CSend, Delivery: 9}), model.EPrompt)
	e := r.only(r.started(1, model.Caps{}), model.EOpen)
	r.only(r.ev(1, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)

	r.step(model.Input{Kind: model.IProcExited, Slot: r.s.Parts[1].Slot})
	r.only(r.started(1, model.Caps{}), model.EProbe)
	e = r.only(r.started(2, model.Caps{}), model.EOpen)
	r.only(r.ev(2, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)

	e = r.only(r.started(3, model.Caps{}), model.EOpen)
	r.ev(3, model.Input{Ev: model.EvOpened, Effect: e.ID})
	b := r.step(model.Input{Kind: model.IProcExited, Slot: r.s.Parts[2].Slot})
	if !slices.ContainsFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EPrompt && e.Part == 3 }) {
		t.Fatalf("a brief waits for one that was cut: %v", b.Effects)
	}
}

// A Stop applies to the turn of a message on its way in, whatever its person sends next.
func TestStopOnItsWay(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	e := r.only(r.started(0, model.Caps{}), model.EOpen)
	e = r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
	r.do(model.Input{Cmd: model.CStop})
	r.do(model.Input{Cmd: model.CSend, Delivery: 2})
	r.only(r.ev(0, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 1}), model.EInterrupt)
}

// A session whose release the provider refused is asked again at the next tick, not at once,
// and one that waits for an answer isn't released; an archived draft a client shows stays shut.
func TestReleases(t *testing.T) {
	archive := model.Input{Cmd: model.CUpdate, Fields: model.FieldArchive, Archive: true}
	r := newRig(t, 1)
	r.run(0, 1, model.Caps{})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	r.ev(0, model.Input{Ev: model.EvRequest, Request: 1})
	if b := r.do(archive); len(b.Effects) != 0 {
		t.Fatalf("released while its agent waits for an answer: %v", b.Effects)
	}
	e := r.only(r.do(model.Input{Cmd: model.CAnswer, Request: 1, Text: "yes"}), model.ERespond)
	r.ev(0, model.Input{Ev: model.EvRequestClosed, Request: 1})
	e = r.only(r.ev(0, model.Input{Ev: model.EvDone, Effect: e.ID}), model.ERelease)
	if b := r.ev(0, model.Input{Ev: model.EvFailed, Effect: e.ID}); len(b.Effects) != 0 {
		t.Fatalf("asked again at once: %v", b.Effects)
	}
	r.only(r.step(model.Input{Kind: model.ITick, At: 1}), model.ERelease)

	r = newRig(t, 0)
	r.do(model.Input{Cmd: model.CCreate, Project: model.NoProject})
	r.step(model.Input{Kind: model.IView, Open: true})
	r.ev(0, model.Input{Ev: model.EvOpened, Effect: r.only(r.started(0, model.Caps{}), model.EOpen).ID})
	e = r.only(r.do(archive), model.ERelease)
	r.ev(0, model.Input{Ev: model.EvDone, Effect: e.ID}) // its own process ends with it
	if b := r.step(model.Input{Kind: model.IProcExited, Slot: r.s.Parts[0].Slot}); len(b.Effects) != 0 {
		t.Fatalf("an archived draft opens again: %v", b.Effects)
	}
}

// Removing an agent cancels what waits for it but a child's answer, and leaves who is addressed.
func TestRemovePart(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.do(model.Input{Cmd: model.CPartAdd})
	r.do(model.Input{Cmd: model.CHandoff, Part: 1})
	r.do(model.Input{Cmd: model.CSend, Part: 2, Delivery: 1})
	r.do(model.Input{Cmd: model.CStop})
	r.do(model.Input{Cmd: model.CSend, Part: 1, Delivery: 2})
	r.do(model.Input{Cmd: model.CSend, Part: 2, Delivery: 3})
	r.do(model.Input{Cmd: model.CPartRemove, Part: 2})
	if th := r.s.Threads[0]; th.Address != 1 || !slices.Equal(th.Queue, []model.DeliveryID{2}) ||
		r.s.Deliveries[1].State != model.DCanceled || r.s.Deliveries[3].State != model.DCanceled {
		t.Fatalf("%+v, deliveries %+v", th, r.s.Deliveries)
	}

	// An answer its agent refused is still an answer.
	r = newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.do(model.Input{Cmd: model.CSpawn, Part: 0, Thread: 1})
	e := r.only(r.started(2, model.Caps{}), model.EOpen)
	e = r.only(r.ev(2, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
	r.ev(2, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 1})
	r.ev(2, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	e = r.only(r.started(0, model.Caps{}), model.EOpen)
	e = r.only(r.ev(0, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
	r.ev(0, model.Input{Ev: model.EvRejected, Effect: e.ID})
	r.do(model.Input{Cmd: model.CPartRemove, Part: 0})
	if d := r.s.Deliveries[e.Delivery]; d.State != model.DHeld || d.To != 1 {
		t.Fatalf("a held answer to the removed agent is %+v", d)
	}

	// One it took stays its own.
	r = newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(0, 1, model.Caps{Steer: true})
	e = r.only(r.end(r.brief(0, 1, 2, model.Caps{})), model.EPrompt)
	r.ev(0, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 1})
	r.end(0)
	r.do(model.Input{Cmd: model.CPartRemove, Part: 0})
	if to := r.s.Deliveries[e.Delivery].To; to != 0 {
		t.Fatalf("an answer p0 took went to p%d", to)
	}

	// Its session goes at once, and no longer names the thread.
	r = newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.run(0, 1, model.Caps{})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	r.only(r.do(model.Input{Cmd: model.CPartRemove, Part: 0}), model.ERelease)
	r.ev(0, model.Input{Ev: model.EvTitle, Text: "late"})
	if title := r.s.Threads[0].Title; title != "" {
		t.Fatalf("a removed agent named the thread %q", title)
	}

	// The agent whose session opens as the fork stays until it has.
	r = newRig(t, 1)
	r.run(0, 1, model.Caps{})
	r.ev(0, model.Input{Ev: model.EvTurnEnded, Turn: 1})
	r.do(model.Input{Cmd: model.CFork, Thread: 1, Turn: 1, Delivery: 2})
	r.do(model.Input{Cmd: model.CPartAdd, Thread: 1})
	if _, res := r.try(model.Input{Cmd: model.CPartRemove, Part: 1}); res != model.RInvalid {
		t.Fatal("removed the agent that is to open the fork")
	}
}

// A failed open says nothing to a thread whose agent was removed, nor takes a frozen import away.
func TestOpenFailedLate(t *testing.T) {
	r := newRig(t, 1)
	r.do(model.Input{Cmd: model.CPartAdd})
	r.do(model.Input{Cmd: model.CSend, Delivery: 1})
	e := r.only(r.started(0, model.Caps{}), model.EOpen)
	r.do(model.Input{Cmd: model.CCancel, Delivery: 1})
	r.do(model.Input{Cmd: model.CPartRemove, Part: 0})
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: e.ID})
	if h := r.s.Threads[0].Hold; h != model.HoldNone {
		t.Fatalf("a removed agent's failed open holds the thread: %d", h)
	}

	r = newRig(t, 0)
	r.do(model.Input{Cmd: model.CImport, Project: model.NoProject, Text: "k"})
	e = r.only(r.started(0, model.Caps{}), model.EOpen)
	r.s.step(model.Input{Kind: model.ITick}, false, []model.ThreadID{0})
	r.s.Procs[r.s.Parts[0].Slot].KillGen = 0 // as on a process it shares
	r.ev(0, model.Input{Ev: model.EvFailed, Effect: e.ID})
	if th := r.s.Threads[0]; th.Deleted || th.Hold != model.HoldFrozen {
		t.Fatalf("a frozen import's failed open left %+v", th)
	}
}

// A person's second rename follows the first, whose answer says nothing of it.
func TestRenameTwice(t *testing.T) {
	r := newRig(t, 1)
	r.run(0, 1, model.Caps{})
	rename := func(to string) model.Batch {
		return r.do(model.Input{Cmd: model.CUpdate, Fields: model.FieldTitle, Text: to})
	}
	e := r.only(rename("a"), model.ETitle)
	rename("b")
	if e = r.only(r.ev(0, model.Input{Ev: model.EvDone, Effect: e.ID}), model.ETitle); e.Text != "b" {
		t.Fatalf("sent the name %q", e.Text)
	}
}

// A shown draft opens the session it addresses, and no other.
func TestDraftOpensOne(t *testing.T) {
	r := newRig(t, 0)
	r.do(model.Input{Cmd: model.CCreate, Project: model.NoProject})
	r.do(model.Input{Cmd: model.CPartAdd})
	e := r.only(r.step(model.Input{Kind: model.IView, Open: true}), model.EStart)
	if e.Slot != r.s.Parts[0].Slot {
		t.Fatalf("started process %d", e.Slot)
	}
}

// A call that went too far waits for the person, until they cancel it. A call of a process
// that ended does nothing.
func TestHopLimit(t *testing.T) {
	r := newRig(t, 1)
	r.s.HopLimit = 1
	r.run(0, 1, model.Caps{})
	call := func(p model.ParticipantID, gen model.Gen, key int, child model.ThreadID) {
		r.step(model.Input{Kind: model.IAgent, Part: p, Slot: r.s.Parts[p].Slot, Gen: gen, Key: key, Thread: child})
	}
	call(0, 0, 1, 1)
	if len(r.s.Threads) != 1 {
		t.Fatal("a call of an older process made a thread")
	}
	call(0, 1, 1, 1)
	brief := r.s.Threads[1].Queue[0]
	e := r.only(r.started(1, model.Caps{}), model.EOpen)
	e = r.only(r.ev(1, model.Input{Ev: model.EvOpened, Effect: e.ID}), model.EPrompt)
	r.ev(1, model.Input{Ev: model.EvAccepted, Effect: e.ID, Turn: 2})
	call(1, 1, 2, 2)
	r.started(2, model.Caps{})
	far := r.s.Threads[2].Queue[0]
	if h := r.s.Threads[2].Hold; h != model.HoldHops {
		t.Fatalf("d%d, a hop past d%d: hold %d", far, brief, h)
	}
	r.do(model.Input{Cmd: model.CCancel, Delivery: far})
	if h := r.s.Threads[2].Hold; h != model.HoldNone {
		t.Fatalf("hold %d outlives what it was for", h)
	}

	// An answer that joins a running turn starts none.
	r = newRig(t, 1)
	r.s.HopLimit = 1
	steer := model.Caps{Steer: true}
	r.run(0, 1, steer)
	child := r.brief(0, 1, 2, steer)
	r.s.Threads[1].Hops = 1
	r.only(r.end(child), model.EPrompt)
}

func TestNew(t *testing.T) {
	s := New(2, 0, 1, true)
	for id, th := range s.Threads {
		if th.Address != model.ParticipantID(id) || th.By != model.NoPart || th.Parent != model.NoThread || s.Parts[id].Slot != 0 {
			t.Errorf("t%d: %+v on %+v", id, th, s.Parts[id])
		}
	}
	if s := New(2, 0, 1, false); s.Parts[0].Slot == s.Parts[1].Slot {
		t.Error("sessions share a process")
	}
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}

// Every field of a row is compared, or a change of it would never be saved or sent.
func TestSameCoversEveryField(t *testing.T) {
	text := map[string]bool{"Segs": true, "Len": true, "MetaRev": true, "Rev": true} // an item's, saved as it grows
	for _, same := range []any{sameProc, samePart, sameThread, sameClient, sameFields} {
		fn := reflect.ValueOf(same)
		typ := fn.Type().In(0).Elem()
		for i := range typ.NumField() {
			if typ == reflect.TypeFor[model.Item]() && text[typ.Field(i).Name] {
				continue
			}
			row := reflect.New(typ)
			setNonZero(row.Elem().Field(i))
			if fn.Call([]reflect.Value{reflect.New(typ), row})[0].Bool() {
				t.Errorf("a change of %v.%s goes unnoticed", typ, typ.Field(i).Name)
			}
		}
	}
}

// Every field of the state is encoded, or the checker would take two states that differ for one,
// and a journal would replay from another state than the daemon had.
func TestEncodeCoversEveryField(t *testing.T) {
	bytesOf := func(s *State) string {
		var e model.Enc
		s.Encode(&e)
		return string(e.B)
	}
	typ := reflect.TypeFor[State]()
	for f := range typ.Fields() {
		if !f.IsExported() {
			continue
		}
		var zero, one State
		v := reflect.ValueOf(&one).Elem().FieldByIndex(f.Index)
		row := f.Type
		if row.Kind() == reflect.Map {
			one.Items = map[model.ItemID]*model.Item{1: {}}
			row = row.Elem().Elem()
		} else {
			setNonZero(v)
		}
		if bytesOf(&zero) == bytesOf(&one) {
			t.Errorf("%s isn't encoded", f.Name)
		}
		if row.Kind() == reflect.Slice {
			row = row.Elem()
		}
		if row.Kind() != reflect.Struct {
			continue
		}
		for i := range row.NumField() {
			var a, b State
			for _, s := range []*State{&a, &b} {
				r := reflect.New(row)
				if s == &b {
					setNonZero(r.Elem().Field(i))
				}
				if f.Type.Kind() == reflect.Map {
					s.Items = map[model.ItemID]*model.Item{1: r.Interface().(*model.Item)}
				} else {
					rows := reflect.ValueOf(s).Elem().FieldByIndex(f.Index)
					rows.Set(reflect.Append(rows, r.Elem()))
				}
			}
			if bytesOf(&a) == bytesOf(&b) {
				t.Errorf("%v.%s isn't encoded", row, row.Field(i).Name)
			}
		}
	}
}

// Two copies of a state share the slices their rows hold, so a copy's must be full: appending to
// one with room would write into the other.
func TestCloneSharesNoRoom(t *testing.T) {
	var s State
	room := func(v reflect.Value) { v.Set(reflect.MakeSlice(v.Type(), 1, 4)) }
	v := reflect.ValueOf(&s).Elem()
	each := func(v reflect.Value, do func(name string, v reflect.Value)) {
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() && f.Type.Kind() == reflect.Slice {
				do(v.Type().Name()+"."+f.Name, v.Field(i))
			}
		}
	}
	rows := func(v reflect.Value, do func(name string, v reflect.Value)) {
		each(v, func(name string, v reflect.Value) {
			do(name, v)
			if v.Type().Elem().Kind() == reflect.Struct {
				each(v.Index(0), do)
			}
		})
	}
	rows(v, func(_ string, v reflect.Value) { room(v) })
	s.Items = map[model.ItemID]*model.Item{1: {Segs: make([]string, 1, 4)}}
	c := s.Clone()
	// Only ever replaced whole, never appended to.
	replaced := map[string]bool{"Thread.Queue": true, "Participant.Settings": true, "Participant.Pending": true, "Effect.Settings": true}
	full := func(name string, v reflect.Value) {
		if v.Cap() != v.Len() && !replaced[name] {
			t.Errorf("%s has room in a copy", name)
		}
	}
	rows(reflect.ValueOf(&c).Elem(), full)
	full("Item.Segs", reflect.ValueOf(c.Items[1].Segs))
}

// A command that skips one is refused and leaves nothing behind, so its client can send both.
func TestOutOfOrder(t *testing.T) {
	r := newRig(t, 1)
	in := model.Input{Kind: model.ICommand, Cmd: model.CStop, Seq: 2}
	b := r.s.Step(in)
	if b.Replies[0].Result != model.ROutOfOrder || len(b.Changes) != 0 || r.s.Clients[0].LastSeq != 0 {
		t.Fatalf("command 2 before 1: %+v", b)
	}
	in.Seq = 1
	r.s.Step(in)
	in.Seq = 2
	if b := r.s.Step(in); b.Replies[0].Result != model.ROK {
		t.Fatalf("command 2 after 1: %+v", b)
	}
}

func setNonZero(v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint8:
		v.SetUint(1)
	case reflect.String:
		v.SetString("x")
	case reflect.Struct:
		setNonZero(v.Field(0))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	default:
		panic("unhandled kind " + v.Kind().String())
	}
}
