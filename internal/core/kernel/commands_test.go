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
	ev := func(in model.Input) model.Batch {
		in.Kind, in.Slot, in.Gen = model.IEvent, 0, 1
		return s.Step(in)
	}
	if do(t, &s, model.Input{Cmd: model.CSend, Part: 0, Delivery: 1}) != model.ROK {
		t.Fatal("send")
	}
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1, Caps: model.Caps{StopTask: true}})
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
	set := func(kv ...string) []model.Setting {
		var out []model.Setting
		for i := 0; i < len(kv); i += 2 {
			out = append(out, model.Setting{ID: kv[i], Value: kv[i+1]})
		}
		return out
	}
	if do(t, &s, model.Input{Cmd: model.CConfig, Part: 0, Settings: set("model", "opus")}) != model.ROK ||
		do(t, &s, model.Input{Cmd: model.CSend, Part: 0, Delivery: 1}) != model.ROK {
		t.Fatal("commands")
	}
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: 0, Gen: 1})
	if e := b.Effects[0]; e.Kind != model.EOpen || !slices.Equal(e.Settings, set("model", "opus")) {
		t.Fatalf("open %+v", e)
	}
	ev(model.Input{Ev: model.EvOpened, Effect: b.Effects[0].ID, Settings: set("mode", "default", "model", "opus")})
	if pt := s.Parts[0]; !slices.Equal(pt.Settings, set("mode", "default", "model", "opus")) || len(pt.Pending) != 0 {
		t.Fatalf("after open: %+v", pt)
	}
	// The agent leaves plan mode by itself while the person's model change is on its way: both
	// stay, each on its own setting.
	in := model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CConfig, Part: 0, Settings: set("model", "sonnet")}
	b = s.Step(in)
	i := slices.IndexFunc(b.Effects, func(e model.Effect) bool { return e.Kind == model.EConfigure })
	if i < 0 || !slices.Equal(b.Effects[i].Settings, set("model", "sonnet")) {
		t.Fatalf("configure effects %v", b.Effects)
	}
	ev(model.Input{Ev: model.EvConfig, Settings: set("mode", "plan")})
	ev(model.Input{Ev: model.EvDone, Effect: b.Effects[i].ID, Settings: set("model", "sonnet")})
	if pt := s.Parts[0]; !slices.Equal(pt.Settings, set("mode", "plan", "model", "sonnet")) || len(pt.Pending) != 0 {
		t.Fatalf("after both changes: %+v", pt)
	}
	// The person and the agent change the same setting: the person's reaches the agent last.
	in.Seq, in.Settings = s.Clients[0].LastSeq+1, set("mode", "auto")
	b = s.Step(in)
	ev(model.Input{Ev: model.EvConfig, Settings: set("mode", "default")})
	if pt := s.Parts[0]; !slices.Equal(pt.Pending, set("mode", "auto")) {
		t.Fatalf("the agent's change replaced the person's pending one: %+v", pt)
	}
	// A refused change leaves what the session reports.
	in.Seq, in.Settings = s.Clients[0].LastSeq+1, set("model", "bogus")
	ev(model.Input{Ev: model.EvDone, Effect: first(b, model.EConfigure).ID, Settings: set("mode", "auto")})
	b = s.Step(in)
	ev(model.Input{Ev: model.EvFailed, Effect: first(b, model.EConfigure).ID, Settings: set("model", "sonnet")})
	if pt := s.Parts[0]; !slices.Equal(pt.Settings, set("mode", "auto", "model", "sonnet")) || len(pt.Pending) != 0 {
		t.Fatalf("after a refused change: %+v", pt)
	}
}

// A fork or import is its new thread's first open: one that works clears the origin, one that
// fails deletes the thread, as in Codex and Claude.
func TestForkAndImport(t *testing.T) {
	s := New(1, 4, 1, true)
	running(&s, model.Caps{Fork: true})
	if do(t, &s, model.Input{Cmd: model.CFork, Thread: 1, Turn: 1, Delivery: 2}) != model.RInvalid {
		t.Fatal("forked from a turn still running")
	}
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	step := func(in model.Input) model.Batch {
		t.Helper()
		b := s.Step(in)
		if err := s.Asserts(b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	fork := func(th model.ThreadID, inst model.InstanceID, d model.DeliveryID) model.Batch {
		t.Helper()
		b := step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CFork, Thread: th, Turn: 1,
			Instance: inst, Delivery: d, Settings: []model.Setting{{ID: "model", Value: "m"}}})
		if r := b.Replies[0].Result; r != model.ROK || !slices.Equal(s.Threads[th].Log, []model.TurnID{1}) {
			t.Fatalf("fork into t%d: %v, log %v", th, r, s.Threads[th].Log)
		}
		return b
	}
	ev := func(e model.Effect, kind model.EvKind) model.Batch {
		t.Helper()
		return step(model.Input{Kind: model.IEvent, Ev: kind, Effect: e.ID, Slot: e.Slot, Gen: e.Gen, Part: e.Part})
	}

	// The provider forks natively: the session has the copied turn, so the first message
	// hands over nothing.
	e := first(fork(1, 0, 2), model.EOpen)
	if e.Origin.Kind != model.OriginFork || e.Origin.From != 0 || e.Origin.At != 1 || len(e.Settings) != 1 {
		t.Fatalf("native fork's open: %+v", e)
	}
	if p := first(ev(e, model.EvOpened), model.EPrompt); p.Lo != 1 || p.Hi != 1 || s.Threads[1].Origin.Via != model.ViaNative {
		t.Fatalf("after the native fork: prompt %d..%d, via %d", p.Lo, p.Hi, s.Threads[1].Origin.Via)
	}

	// The provider can't fork it: a new session opens, and the first message carries the turn.
	e = first(fork(2, 0, 3), model.EOpen)
	e = first(ev(e, model.EvFailed), model.EOpen)
	if e.Origin.Kind != model.OriginNew || s.Threads[2].Hold != model.HoldNone || s.Threads[2].Origin.Via != model.ViaHistory {
		t.Fatalf("after the native fork failed: open %+v, hold %d", e.Origin, s.Threads[2].Hold)
	}
	if p := first(ev(e, model.EvOpened), model.EPrompt); p.Lo != 0 || p.Hi != 1 {
		t.Fatalf("handoff after a failed fork: %d..%d", p.Lo, p.Hi)
	}

	// Another provider is never asked to fork: its session opens new at once.
	if do(t, &s, model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance, Provider: "other"}) != model.ROK {
		t.Fatal("instance")
	}
	b := fork(3, 1, 4)
	b = step(model.Input{Kind: model.IProcStarted, Slot: first(b, model.EStart).Slot, Gen: 1, Caps: model.Caps{Fork: true}})
	if e := first(b, model.EOpen); e.Origin.Kind != model.OriginNew || s.Threads[3].Origin.Via != model.ViaHistory {
		t.Fatalf("fork to another provider: open %+v", e.Origin)
	}

	// An import that fails leaves nothing; one that opens is done.
	for _, th := range []model.ThreadID{4, 5} {
		if do(t, &s, model.Input{Cmd: model.CImport, Thread: th, Text: "native"}) != model.ROK {
			t.Fatal("import")
		}
	}
	var opens []model.Effect
	for _, e := range s.Inflight {
		if e.Kind == model.EOpen && e.Origin.Kind == model.OriginImport {
			opens = append(opens, e)
		}
	}
	if len(opens) != 2 {
		t.Fatalf("imports' opens: %v", opens)
	}
	ev(opens[0], model.EvFailed)
	ev(opens[1], model.EvOpened)
	if th := s.Threads[4]; !th.Deleted || th.Hold != model.HoldOpenFailed {
		t.Fatalf("after the import failed: deleted %v, hold %d", th.Deleted, th.Hold)
	}
	if th := s.Threads[5]; th.Deleted || th.Origin.Via != model.ViaNative || s.Parts[th.Address].Session != model.SLive {
		t.Fatalf("after the import opened: %+v", th)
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
