package kernel

import (
	"errors"
	"reflect"
	"slices"
	"strings"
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

// TestSameCoversEveryField checks that the reflection-free row comparators in undo.go inspect
// every field of their structs (using len on append-only slices).
func TestSameCoversEveryField(t *testing.T) {
	check := func(name string, fn any) {
		t.Helper()
		fv := reflect.ValueOf(fn)
		typ := fv.Type().In(0).Elem()
		zero := reflect.New(typ)
		for i := range typ.NumField() {
			v := reflect.New(typ)
			setFieldNonZero(v.Elem().Field(i))
			if fv.Call([]reflect.Value{zero, v})[0].Bool() {
				t.Errorf("%s ignores %s.%s", name, typ.Name(), typ.Field(i).Name)
			}
		}
	}
	check("sameProc", sameProc)
	check("samePart", samePart)
	check("sameThread", sameThread)
	check("sameClient", sameClient)
}

func setFieldNonZero(v reflect.Value) {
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
		setFieldNonZero(v.Field(0))
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		setFieldNonZero(s.Index(0))
		v.Set(s)
	default:
		panic("unhandled kind " + v.Kind().String())
	}
}

// TestOriginSurvivesHandoff verifies that handing off a thread before its fork or import
// opens does not lose Origin or trip threadOK, and removing the origin participant is refused.
func TestOriginSurvivesHandoff(t *testing.T) {
	s := New(1, 3, 1, false)
	running(&s, model.Caps{Fork: true})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	if r := do(t, &s, model.Input{Cmd: model.CFork, Thread: 1, Turn: 1, Delivery: 2}); r != model.ROK {
		t.Fatalf("fork: %v", r)
	}
	p1 := s.Threads[1].Parts[0]
	if r := do(t, &s, model.Input{Cmd: model.CPartAdd, Thread: 1, Instance: 0}); r != model.ROK {
		t.Fatalf("part add: %v", r)
	}
	p2 := s.Threads[1].Parts[1]
	if r := do(t, &s, model.Input{Cmd: model.CPartRemove, Part: p1}); r != model.RInvalid {
		t.Fatalf("removed origin participant while fork pending: %v", r)
	}
	if r := do(t, &s, model.Input{Cmd: model.CHandoff, Thread: 1, Part: p2}); r != model.ROK {
		t.Fatalf("handoff to p2: %v", r)
	}
	slot := s.Parts[p1].Slot
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: slot, Gen: s.Procs[slot].Gen, Caps: model.Caps{Fork: true}})
	e := first(b, model.EOpen)
	if e.Part != p1 || e.Origin.Kind != model.OriginFork {
		t.Fatalf("open after handoff: %+v, want native fork on p%d", e, p1)
	}
	s.Step(model.Input{Kind: model.IEvent, Slot: slot, Gen: e.Gen, Part: p1, Ev: model.EvOpened, Effect: e.ID})
	if r := do(t, &s, model.Input{Cmd: model.CHandoff, Thread: 1, Part: p1}); r != model.ROK {
		t.Fatalf("handoff back to p1: %v", r)
	}
	if err := s.Invariants(); err != nil {
		t.Fatal(err)
	}
}

// TestSparseGrowEmitsNoGhostChanges checks that sparse IDs do not emit OpPut changes for
// non-existent gap slots.
func TestSparseGrowEmitsNoGhostChanges(t *testing.T) {
	s := New(1, 0, 1, false)
	step := func(in model.Input) model.Batch {
		t.Helper()
		in.Kind, in.Seq = model.ICommand, s.Clients[0].LastSeq+1
		b := s.Step(in)
		if err := s.Asserts(b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := step(model.Input{Cmd: model.CProjectAdd, Project: 4, Text: "p", Path: "/p"})
	for _, c := range b.Changes {
		if c.Row == model.RowProject && c.Key != 4 {
			t.Fatalf("ghost project change: %v", b.Changes)
		}
	}
	b = step(model.Input{Cmd: model.CInstanceAdd, Instance: 3, Scope: model.ScopeSession})
	for _, c := range b.Changes {
		if c.Row == model.RowInstance && c.Key != 3 {
			t.Fatalf("ghost instance change: %v", b.Changes)
		}
	}
	b = step(model.Input{Cmd: model.CCreate, Thread: 5, Instance: 3, Project: 4, Delivery: 7})
	for _, c := range b.Changes {
		if c.Row == model.RowThread && c.Key != 5 {
			t.Fatalf("ghost thread change: %v", b.Changes)
		}
		if c.Row == model.RowDelivery && c.Key != 7 {
			t.Fatalf("ghost delivery change: %v", b.Changes)
		}
	}
	slot := s.Parts[s.Threads[5].Address].Slot
	b = s.Step(model.Input{Kind: model.IProcStarted, Slot: slot, Gen: 1})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: slot, Gen: 1, Part: s.Threads[5].Address, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
	s.Step(model.Input{Kind: model.IEvent, Slot: slot, Gen: 1, Part: s.Threads[5].Address, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: 7, Turn: 1})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: slot, Gen: 1, Part: s.Threads[5].Address, Ev: model.EvRequest, Request: 6, Turn: 1})
	for _, c := range b.Changes {
		if c.Row == model.RowRequest && c.Key != 6 {
			t.Fatalf("ghost request change: %v", b.Changes)
		}
	}
}

// TestFrozenDeleteReplyRequestAndRebuild covers all four frozen-thread lifecycles:
// deleting a frozen thread, notifying a parent when a child freezes, cancelling open requests
// on a shared process, and rebuilding while a frozen shared-process turn is still ending.
func TestFrozenDeleteReplyRequestAndRebuild(t *testing.T) {
	// Shared process: freeze with a running turn + open request cancels the request, and
	// CRebuild marks Stale instead of releasing under the running turn.
	s := New(1, 2, 1, true)
	running(&s, model.Caps{Resumable: true})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvRequest, Request: 1, Turn: 1})
	fb, err := s.Contained(
		model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CSend, Part: 0, Delivery: 2},
		func(*State, model.Batch) error { return errors.New("seeded") },
	)
	if err == nil || !has(fb, model.EInterrupt) || !has(fb, model.ERespond) {
		t.Fatalf("freeze on shared proc: err=%v effects=%v, want EInterrupt and ERespond", err, fb.Effects)
	}
	if s.Requests[1].Answer != model.Cancelled || s.Requests[1].State != model.ReqAnswering {
		t.Fatalf("open request not cancelled on freeze: %+v", s.Requests[1])
	}
	// Retry of the failed command replays RFrozen.
	retry := s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq, Cmd: model.CSend, Part: 0, Delivery: 2})
	if len(retry.Replies) != 1 || retry.Replies[0].Result != model.RFrozen || !retry.Replies[0].Replay {
		t.Fatalf("retry of frozen command: %+v", retry.Replies)
	}
	// Frozen event closes the cancelled request.
	respID := first(fb, model.ERespond).ID
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvDone, Effect: respID})
	if s.Requests[1].State != model.ReqClosed || len(s.Asking) != 0 {
		t.Fatalf("frozenEvent did not close request: %+v asking=%v", s.Requests[1], s.Asking)
	}
	// CRebuild while turn 1 is still running marks Stale instead of releasing mid-turn.
	b := s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CRebuild, Thread: 0})
	if b.Replies[0].Result != model.ROK || has(b, model.ERelease) || !s.Parts[0].Stale {
		t.Fatalf("rebuild mid-turn: replies=%v effects=%v stale=%v", b.Replies, b.Effects, s.Parts[0].Stale)
	}
	// Once turn 1 ends and the interrupt finishes, the reconciler releases the stale session.
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvDone, Effect: first(fb, model.EInterrupt).ID})
	if !has(b, model.ERelease) {
		t.Fatalf("stale session not released after turn ended: %v", b.Effects)
	}
	if err := s.Invariants(); err != nil {
		t.Fatal(err)
	}

	// Frozen thread can be deleted directly, and a frozen child notifies its parent.
	s2 := New(1, 2, 1, true)
	running(&s2, model.Caps{Resumable: true})
	if r := do(t, &s2, model.Input{Cmd: model.CSpawn, Part: 0, Thread: 1, Instance: 0}); r != model.ROK {
		t.Fatalf("spawn: %v", r)
	}
	if !s2.Threads[1].Owes {
		t.Fatal("child should owe reply")
	}
	_, err = s2.Contained(
		model.Input{Kind: model.ICommand, Seq: s2.Clients[0].LastSeq + 1, Cmd: model.CUpdate, Thread: 1, Fields: model.FieldPin, Pin: true},
		func(*State, model.Batch) error { return errors.New("seeded child freeze") },
	)
	if err == nil || s2.Threads[1].Hold != model.HoldFrozen {
		t.Fatalf("child not frozen: err=%v hold=%v", err, s2.Threads[1].Hold)
	}
	if s2.Threads[1].Owes {
		t.Fatal("frozen child still owes reply: parent was not notified")
	}
	if !slices.ContainsFunc(s2.Threads[0].Queue, func(d model.DeliveryID) bool {
		return s2.Deliveries[d].Kind == model.DReply && s2.Deliveries[d].From == 1
	}) {
		t.Fatalf("parent queue %v missing reply from frozen child", s2.Threads[0].Queue)
	}
	if r := do(t, &s2, model.Input{Cmd: model.CDelete, Thread: 1}); r != model.ROK || !s2.Threads[1].Deleted {
		t.Fatalf("delete frozen thread: result=%v deleted=%v", r, s2.Threads[1].Deleted)
	}
	if err := s2.Invariants(); err != nil {
		t.Fatal(err)
	}
}

// TestPartRemoveAndReleaseGuards verifies CPartRemove during CutTurn, CPartRelease while
// draining, and CProjectRemove with and without Force when threads reference the project.
func TestPartRemoveAndReleaseGuards(t *testing.T) {
	s := New(1, 2, 1, true)
	if r := do(t, &s, model.Input{Cmd: model.CProjectAdd, Project: 0, Text: "p", Path: "/p"}); r != model.ROK {
		t.Fatal(r)
	}
	if r := do(t, &s, model.Input{Cmd: model.CCreate, Thread: 1, Instance: 0, Project: 0}); r != model.ROK {
		t.Fatal(r)
	}
	if r := do(t, &s, model.Input{Cmd: model.CProjectRemove, Project: 0}); r != model.RInvalid {
		t.Fatalf("removed project referenced by live thread without Force: %v", r)
	}
	if r := do(t, &s, model.Input{Cmd: model.CProjectRemove, Project: 0, Force: true}); r != model.ROK {
		t.Fatalf("forced project remove failed: %v", r)
	}
	if s.Projects[0].Exists || !s.Threads[1].Deleted {
		t.Fatalf("forced project remove left project=%v threadDeleted=%v", s.Projects[0].Exists, s.Threads[1].Deleted)
	}
	if err := s.Invariants(); err != nil {
		t.Fatal(err)
	}

	// CPartRelease while shared process is draining (Force stop) is refused.
	s1 := New(1, 2, 1, true)
	running(&s1, model.Caps{Resumable: true})
	// End turn 1 so p0 is idle, then Force stop thread 0 so slot 0 is draining.
	s1.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	do(t, &s1, model.Input{Cmd: model.CStop, Thread: 0, Force: true})
	if r := do(t, &s1, model.Input{Cmd: model.CPartRelease, Part: 0}); r != model.RInvalid {
		t.Fatalf("CPartRelease succeeded while process draining: %v", r)
	}

	// CPartRemove while CutTurn is pending is refused.
	s2 := New(1, 2, 1, false)
	running(&s2, model.Caps{Resumable: true})
	do(t, &s2, model.Input{Cmd: model.CPartAdd, Thread: 0, Instance: 0})
	s2.Step(model.Input{Kind: model.IProcExited, Slot: 0, Gen: 1})
	if s2.Parts[0].Cut != model.CutTurn {
		t.Fatalf("setup: cut=%v", s2.Parts[0].Cut)
	}
	if r := do(t, &s2, model.Input{Cmd: model.CPartRemove, Part: 0}); r != model.RInvalid {
		t.Fatalf("CPartRemove succeeded during CutTurn: %v", r)
	}
}

// TestOutOfRangeCommandsReturnInvalid checks that invalid/unknown IDs return RInvalid
// cleanly instead of panicking.
func TestOutOfRangeCommandsReturnInvalid(t *testing.T) {
	s := New(1, 1, 1, false)
	cases := []model.Input{
		{Cmd: model.CSend, Thread: 99, Part: model.NoPart, Delivery: 1},
		{Cmd: model.CSend, Thread: 0, Part: 99, Delivery: 1},
		{Cmd: model.CSendNow, Delivery: 99},
		{Cmd: model.CCancel, Delivery: 0},
		{Cmd: model.CMove, Delivery: -1},
		{Cmd: model.CPartRemove, Part: 99},
		{Cmd: model.CPartRelease, Part: -1},
		{Cmd: model.CConfig, Part: 99},
		{Cmd: model.CSpawn, Part: 99, Thread: 2},
		{Cmd: model.CAnswer, Request: 99, Text: "yes"},
		{Cmd: model.CItemStop, Item: 99},
		{Cmd: model.CStop, Thread: 99},
		{Cmd: model.CUpdate, Thread: -1, Fields: model.FieldPin, Pin: true},
		{Cmd: model.CDelete, Thread: 99},
		{Cmd: model.CHandoff, Thread: 0, Part: 99},
		{Cmd: model.CProjectUpdate, Project: 99},
		{Cmd: model.CProjectRemove, Project: -1},
		{Cmd: model.CInstanceUpdate, Instance: 99},
		{Cmd: model.CInstanceRemove, Instance: -1},
		{Cmd: model.CCreate, Thread: -1, Instance: 0},
	}
	for _, in := range cases {
		if r := do(t, &s, in); r != model.RInvalid {
			t.Errorf("cmd %+v: got %v, want RInvalid", in, r)
		}
	}
}

// TestScopeInstanceFolderAndInstanceUpdate checks ACP's per-(instance, folder) process scope
// and verifies updating an instance's launch settings does not disturb running sessions.
func TestScopeInstanceFolderAndInstanceUpdate(t *testing.T) {
	s := New(0, 4, 1, false)
	do(t, &s, model.Input{Cmd: model.CProjectAdd, Project: 0, Text: "a", Path: "/a"})
	do(t, &s, model.Input{Cmd: model.CProjectAdd, Project: 1, Text: "b", Path: "/b"})
	do(t, &s, model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstanceFolder, Provider: "acp"})
	do(t, &s, model.Input{Cmd: model.CCreate, Thread: 0, Instance: 1, Project: 0, Delivery: 1})
	do(t, &s, model.Input{Cmd: model.CCreate, Thread: 1, Instance: 1, Project: 0, Delivery: 2})
	do(t, &s, model.Input{Cmd: model.CCreate, Thread: 2, Instance: 1, Project: 1, Delivery: 3})
	s0, s1, s2 := s.Parts[0].Slot, s.Parts[1].Slot, s.Parts[2].Slot
	if s0 != s1 || s0 == s2 {
		t.Fatalf("folder slots: t0=%d t1=%d t2=%d, want t0==t1 && t0!=t2", s0, s1, s2)
	}
	if pr := s.Procs[s0]; pr.Instance != 1 || pr.Project != 0 {
		t.Fatalf("proc %d identity: %+v", s0, pr)
	}
	if pr := s.Procs[s2]; pr.Instance != 1 || pr.Project != 1 {
		t.Fatalf("proc %d identity: %+v", s2, pr)
	}

	// Open session on t0 and finish turn 1; updating instance 1 records the new settings
	// for future process starts without releasing or restarting the running session.
	b := s.Step(model.Input{Kind: model.IProcStarted, Slot: s0, Gen: 1, Caps: model.Caps{Resumable: true}})
	var open0 model.Effect
	for _, e := range b.Effects {
		if e.Kind == model.EOpen && e.Part == 0 {
			open0 = e
		}
	}
	b = s.Step(model.Input{Kind: model.IEvent, Slot: s0, Gen: 1, Part: 0, Ev: model.EvOpened, Effect: open0.ID})
	s.Step(model.Input{Kind: model.IEvent, Slot: s0, Gen: 1, Part: 0, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: 1, Turn: 1})
	s.Step(model.Input{Kind: model.IEvent, Slot: s0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	b = s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CInstanceUpdate, Instance: 1, Text: "v2"})
	if s.Instances[1].Settings != "v2" {
		t.Fatalf("instance settings = %q, want v2", s.Instances[1].Settings)
	}
	if has(b, model.ERelease) || has(b, model.EStop) {
		t.Fatalf("instance update disturbed running session: %v", b.Effects)
	}
	if s.Parts[0].Session != model.SLive || s.Procs[s0].State != model.PUp {
		t.Fatalf("running session/proc changed: session=%v proc=%v", s.Parts[0].Session, s.Procs[s0].State)
	}
	if err := s.Invariants(); err != nil {
		t.Fatal(err)
	}
}

// TestClientResultWindow verifies exact replay within 256 commands and RAlreadyApplied beyond.
func TestClientResultWindow(t *testing.T) {
	s := New(1, 0, 0, false) // auto-grows client 2
	var seq1Rev model.Rev
	for seq := 1; seq <= model.ClientResultWindow+5; seq++ {
		in := model.Input{Kind: model.ICommand, Client: 2, Seq: seq, Cmd: model.CUpdate, Thread: 0, Fields: model.FieldPin, Pin: seq%2 == 0}
		if seq == 2 {
			in = model.Input{Kind: model.ICommand, Client: 2, Seq: seq, Cmd: model.CStop, Thread: 99} // RInvalid
		}
		b := s.Step(in)
		if seq == 1 {
			seq1Rev = b.Rev
		}
		if b.Replies[0].Replay || b.Replies[0].Rev != b.Rev {
			t.Fatalf("seq %d: reply %+v, batch rev %d", seq, b.Replies[0], b.Rev)
		}
	}
	// Seq 1 fell off the 256-result window.
	old := s.Step(model.Input{Kind: model.ICommand, Client: 2, Seq: 1, Cmd: model.CUpdate, Thread: 0})
	if r := old.Replies[0]; r.Result != model.RAlreadyApplied || !r.Replay || seq1Rev == 0 {
		t.Fatalf("pruned retry: %+v", r)
	}
	// Recent invalid command replays exact RInvalid with its original Rev.
	recentSeq := model.ClientResultWindow + 6
	b := s.Step(model.Input{Kind: model.ICommand, Client: 2, Seq: recentSeq, Cmd: model.CStop, Thread: 99})
	retry := s.Step(model.Input{Kind: model.ICommand, Client: 2, Seq: recentSeq, Cmd: model.CStop, Thread: 99})
	if r := retry.Replies[0]; r.Result != model.RInvalid || !r.Replay || r.Rev != b.Rev {
		t.Fatalf("recent invalid retry: %+v, want RInvalid rev %d", r, b.Rev)
	}
}

// TestWallClockAndWake checks real millisecond timestamps across restarts and Batch.Wake.
func TestWallClockAndWake(t *testing.T) {
	s := New(1, 1, 1, false)
	s.IdleAfter = 3_600_000        // 1 hour
	s.ContinueWithin = 86_400_000  // 24 hours
	t0 := int64(1_700_000_000_000)
	s.Step(model.Input{Kind: model.ICommand, At: t0, Seq: 1, Cmd: model.CSend, Part: 0, Delivery: 1})
	b := s.Step(model.Input{Kind: model.IProcStarted, At: t0 + 10, Slot: 0, Gen: 1, Caps: model.Caps{Resumable: true}})
	b = s.Step(model.Input{Kind: model.IEvent, At: t0 + 20, Slot: 0, Gen: 1, Part: 0, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
	b = s.Step(model.Input{Kind: model.IEvent, At: t0 + 30, Slot: 0, Gen: 1, Part: 0, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: 1, Turn: 1})
	if b.Wake != 0 {
		t.Fatalf("wake while turn running: %d, want 0", b.Wake)
	}
	// Daemon crashes and restarts 25 hours later: cut turn is older than 24 h, so hold instead of auto-continuing.
	t25h := t0 + 25*3_600_000
	b = s.Step(model.Input{Kind: model.IRecovered, At: t25h})
	b = s.Step(model.Input{Kind: model.IProcStarted, At: t25h + 10, Slot: 0, Gen: 2, Caps: model.Caps{Resumable: true}})
	b = s.Step(model.Input{Kind: model.IEvent, At: t25h + 20, Slot: 0, Gen: 2, Part: 0, Ev: model.EvProbed, Effect: first(b, model.EProbe).ID, Finished: false})
	if s.Threads[0].Hold != model.HoldCut || len(s.Threads[0].Queue) != 0 {
		t.Fatalf("stale cut after 25h restart: hold=%v queue=%v", s.Threads[0].Hold, s.Threads[0].Queue)
	}

	// Idle Wake: finishing a turn on an unshown thread sets Batch.Wake = LastActive + IdleAfter.
	s2 := New(1, 1, 1, false)
	s2.IdleAfter = 3_600_000
	s2.Step(model.Input{Kind: model.ICommand, At: t0, Seq: 1, Cmd: model.CSend, Part: 0, Delivery: 1})
	b = s2.Step(model.Input{Kind: model.IProcStarted, At: t0 + 10, Slot: 0, Gen: 1, Caps: model.Caps{Resumable: true}})
	b = s2.Step(model.Input{Kind: model.IEvent, At: t0 + 20, Slot: 0, Gen: 1, Part: 0, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
	s2.Step(model.Input{Kind: model.IEvent, At: t0 + 30, Slot: 0, Gen: 1, Part: 0, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: 1, Turn: 1})
	b = s2.Step(model.Input{Kind: model.IEvent, At: t0 + 100, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	if b.Wake != t0+100+s2.IdleAfter {
		t.Fatalf("wake=%d, want %d", b.Wake, t0+100+s2.IdleAfter)
	}
	b = s2.Step(model.Input{Kind: model.ITick, At: b.Wake})
	if !has(b, model.ERelease) {
		t.Fatalf("tick at Wake did not release idle session: %v", b.Effects)
	}
}

// TestEndTurnFreesItemSegs checks that Change.Text carries the delta and ending the turn
// releases streamed text from kernel memory while preserving Item.Len.
func TestEndTurnFreesItemSegs(t *testing.T) {
	s := New(1, 1, 1, false)
	running(&s, model.Caps{})
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvItem, Item: 1, Turn: 1})
	big := strings.Repeat("a", 4096)
	b := s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvAppend, Item: 1, Text: big})
	if len(b.Changes) != 1 || b.Changes[0].Op != model.OpAppend || b.Changes[0].Text != big {
		t.Fatalf("append change: %+v", b.Changes)
	}
	s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
	if len(s.Items[1].Segs) != 0 || s.Items[1].Len != len(big) {
		t.Fatalf("after turn end: segs=%d len=%d", len(s.Items[1].Segs), s.Items[1].Len)
	}
	if err := s.Invariants(); err != nil {
		t.Fatal(err)
	}
}

// TestIndependentReviewRegressions pins all 7 bugs caught by the fresh-eyes review.
func TestIndependentReviewRegressions(t *testing.T) {
	// 1. EvRejected on deleted or stopped thread cancels/holds instead of leaking or overtaking.
	{
		s := New(1, 3, 1, false)
		running(&s, model.Caps{Steer: true, Resumable: true})
		b := s.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CSend, Part: 0, Delivery: 2, Steer: true})
		steerEff := first(b, model.EPrompt).ID
		b = s.Step(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CDelete, Thread: 0})
		intEff := first(b, model.EInterrupt).ID
		s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
		s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvDone, Effect: intEff})
		b = s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvRejected, Effect: steerEff})
		if s.Deliveries[2].State != model.DCanceled || !has(b, model.ERelease) {
			t.Fatalf("EvRejected on deleted thread: d2=%v effects=%v", s.Deliveries[2].State, b.Effects)
		}

		s2 := New(1, 3, 1, false)
		running(&s2, model.Caps{Steer: true, Resumable: true})
		b = s2.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CSend, Part: 0, Delivery: 2, Steer: true})
		steerEff = first(b, model.EPrompt).ID
		s2.Step(model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CStop, Thread: 0})
		s2.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
		s2.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvRejected, Effect: steerEff})
		if d := s2.Deliveries[2]; d.State != model.DHeld || d.Held != model.HeldStopped || len(s2.Threads[0].Queue) != 0 {
			t.Fatalf("EvRejected on stopped thread: d2=%+v queue=%v", d, s2.Threads[0].Queue)
		}
	}

	// 2. freeze on shared process preserves in-flight ERespond and closes on EvFailed so CDelete releases.
	{
		s := New(1, 2, 1, true)
		running(&s, model.Caps{Resumable: true})
		s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvRequest, Request: 1, Turn: 1})
		b := s.Step(model.Input{Kind: model.ICommand, Seq: 2, Cmd: model.CAnswer, Request: 1, Text: "yes"})
		respID := first(b, model.ERespond).ID
		fb, err := s.Contained(
			model.Input{Kind: model.ICommand, Seq: 3, Cmd: model.CSend, Part: 0, Delivery: 2},
			func(*State, model.Batch) error { return errors.New("seeded") },
		)
		if err == nil || !s.inFlight(model.ERespond, 0) {
			t.Fatalf("freeze dropped in-flight ERespond on shared proc: err=%v inflight=%v", err, s.Inflight)
		}
		// EvFailed still closes request 1 so CDelete can release the session once the interrupt finishes.
		s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvFailed, Effect: respID})
		s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
		s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvDone, Effect: first(fb, model.EInterrupt).ID})
		b = s.Step(model.Input{Kind: model.ICommand, Seq: 4, Cmd: model.CDelete, Thread: 0})
		if len(s.Asking) != 0 || !has(b, model.ERelease) {
			t.Fatalf("delete after frozen ReqAnswering EvFailed: asking=%v effects=%v", s.Asking, b.Effects)
		}
	}

	// 3. Shown Draft dying in PStarting holds OpenFailed (no restart loop); unsent OriginFork unaffected.
	{
		s := New(1, 1, 1, false)
		do(t, &s, model.Input{Cmd: model.CCreate, Thread: 1, Instance: 0})
		b := s.Step(model.Input{Kind: model.IView, Thread: 1, Open: true})
		slot := first(b, model.EStart).Slot
		b = s.Step(model.Input{Kind: model.IProcExited, Slot: slot, Gen: 1})
		if s.Threads[1].Hold != model.HoldOpenFailed || has(b, model.EStart) {
			t.Fatalf("draft PStarting death: hold=%v effects=%v", s.Threads[1].Hold, b.Effects)
		}
	}

	// 4. create with already-used or negative Delivery commits nothing and does not panic.
	{
		s := New(1, 2, 1, false)
		boot(&s, 1, 0, 1)
		nThreads, nParts, nProcs := len(s.Threads), len(s.Parts), len(s.Procs)
		if r := do(t, &s, model.Input{Cmd: model.CCreate, Thread: 1, Instance: 0, Delivery: 1}); r != model.RInvalid {
			t.Fatalf("create with used delivery: %v", r)
		}
		if len(s.Threads) != nThreads || len(s.Parts) != nParts || len(s.Procs) != nProcs {
			t.Fatalf("create with used delivery leaked state: threads %d->%d parts %d->%d procs %d->%d",
				nThreads, len(s.Threads), nParts, len(s.Parts), nProcs, len(s.Procs))
		}
		if r := do(t, &s, model.Input{Cmd: model.CSend, Part: 0, Delivery: -1}); r != model.RInvalid {
			t.Fatalf("negative delivery on send: %v", r)
		}
		if r := do(t, &s, model.Input{Cmd: model.CCreate, Thread: 1, Instance: 0, Delivery: -1}); r != model.RInvalid {
			t.Fatalf("negative delivery on create: %v", r)
		}
	}

	// 5. Background task streaming across EvTurnEnded stays valid and frees Segs on end;
	// EvItem status updates keep pt.Tasks and index in sync.
	{
		s := New(1, 1, 1, false)
		running(&s, model.Caps{})
		ev := func(in model.Input) {
			in.Kind, in.Slot, in.Gen, in.Part = model.IEvent, 0, 1, 0
			b := s.Step(in)
			if err := s.Asserts(b); err != nil {
				t.Fatal(err)
			}
			if err := s.Invariants(); err != nil {
				t.Fatal(err)
			}
		}
		ev(model.Input{Ev: model.EvTaskStarted, Item: 2, Turn: 1})
		ev(model.Input{Ev: model.EvAppend, Item: 2, Text: "hello"})
		ev(model.Input{Ev: model.EvTurnEnded, Turn: 1})
		ev(model.Input{Ev: model.EvAppend, Item: 2, Text: " world"})
		if s.Items[2].Text() != "hello world" || s.Items[2].Len != 11 {
			t.Fatalf("running task after turn end: text=%q len=%d", s.Items[2].Text(), s.Items[2].Len)
		}
		ev(model.Input{Ev: model.EvItem, Item: 2, Turn: 1, ItemKind: model.ItemTask, Status: model.ItemDone})
		if s.Parts[0].Tasks != 0 || len(s.Items[2].Segs) != 0 || s.Items[2].Len != 11 {
			t.Fatalf("after EvItem ItemDone: tasks=%d segs=%d len=%d", s.Parts[0].Tasks, len(s.Items[2].Segs), s.Items[2].Len)
		}
	}

	// 6. CProjectRemove and CInstanceRemove emit OpDelete tombstones.
	{
		s := New(0, 0, 1, false)
		do(t, &s, model.Input{Cmd: model.CProjectAdd, Project: 0, Text: "p", Path: "/p"})
		do(t, &s, model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeSession})
		b := s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CProjectRemove, Project: 0})
		if !slices.ContainsFunc(b.Changes, func(c model.Change) bool { return c.Row == model.RowProject && c.Key == 0 && c.Op == model.OpDelete }) {
			t.Fatalf("CProjectRemove changes %v missing OpDelete", b.Changes)
		}
		b = s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CInstanceRemove, Instance: 1})
		if !slices.ContainsFunc(b.Changes, func(c model.Change) bool { return c.Row == model.RowInstance && c.Key == 1 && c.Op == model.OpDelete }) {
			t.Fatalf("CInstanceRemove changes %v missing OpDelete", b.Changes)
		}
	}

	// 7. Native fork EvOpened after another participant finished turn2 sets Seen=1 (through Origin.At), not 2.
	{
		s := New(1, 3, 1, false)
		running(&s, model.Caps{Fork: true})
		s.Step(model.Input{Kind: model.IEvent, Slot: 0, Gen: 1, Part: 0, Ev: model.EvTurnEnded, Turn: 1})
		do(t, &s, model.Input{Cmd: model.CFork, Thread: 1, Turn: 1})
		p1 := s.Threads[1].Parts[0]
		do(t, &s, model.Input{Cmd: model.CPartAdd, Thread: 1, Instance: 0})
		p2 := s.Threads[1].Parts[1]
		// p2 runs and completes turn 2 on thread 1 before p1 opens its forked session.
		b := s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CSend, Part: p2, Delivery: 2})
		slot2 := first(b, model.EStart).Slot
		b = s.Step(model.Input{Kind: model.IProcStarted, Slot: slot2, Gen: 1, Caps: model.Caps{Fork: true}})
		b = s.Step(model.Input{Kind: model.IEvent, Slot: slot2, Gen: 1, Part: p2, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
		s.Step(model.Input{Kind: model.IEvent, Slot: slot2, Gen: 1, Part: p2, Ev: model.EvAccepted, Effect: first(b, model.EPrompt).ID, Delivery: 2, Turn: 2})
		s.Step(model.Input{Kind: model.IEvent, Slot: slot2, Gen: 1, Part: p2, Ev: model.EvTurnEnded, Turn: 2})
		// Now p1 opens natively for delivery 3: p1 forked through turn 1, so it must still be handed turn 2.
		b = s.Step(model.Input{Kind: model.ICommand, Seq: s.Clients[0].LastSeq + 1, Cmd: model.CSend, Part: p1, Delivery: 3})
		slot1 := first(b, model.EStart).Slot
		b = s.Step(model.Input{Kind: model.IProcStarted, Slot: slot1, Gen: 1, Caps: model.Caps{Fork: true}})
		b = s.Step(model.Input{Kind: model.IEvent, Slot: slot1, Gen: 1, Part: p1, Ev: model.EvOpened, Effect: first(b, model.EOpen).ID})
		prompt := first(b, model.EPrompt)
		if s.Parts[p1].Seen != 1 || prompt.Lo != 1 || prompt.Hi != 2 {
			t.Fatalf("native fork after sibling turn: seen=%d prompt=%d..%d, want seen=1 prompt=1..2", s.Parts[p1].Seen, prompt.Lo, prompt.Hi)
		}
	}
}
