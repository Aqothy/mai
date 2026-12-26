package effects

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// One name keeps one number while its session has it, and no number is used twice, whatever agents
// call their things.
func TestNumbers(t *testing.T) {
	r := rand.New(rand.NewPCG(rand.Uint64(), 0))
	m := NewMemory()
	type thing struct {
		k       Kind
		p       model.ParticipantID
		session string
		name    string
	}
	numbers := map[thing]int{}
	used := map[Kind]map[int]thing{Turn: {}, Item: {}, Request: {}}
	for range 20000 {
		x := thing{k: Kind(r.IntN(int(kinds))), p: model.ParticipantID(r.IntN(3)), name: fmt.Sprint("n", r.IntN(20))}
		if r.IntN(50) == 0 {
			// Two agents may name their sessions alike, and one goes back to a session it had.
			m.Took(model.Input{Kind: model.IEvent, Ev: model.EvOpened, Part: x.p, Text: fmt.Sprint("s", r.IntN(4))})
		}
		x.session = m.Session(x.p)
		var n int
		if known := numbers[x]; r.IntN(4) == 0 {
			n = m.New(x.k, x.p, x.name)
			if old, ok := used[x.k][n]; ok {
				t.Fatalf("%v is new, but gets %d, which is %v", x, n, old)
			}
		} else if n = m.Number(x.k, x.p, x.name); known != 0 && n != known {
			t.Fatalf("%v was %d, now %d", x, known, n)
		}
		if old, ok := used[x.k][n]; n <= 0 || ok && old != x {
			t.Fatalf("%v gets %d, which is %v", x, n, old)
		}
		numbers[x], used[x.k][n] = n, x
	}
	for k, things := range used {
		for n, x := range things {
			if session, name := m.Name(k, n); session != x.session || name != x.name {
				t.Fatalf("%d is %q in %q, want %v", n, name, session, x)
			}
		}
	}
}

// chat is a kernel with its agents' words, stepped as the daemon's loop does.
type chat struct {
	t    *testing.T
	s    kernel.State
	m    *Memory
	seq  int
	cmds []adapter.Command // not answered yet
}

func newChat(t *testing.T) *chat {
	c := &chat{t: t, s: kernel.New(0, 0, 1, true), m: NewMemory()}
	c.do(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstance, Provider: "codex"})
	c.do(model.Input{Cmd: model.CInstanceAdd, Instance: 2, Scope: model.ScopeInstance, Provider: "claude"})
	return c
}

func (c *chat) step(in model.Input) {
	c.t.Helper()
	b, err := c.s.Contained(in, (*kernel.State).Asserts)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(b.Replies) > 0 && b.Replies[0].Result != model.ROK {
		c.t.Fatalf("%v is refused", in)
	}
	if in.Kind == model.IEvent {
		c.m.Took(in)
	}
	for _, e := range b.Effects {
		switch {
		case e.Part != model.NoPart:
			c.cmds = append(c.cmds, Command(c.m, &c.s, e))
		case e.Kind == model.EStart:
			c.step(model.Input{Kind: model.IProcStarted, Slot: e.Slot, Gen: e.Gen, Caps: model.Caps{Steer: true, Resumable: true, StopTask: true, Fork: true}})
		}
	}
}

func (c *chat) do(in model.Input) {
	c.t.Helper()
	c.seq++
	in.Seq = c.seq
	c.step(in)
}

func (c *chat) send(t model.ThreadID, p model.ParticipantID, d model.DeliveryID, text string) {
	c.t.Helper()
	c.m.Keep(d, adapter.Message{Text: text})
	c.do(model.Input{Cmd: model.CSend, Thread: t, Part: p, Delivery: d, Steer: true})
}

// says has p's agent say each of what, the first as the outcome of command id.
func (c *chat) says(p model.ParticipantID, id model.EffectID, what ...adapter.Says) {
	c.t.Helper()
	for _, w := range what {
		pr := c.s.Parts[p].Slot
		in, ok := Event(c.m, &c.s, pr, c.s.Procs[pr].Gen, adapter.Event{Session: p, Command: id, Says: w})
		if !ok {
			c.t.Fatalf("%#v isn't passed on", w)
		}
		c.step(in)
		id = 0
	}
}

func (c *chat) dies(p model.ParticipantID) {
	c.t.Helper()
	slot := c.s.Parts[p].Slot
	c.step(model.Input{Kind: model.IProcExited, Slot: slot, Gen: c.s.Procs[slot].Gen})
}

// asked checks the only command out for p, and returns its ID.
func (c *chat) asked(p model.ParticipantID, want adapter.Do) model.EffectID {
	c.t.Helper()
	if len(c.cmds) != 1 || c.cmds[0].Session != p || !reflect.DeepEqual(c.cmds[0].Do, want) {
		c.t.Fatalf("asked %+v\nwant p%d %+v", c.cmds, p, want)
	}
	id := c.cmds[0].ID
	c.cmds = nil
	return id
}

// asks is what the agents here ask.
var asks = adapter.Ask{Title: "a title", Text: "a text", Reason: "a reason", Fields: `{"name":"a tool"}`,
	Questions: []adapter.Question{
		{Header: "a header", Text: "which?", Options: []adapter.Option{{Label: "a", About: "one", Preview: "A"}, {Label: "b"}}, Own: true},
		{Text: "which ones?", Many: true},
	},
	Choices: []adapter.Choice{{ID: "yes", Label: "Yes", Lasts: true, Answers: true}, {ID: "no", Label: "No", Comment: true, Stops: true}},
}

// answer has a person answer request r, which is to show that it asks want.
func (c *chat) answer(r model.RequestID, x adapter.Answer, want adapter.Ask) {
	c.t.Helper()
	row := c.s.Requests[r].Ask
	if got := AskOf(row); !reflect.DeepEqual(got, want) {
		c.t.Fatalf("request %d asks %+v, want %+v", r, got, want)
	}
	in, err := Answer(r, row, x)
	if err != nil {
		c.t.Fatal(err)
	}
	c.do(in)
}

// requests checks the state of every request so far.
func (c *chat) requests(want ...model.ReqState) {
	c.t.Helper()
	var got []model.ReqState
	for _, r := range c.s.Requests[1:] {
		got = append(got, r.State)
	}
	if !reflect.DeepEqual(got, want) {
		c.t.Fatalf("requests are %v, want %v", got, want)
	}
}

// A chat and its forks, with an agent that calls its first turn "1" in every session: each command
// names what its agent called it, in the session it was, with what the person wrote.
func TestChat(t *testing.T) {
	c := newChat(t)
	c.do(model.Input{Cmd: model.CCreate, Thread: 0, Project: model.NoProject, Instance: 1})
	c.send(0, 0, 1, "hello")
	c.says(0, c.asked(0, adapter.Open{}), adapter.SessionOpened{Session: "first", New: true})
	c.says(0, c.asked(0, adapter.Prompt{Delivery: 1, Message: adapter.Message{Text: "hello"}}),
		adapter.InputAccepted{Delivery: 1, Turn: "1"},
		adapter.ItemUpsert{Item: "a", Turn: "1", Kind: model.ItemReasoning}, adapter.ItemAppend{Item: "a", Text: "hmm"},
		adapter.ItemUpsert{Item: "b", Turn: "1"}, adapter.ItemAppend{Item: "b", Text: "hi "}, adapter.ItemAppend{Item: "b", Text: "there"},
		adapter.ItemUpsert{Item: "b", Turn: "1", Status: model.ItemDone},
		adapter.RequestOpened{Request: "7", Turn: "1", Ask: asks})
	yes := adapter.Answer{Choice: "yes", Answers: []adapter.Given{{Picks: []int{1}, Text: "<b>"}, {}}}
	c.answer(1, yes, asks)
	c.says(0, c.asked(0, adapter.Respond{Request: "7", Answer: yes}), adapter.Done{},
		adapter.RequestOpened{Request: "7", Turn: "1"}, adapter.RequestClosed{Request: "7"}) // the name is free again
	c.requests(model.ReqClosed, model.ReqClosed)
	c.send(0, 0, 2, "and")
	c.says(0, c.asked(0, adapter.Prompt{Delivery: 2, Join: "1", Message: adapter.Message{Text: "and"}}),
		adapter.InputAccepted{Delivery: 2, Turn: "1"},
		adapter.ItemUpsert{Item: "c", Turn: "1", Kind: model.ItemTask},
		adapter.ItemUpsert{Item: "d", Turn: "1"}, adapter.ItemAppend{Item: "d", Text: "bye"},
		adapter.ItemUpsert{Item: "e", Turn: "1"}, adapter.ItemAppend{Item: "e", Text: "taken back"}, adapter.ItemUpsert{Item: "e", Turn: "1", Status: model.ItemHidden},
		adapter.ItemUpsert{Item: "f", Turn: "1", Status: model.ItemDone},
		adapter.TurnEnded{Turn: "1"},
		adapter.ItemUpsert{Item: "f", Turn: "1", Status: model.ItemHidden})
	c.do(model.Input{Cmd: model.CItemStop, Item: 3})
	c.says(0, c.asked(0, adapter.StopTask{Item: "c"}), adapter.Done{})

	// Its process dies, and the provider no longer has the session.
	slot, old := c.s.Parts[0].Slot, c.s.Procs[c.s.Parts[0].Slot].Gen
	c.dies(0)
	c.send(0, 0, 3, "again")
	c.says(0, c.asked(0, adapter.Open{How: adapter.OpenResume, Session: "first"}), adapter.SessionOpened{Session: "second", New: true})
	missed := []adapter.Turn{{Agent: "codex", Asked: []adapter.Message{{Text: "hello"}, {Text: "and"}}, Answer: "hi there\n\nbye"}}
	c.says(0, c.asked(0, adapter.Prompt{Delivery: 3, Missed: missed, Message: adapter.Message{Text: "again"}}),
		adapter.InputAccepted{Delivery: 3, Turn: "1"},
		adapter.RequestOpened{Request: "7", Turn: "1", Ask: asks}, // the new process counts from the start, as Codex's does
		adapter.RequestOpened{Request: "8", Turn: "1", Ask: asks})
	c.requests(model.ReqClosed, model.ReqClosed, model.ReqOpen, model.ReqOpen)
	// What the dead process had still said comes late, and takes no name from what lives.
	for _, late := range []adapter.Says{adapter.RequestOpened{Request: "7", Turn: "1"}, adapter.SessionOpened{Session: "first"}} {
		if in, ok := Event(c.m, &c.s, slot, old, adapter.Event{Says: late}); ok {
			t.Fatalf("%v is passed on from a dead process", in)
		}
	}
	c.answer(3, adapter.Answer{Choice: "no", Text: "not this"}, asks)
	c.says(0, c.asked(0, adapter.Respond{Request: "7", Answer: adapter.Answer{Choice: "no", Text: "not this"}}), adapter.RequestClosed{Request: "7"}, adapter.Done{})
	c.requests(model.ReqClosed, model.ReqClosed, model.ReqClosed, model.ReqOpen)
	c.answer(4, adapter.Answer{Choice: "no"}, asks) // which is a Stop
	stop := c.cmds[0].ID
	c.cmds = c.cmds[1:]
	c.says(0, c.asked(0, adapter.Respond{Request: "8"}), adapter.Done{})
	c.says(0, stop, adapter.TurnEnded{Turn: "1"})

	// An agent of another provider joins, and is told who said what.
	c.do(model.Input{Cmd: model.CPartAdd, Thread: 0, Instance: 2})
	c.cmds = nil
	c.send(0, 1, 4, "and you?")
	c.says(1, c.asked(1, adapter.Open{}), adapter.SessionOpened{Session: "first", New: true})
	missed = append(missed, adapter.Turn{Agent: "codex", Asked: []adapter.Message{{Text: "again"}}})
	c.says(1, c.asked(1, adapter.Prompt{Delivery: 4, Missed: missed, Message: adapter.Message{Text: "and you?"}}),
		adapter.InputAccepted{Delivery: 4, Turn: "1"}, adapter.TurnEnded{Turn: "1"})

	// Forks of both turns: each is in the session it ran in.
	for i, session := range []string{"first", "second"} {
		th, p, d := model.ThreadID(1+i), model.ParticipantID(2+i), model.DeliveryID(5+i)
		c.m.Keep(d, adapter.Message{Text: "fork"})
		c.cmds = nil
		c.do(model.Input{Cmd: model.CFork, Thread: th, Instance: 1, Turn: model.TurnID(1 + i), Delivery: d})
		c.asked(p, adapter.Open{How: adapter.OpenFork, Session: session, Through: "1"})
	}
	c.do(model.Input{Cmd: model.CImport, Thread: 3, Project: model.NoProject, Instance: 1, Text: "theirs"})
	c.asked(4, adapter.Open{How: adapter.OpenImport, Session: "theirs"})
}
