package effects

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/journal"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// byHand is agents that do what the test says.
type byHand struct {
	procs []*Process
	ended []string
	did   func(string) // told of every effect as it goes out
	mu    sync.Mutex
	cmds  []adapter.Command
}

func (a *byHand) Start(_ model.Instance, p *Process) {
	a.did("start")
	a.procs = append(a.procs, p)
	p.Started(a, model.Caps{Steer: true, Resumable: true})
}
func (a *byHand) Kill(slot int, gen model.Gen) {
	a.ended = append(a.ended, fmt.Sprint("kill ", slot, gen))
}
func (a *byHand) Stop(slot int, gen model.Gen) {
	a.ended = append(a.ended, fmt.Sprint("stop ", slot, gen))
}
func (a *byHand) Close() {}
func (a *byHand) Submit(c adapter.Command) {
	a.did(fmt.Sprintf("%T", c.Do))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cmds = append(a.cmds, c)
}

func (a *byHand) sent() []adapter.Command {
	synctest.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.cmds)
}

// last returns the last command sent, which has to be a T.
func last[T adapter.Do](t *testing.T, a *byHand) (model.EffectID, T) {
	t.Helper()
	cmds := a.sent()
	c := cmds[len(cmds)-1]
	do, ok := c.Do.(T)
	if !ok {
		t.Fatalf("the last command is %#v", c)
	}
	return c.ID, do
}

// running starts a loop once it is set up, with threads, each with an agent of its own process or all
// on one, and ends it with the test.
func running(t *testing.T, threads int, shared bool, setup func(*Loop, *byHand)) (*Loop, *byHand) {
	s := kernel.New(threads, 0, 1, shared)
	s.IdleAfter = time.Hour.Milliseconds()
	a := &byHand{did: func(string) {}}
	l := New(&s, a)
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan error)
	setup(l, a)
	go func() { over <- l.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-over; !errors.Is(err, context.Canceled) {
			t.Errorf("the loop ended with %v", err)
		}
	})
	return l, a
}

func send(seq int, p model.ParticipantID, d model.DeliveryID) model.Input {
	return model.Input{Seq: seq, Cmd: model.CSend, Thread: model.ThreadID(p), Part: p, Delivery: d}
}

func applied(t *testing.T, replies <-chan model.Reply, want model.Result) {
	t.Helper()
	if r, ok := <-replies; !ok || r.Result != want {
		t.Fatalf("the reply is %+v (%v), want result %d", r, ok, want)
	}
	if _, ok := <-replies; ok {
		t.Fatal("a second reply")
	}
}

// opened opens p's session and starts its turn "1" on a first message.
func opened(t *testing.T, l *Loop, a *byHand, p model.ParticipantID, seq int) {
	t.Helper()
	d := model.DeliveryID(seq)
	applied(t, l.Command(send(seq, p, d), adapter.Message{Text: "hello"}), model.ROK)
	id, _ := last[adapter.Open](t, a)
	proc := a.procs[len(a.procs)-1]
	proc.Emit(adapter.Event{Session: p, Command: id, Says: adapter.SessionOpened{Session: "s", New: true}})
	id, do := last[adapter.Prompt](t, a)
	if do.Message.Text != "hello" {
		t.Fatalf("the agent hears %q", do.Message.Text)
	}
	proc.Emit(adapter.Event{Session: p, Command: id, Says: adapter.InputAccepted{Delivery: d, Turn: "1"}})
	proc.Emit(adapter.Event{Session: p, Says: adapter.ItemUpsert{Item: "a", Turn: "1"}})
	synctest.Wait()
}

// While an agent floods, a Stop is the next input taken, then the clock, and another agent's event
// right after the flood's next. The flooding agent waits instead of filling memory.
func TestFlood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var took []model.Input
		held, resume := make(chan struct{}), make(chan struct{})
		hold := false
		l, a := running(t, 3, false, func(l *Loop, _ *byHand) {
			l.Record = func(in model.Input, _ *kernel.State, _ error) {
				took = append(took, in)
				if hold {
					hold = false
					close(held)
					<-resume
				}
			}
		})
		opened(t, l, a, 0, 1)
		opened(t, l, a, 1, 2)
		opened(t, l, a, 2, 3)
		a.procs[2].Emit(adapter.Event{Session: 2, Says: adapter.TurnEnded{Turn: "1"}})
		synctest.Wait()
		hold = true
		said := 0
		go func() {
			for range 10 * maxSaid {
				a.procs[0].Emit(adapter.Event{Session: 0, Says: adapter.ItemAppend{Item: "a", Text: "x"}})
				said++
			}
		}()
		<-held
		synctest.Wait()
		if said != 1+maxSaid {
			t.Errorf("a flooding agent said %d events while the kernel was busy, want %d", said, 1+maxSaid)
		}
		go a.procs[1].Emit(adapter.Event{Session: 1, Says: adapter.TurnEnded{Turn: "1"}})
		time.Sleep(time.Hour) // the kernel is to be woken by now, to release the third's session
		synctest.Wait()
		n := len(took)
		stopped := l.Command(model.Input{Seq: 4, Cmd: model.CStop, Thread: 0}, adapter.Message{})
		close(resume)
		applied(t, stopped, model.ROK)
		synctest.Wait()
		if took[n].Cmd != model.CStop || took[n].Kind != model.ICommand {
			t.Errorf("after the Stop came %+v first", took[n])
		}
		if took[n+1].Kind != model.ITick {
			t.Errorf("the clock waits for the flood: %+v", took[n+1])
		}
		if next := took[n+2 : n+4]; !slices.ContainsFunc(next, func(in model.Input) bool { return in.Ev == model.EvTurnEnded }) {
			t.Errorf("the other agent waits for the flood: %+v", next)
		}
		if said != 10*maxSaid {
			t.Errorf("only %d events of the flood were taken", said)
		}
		if !slices.ContainsFunc(a.sent(), func(c adapter.Command) bool { return c.Do == adapter.Interrupt{Turn: "1"} }) {
			t.Error("the agent isn't interrupted")
		}
	})
}

// A step is committed first. Then come its changes, its replies and its effects, in that order: who
// has the reply to a command has seen what it did.
func TestOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var did []string
		running(t, 1, false, func(l *Loop, a *byHand) {
			reply := l.Command(send(1, 0, 1), adapter.Message{})
			a.did = func(what string) {
				if len(reply) > 0 {
					what += " after the reply"
				}
				did = append(did, what)
			}
			l.Commit = func(*kernel.State, model.Batch) { a.did("commit") }
			l.Publish = func(*kernel.State, model.Batch) { a.did("publish") }
		})
		synctest.Wait()
		want := []string{"commit", "publish", "start after the reply"}
		if len(did) < 3 || !slices.Equal(did[:3], want) {
			t.Fatalf("did %q, want %q", did, want)
		}
	})
}

// What a message says is what its own command said, whatever another that is refused says.
func TestMessageKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, a := running(t, 1, false, func(*Loop, *byHand) {})
		opened(t, l, a, 0, 1)
		applied(t, l.Command(send(2, 0, 2), adapter.Message{Text: "mine"}), model.ROK)
		applied(t, l.Command(send(3, 0, 2), adapter.Message{Text: "theirs"}), model.RInvalid)
		applied(t, l.Command(send(2, 0, 2), adapter.Message{Text: "again"}), model.ROK) // a resend
		applied(t, l.Command(model.Input{Seq: 4, Cmd: model.CSendNow, Delivery: 2}, adapter.Message{}), model.ROK)
		if _, do := last[adapter.Prompt](t, a); do.Message.Text != "mine" {
			t.Fatalf("the agent hears %q", do.Message.Text)
		}
	})
}

// Every command that makes a message carries what it says, whichever command it is.
func TestFirstMessage(t *testing.T) {
	for _, in := range []model.Input{
		{Cmd: model.CSend, Delivery: 1},
		{Cmd: model.CCreate, Thread: 1, Project: model.NoProject, Delivery: 1},
		{Cmd: model.CImport, Thread: 1, Project: model.NoProject, Delivery: 1, Text: "theirs"},
		{Cmd: model.CSpawn, Thread: 1}, // the kernel gives this one its number
	} {
		t.Run(in.Cmd.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, a := running(t, 1, false, func(*Loop, *byHand) {})
				in.Seq = 1
				applied(t, l.Command(in, adapter.Message{Text: "hello"}), model.ROK)
				id, _ := last[adapter.Open](t, a)
				a.procs[0].Emit(adapter.Event{Session: a.sent()[0].Session, Command: id, Says: adapter.SessionOpened{Session: "s"}})
				if _, do := last[adapter.Prompt](t, a); do.Message.Text != "hello" {
					t.Fatalf("the agent hears %q", do.Message.Text)
				}
			})
		})
	}
}

// A session whose opening the kernel failed to take isn't resumed: its agent would never be told
// what it lacks. The loop goes on, and its recording replays to the state it reached.
func TestFailedStep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bug := errors.New("a bug")
		failed := false
		var got error
		var recorder *journal.Recorder
		l, a := running(t, 1, true, func(l *Loop, _ *byHand) {
			recorder = journal.Record(l.state)
			l.Check = func(s *kernel.State, b model.Batch) error {
				if s.Parts[0].Session == model.SLive && !failed {
					failed = true
					return bug
				}
				return s.Asserts(b)
			}
			l.Record = func(in model.Input, s *kernel.State, err error) {
				recorder.Stepped(in, s, err)
				got = errors.Join(got, err)
			}
		})
		applied(t, l.Command(send(1, 0, 1), adapter.Message{}), model.ROK)
		id, _ := last[adapter.Open](t, a)
		a.procs[0].Emit(adapter.Event{Command: id, Says: adapter.SessionOpened{Session: "s", New: true}})
		id, _ = last[adapter.Release](t, a)
		if !errors.Is(got, bug) {
			t.Errorf("the recorder hears %v", got)
		}
		a.procs[0].Emit(adapter.Event{Command: id, Says: adapter.Done{}})
		applied(t, l.Command(send(2, 0, 2), adapter.Message{}), model.ROK)
		if _, do := last[adapter.Open](t, a); do.How != adapter.OpenNew {
			t.Fatalf("the next session opens as %+v", do)
		}
		if len(recorder.Segs) != 2 {
			t.Fatalf("a recording of %d segments, want one that ends with the failure and one after it", len(recorder.Segs))
		}
		var is, replayed model.Enc
		l.state.Encode(&is)
		again := recorder.Segs[1].Snapshot.Clone()
		for _, in := range recorder.Segs[1].Inputs {
			again.Step(in)
		}
		if again.Encode(&replayed); !slices.Equal(is.B, replayed.B) {
			t.Fatal("the recording doesn't replay to the state the loop reached")
		}
	})
}

// The clock wakes the kernel when it asked to be, though nothing else happens: a quiet session goes.
func TestWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, a := running(t, 1, false, func(*Loop, *byHand) {})
		opened(t, l, a, 0, 1)
		time.Sleep(30 * time.Minute)
		a.procs[0].Emit(adapter.Event{Says: adapter.TurnEnded{Turn: "1"}})
		time.Sleep(time.Hour - time.Millisecond)
		if cmds := a.sent(); len(cmds) != 2 {
			t.Fatalf("before the hour is over, the agent hears %+v", cmds[2:])
		}
		time.Sleep(time.Millisecond)
		if _, do := last[adapter.Release](t, a); do.Why != model.WhyIdle {
			t.Fatalf("released for %d", do.Why)
		}
	})
}

// A process's effects name the generation they are for, and what it said before it ended is taken
// before its end.
func TestProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, a := running(t, 1, false, func(*Loop, *byHand) {})
		opened(t, l, a, 0, 1)
		a.procs[0].Emit(adapter.Event{Says: adapter.TurnEnded{Turn: "1"}})
		a.procs[0].Exited()
		synctest.Wait()
		applied(t, l.Command(send(2, 0, 2), adapter.Message{Text: "hello"}), model.ROK) // no cut turn holds it
		if _, do := last[adapter.Open](t, a); do.How != adapter.OpenResume || do.Session != "s" || len(a.procs) != 2 {
			t.Fatalf("%d processes, and the last opens %+v", len(a.procs), do)
		}
		applied(t, l.Command(model.Input{Seq: 3, Cmd: model.CStop, Force: true}, adapter.Message{}), model.ROK)
		synctest.Wait()
		if want := []string{"kill 0 2"}; !slices.Equal(a.ended, want) {
			t.Fatalf("ended %q, want %q", a.ended, want)
		}
	})
}

// A process starts in its project's folder, if it is one project's.
func TestFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, a := running(t, 1, false, func(*Loop, *byHand) {})
		opened(t, l, a, 0, 1)
		applied(t, l.Command(model.Input{Seq: 2, Cmd: model.CProjectAdd, Text: "maiD", Path: "/src/maid"}, adapter.Message{}), model.ROK)
		for i, scope := range []model.Scope{model.ScopeSession, model.ScopeInstanceFolder, model.ScopeInstance} {
			seq := 3 + 2*i
			in := model.Input{Seq: seq, Cmd: model.CInstanceAdd, Instance: model.InstanceID(1 + i), Scope: scope}
			applied(t, l.Command(in, adapter.Message{}), model.ROK)
			in = model.Input{Seq: seq + 1, Cmd: model.CCreate, Thread: model.ThreadID(1 + i), Instance: in.Instance, Delivery: model.DeliveryID(seq)}
			applied(t, l.Command(in, adapter.Message{Text: "hello"}), model.ROK)
		}
		synctest.Wait()
		var folders []string
		for _, p := range a.procs {
			folders = append(folders, p.Folder)
		}
		if want := []string{"", "/src/maid", "/src/maid", ""}; !slices.Equal(folders, want) {
			t.Errorf("they start in %q, want %q", folders, want)
		}
	})
}

// Once the loop ends, nobody waits for it: a command gets no reply, and an agent can say what it likes.
func TestEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := kernel.New(1, 0, 1, false)
		a := &byHand{did: func(string) {}}
		l := New(&s, a)
		ctx, stop := context.WithCancel(t.Context())
		p := &Process{loop: l}
		go func() {
			for range 2 * maxSaid {
				p.Emit(adapter.Event{Says: adapter.Title{}})
			}
		}()
		early := l.Command(send(1, 0, 1), adapter.Message{})
		synctest.Wait()
		stop()
		if err := l.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("the loop ended with %v", err)
		}
		synctest.Wait()
		for _, replies := range []<-chan model.Reply{early, l.Command(send(1, 0, 1), adapter.Message{})} {
			if r, ok := <-replies; ok {
				t.Fatalf("%+v from a loop that ended", r)
			}
		}
	})
}

// If the kernel can't go on, neither does the loop: it says why, and nothing of the step is seen.
func TestCannotGoOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := kernel.New(1, 0, 1, false)
		l := New(&s, &byHand{did: func(string) { t.Error("an effect goes out") }})
		l.Check = func(*kernel.State, model.Batch) error { return errors.New("a bug") }
		l.Commit = func(*kernel.State, model.Batch) { t.Error("the step is committed") }
		reply := l.Command(send(1, 0, 1), adapter.Message{})
		if err := l.Run(t.Context()); !errors.Is(err, kernel.ErrStop) {
			t.Fatalf("the loop ended with %v", err)
		}
		if r, ok := <-reply; ok {
			t.Fatalf("the command is answered %+v", r)
		}
	})
}
