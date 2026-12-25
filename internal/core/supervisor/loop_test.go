//go:build darwin || linux

package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/effects"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// echo is an adapter whose agent says the number of a command once it has done it. mark is in the commands of all
// that the agents start.
type echo struct {
	mark   string
	shared bool // a process has many sessions
}

func (e echo) Describe(string) adapter.Descriptor {
	const works = `while read -r id; do [ $((id % 23)) = 7 ] && kill -9 $$; echo "$id"; done`
	scripts := []string{
		works,
		`"$HELPER" setsid sleep 300.MARK & sleep 300.MARK & ` + works,
		`(sleep 300.MARK &); ` + works + `; sleep 0.1`,
		`trap "" TERM; sleep 300.MARK & while :; do sleep 0.05; : MARK; done`,
		`sleep 300.MARK & exit`,
	}
	script := "echo ready $$; " + scripts[rand.IntN(len(scripts))]
	if rand.IntN(10) == 0 {
		script = "exit 1"
	}
	return adapter.Descriptor{Command: "sh", Args: []string{"-c", strings.ReplaceAll(script, "MARK", e.mark)}}
}

func (a echo) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	lines := bufio.NewReader(p.Output)
	if _, err := lines.ReadString('\n'); err != nil {
		return nil, model.Caps{}, err
	}
	bug(20)
	e := &echoing{process: p, shared: a.shared, out: out, todo: map[model.EffectID]adapter.Command{}, asked: make(chan model.EffectID, 1000)}
	e.running.Add(2)
	p.Go(func() {
		defer e.running.Done()
		for id := range e.asked {
			_, _ = fmt.Fprintln(p.Input, id) // it may be gone
		}
	})
	p.Go(func() {
		defer e.running.Done()
		for {
			var id model.EffectID
			if _, err := fmt.Fscanln(lines, &id); err != nil {
				return
			}
			e.mu.Lock()
			c := e.todo[id]
			e.mu.Unlock()
			bug(40)
			e.does(c)
		}
	})
	return e, model.Caps{Steer: true, Resumable: true}, nil
}

// bug is one in the adapter that shows once in n times.
func bug(n int) {
	if rand.IntN(n) == 0 {
		panic("a bug in the test's adapter")
	}
}

type echoing struct {
	process adapter.Process
	shared  bool
	out     adapter.Stream
	asked   chan model.EffectID
	running sync.WaitGroup

	mu     sync.Mutex
	todo   map[model.EffectID]adapter.Command
	closed bool
}

func (e *echoing) Submit(c adapter.Command) {
	e.mu.Lock()
	defer e.mu.Unlock()
	bug(40)
	if !e.closed {
		e.todo[c.ID] = c
		e.asked <- c.ID
	}
}

func (e *echoing) Close() {
	e.mu.Lock()
	e.closed = true
	close(e.asked)
	e.mu.Unlock()
	bug(20)
	e.running.Wait()
}

func (e *echoing) does(c adapter.Command) {
	say := func(id model.EffectID, x adapter.Says) {
		e.out.Emit(adapter.Event{Session: c.Session, Command: id, Says: x})
	}
	switch do := c.Do.(type) {
	case adapter.Open:
		s := do.Session
		if do.How != adapter.OpenResume {
			s = fmt.Sprint("session-", c.ID)
		}
		say(c.ID, adapter.SessionOpened{Session: s, New: do.How == adapter.OpenNew, Has: make([]model.Has, len(do.Asks))})
	case adapter.Prompt:
		turn := fmt.Sprint("turn-", c.ID)
		say(c.ID, adapter.InputAccepted{Delivery: do.Delivery, Turn: turn})
		say(0, adapter.TurnEnded{Turn: turn})
	case adapter.Interrupt:
		say(c.ID, adapter.Failed{}) // the turn has ended
	case adapter.Release:
		say(c.ID, adapter.Done{})
		if !e.shared {
			e.process.Input.Close()
		}
	default:
		say(c.ID, adapter.Done{})
	}
}

// generation is one process that a slot had.
type generation struct {
	slot int
	gen  model.Gen
}

// watched counts the processes that are asked for.
type watched struct {
	*Supervisor
	mu      sync.Mutex
	started map[generation]int
	exited  map[generation]int
}

func (w *watched) Start(in model.Instance, p *effects.Process) {
	w.mu.Lock()
	w.started[generation{p.Slot, p.Gen}]++
	w.mu.Unlock()
	w.Supervisor.Start(in, p)
}

// Whatever people ask while agents crash, hang and get killed from outside, and their adapters have bugs, the
// kernel hears of each process's one end, nothing of any is left, and nobody waits for one that is gone.
func TestWithLoop(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%v", shared), func(t *testing.T) {
			t.Parallel()
			mark := newMark(t)
			super, err := New(t.TempDir(), map[string]adapter.Driver{"": echo{mark, shared}})
			if err != nil {
				t.Fatal(err)
			}
			defer super.Close()
			const threads = 6
			w := &watched{Supervisor: super, started: map[generation]int{}, exited: map[generation]int{}}
			s := kernel.New(threads, 0, 1, shared)
			s.IdleAfter, s.WarmMax = 300, 2
			l := effects.New(&s, w)
			l.Record = func(in model.Input, _ *kernel.State, err error) {
				if err != nil {
					t.Errorf("%+v fails: %v", in, err)
				}
				if in.Kind == model.IProcExited {
					w.mu.Lock()
					w.exited[generation{in.Slot, in.Gen}]++
					w.mu.Unlock()
				}
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			over := make(chan error, 1)
			go func() { over <- l.Run(ctx) }()

			seq := 0
			ask := func(in model.Input) {
				seq++
				in.Seq = seq
				if in.Cmd == model.CSend {
					in.Delivery = model.DeliveryID(seq)
				}
				if r, ok := <-l.Command(in, adapter.Message{Text: "hello"}); !ok || r.Result != model.ROK && r.Result != model.RInvalid {
					t.Errorf("%+v is answered %+v (%v)", in, r, ok)
				}
			}
			for range 200 {
				at := rand.IntN(threads)
				in := model.Input{Thread: model.ThreadID(at), Part: model.ParticipantID(at)}
				switch rand.IntN(10) {
				case 0:
					in.Cmd, in.Force = model.CStop, true
				case 1:
					in.Cmd = model.CStop
				case 2:
					in.Cmd = model.CPartRelease
				case 3:
					for pid := range running(t, mark) {
						if rand.IntN(4) == 0 {
							_ = syscall.Kill(pid, syscall.SIGKILL)
						}
					}
					continue
				default:
					in.Cmd, in.Steer = model.CSend, rand.IntN(2) == 0
				}
				ask(in)
				time.Sleep(time.Duration(rand.IntN(30)) * time.Millisecond)
			}
			for th := range model.ThreadID(threads) {
				ask(model.Input{Cmd: model.CStop, Thread: th, Force: true})
			}
			eventually(t, 2*grace+room, "each process over", func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return len(w.exited) == len(w.started)
			})
			if n := left(t, mark); n != 0 {
				t.Errorf("%d processes are left", n)
			}
			super.Close()
			stop()
			if err := <-over; !errors.Is(err, context.Canceled) {
				t.Errorf("the loop ended with %v", err)
			}
			for g, n := range w.started {
				if n != 1 || w.exited[g] != 1 {
					t.Errorf("%+v is started %d times and has %d ends", g, n, w.exited[g])
				}
			}
			t.Logf("%d processes", len(w.started))
			if err := s.Invariants(); err != nil {
				t.Error(err)
			}
			if len(s.Inflight) > 0 {
				t.Errorf("never answered: %+v", s.Inflight)
			}
		})
	}
}
