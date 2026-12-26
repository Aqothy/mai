package adaptertest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/effects"
	"github.com/Aqothy/maiD/internal/core/journal"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Agent is what people chat with.
type Agent struct {
	Driver adapter.Driver
	Caps   model.Caps
	// Run has a supervisor run the agent's processes with d, which is Driver as the bench listens in on it.
	Run func(d adapter.Driver) Supervisor
	// Sessions are what the agent itself has, by its own names, once its processes are gone.
	Sessions func() map[string]Session
	Hangs    bool // some of its processes answer nothing from some moment on
	Panics   bool // its adapter does so on purpose. Else that fails the chat, though the daemon would live on
	// Patience is how long a chat may take by a real clock; 0 is 30 seconds.
	Patience time.Duration
	// Real is for an agent that is a real program: the chat isn't in a bubble, and its Sessions are what the agent keeps
	// of itself (Recording.Real).
	Real *Real
}

// Real is how to chat with a real program.
type Real struct {
	Folders []string // its projects are there
	Dies    bool     // some of its processes are killed
}

type Supervisor interface {
	effects.Agents
	Close() // ends every process, and returns once they are gone
}

// Settings are what people change of a session.
var Settings = []string{"mode", "model"}

// Chat has people ask for anything there is, all at once, until nothing moves. In half of the chats the kernel has
// bugs: some of its steps fail. In a synctest bubble the clock stands still while anything waits for a sync.Mutex:
// an adapter that holds one as it emits hangs there at times, though it keeps the contract. A chat that hangs ends
// the program, with its recording.
func Chat(seed uint64, a Agent) *Recording {
	r := rand.New(rand.NewPCG(seed, 1))
	may := func() bool { return r.IntN(2) == 0 }
	const people = 3
	s := kernel.New(2, 0, people, a.Real == nil && may())
	s.IdleAfter, s.WarmMax = 200, r.IntN(3)

	listens := &listener{Driver: a.Driver, panics: a.Panics}
	var watch *time.Timer
	watched <- func() { watch = time.AfterFunc(cmp.Or(a.Patience, 30*time.Second), listens.stuck) }
	defer func() { watched <- func() { watch.Stop() } }()
	defer time.AfterFunc(100*time.Hour, listens.stuck).Stop() // at once in a bubble in which nothing moves
	listens.moved()
	agents := a.Run(listens)
	l := effects.New(&s, agents)
	recorder := journal.Record(&s)
	buggy, calm, failed := may(), false, false
	l.Check = func(s *kernel.State, b model.Batch) error {
		if failed = !failed && buggy && !calm && r.IntN(100) == 0; failed { // but not a second time, which ends the loop
			return errBug
		}
		return s.Asserts(b)
	}
	var untaken atomic.Int64 // commands of people
	l.Record = func(in model.Input, s *kernel.State, err error) {
		recorder.Stepped(in, s, err)
		listens.moved()
		if in.Kind == model.ICommand {
			untaken.Add(-1)
		}
	}
	var moving atomic.Bool // something goes on that ends by itself
	l.Publish = func(s *kernel.State, b model.Batch) {
		moving.Store(b.Wake != 0 || // an idle session is yet to be released
			slices.ContainsFunc(s.Procs, func(p model.Proc) bool { return p.State != model.PDown && p.State != model.PUp }) ||
			slices.ContainsFunc(s.Inflight, func(e model.Effect) bool {
				return e.Kind != model.EPrompt || s.Parts[e.Part].Running == 0 // else it can wait for what that turn asks
			}))
	}
	var task, request atomic.Int64 // the last ones shown, until someone looks
	var asks sync.Map              // what each request asks
	l.Commit = func(s *kernel.State, b model.Batch) {
		for _, c := range b.Changes {
			switch {
			case c.Row == model.RowItem && c.Op == model.OpPut && c.Item.Kind == model.ItemTask && c.Item.Status == model.ItemRunning:
				task.Store(int64(c.Key))
			case c.Row == model.RowRequest && s.Requests[c.Key].State == model.ReqOpen:
				asks.Store(model.RequestID(c.Key), s.Requests[c.Key].Ask)
				request.Store(int64(c.Key))
			}
		}
		if r.IntN(100) == 0 {
			time.Sleep(20 * time.Millisecond) // a busy disk, while agents talk on
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	rec := &Recording{Caps: a.Caps, Panics: a.Panics, Real: a.Real != nil}
	over := make(chan struct{})
	go func() {
		defer close(over)
		defer func() { // nobody would say so any more
			untaken.Store(math.MinInt64)
			moving.Store(false)
		}()
		defer func() {
			if x := recover(); x != nil {
				rec.Crash = fmt.Sprintf("%v\n%s", x, debug.Stack())
			}
		}()
		_ = l.Run(ctx) // why the kernel can't go on is in the recording
	}()

	var answers [people][]<-chan model.Reply
	var asking sync.Mutex
	messages := model.DeliveryID(0)
	ask := func(i int, in model.Input) {
		asking.Lock()
		defer asking.Unlock()
		if in.Delivery == newMessage { // numbered in the order they are sent, as the daemon does
			messages++
			in.Delivery = messages
		}
		untaken.Add(1)
		in.Client, in.Seq = i, len(answers[i])+1
		answers[i] = append(answers[i], l.Command(in, message(in)))
	}
	for i := range people {
		r := rand.New(rand.NewPCG(seed, uint64(2+i)))
		go func() {
			for n := range r.IntN(40) {
				in := anything(r, fmt.Sprintf("p%d-%d", i, n))
				if a.Real != nil {
					in.Path, in.Scope = a.Real.Folders[r.IntN(len(a.Real.Folders))], model.ScopeSession
					if a.Real.Dies && r.IntN(10) == 0 {
						if p, ok := listens.last(); ok {
							agents.Kill(p.Slot, p.Gen)
						}
					}
				}
				if x := task.Swap(0); x != 0 && r.IntN(2) == 0 {
					in = model.Input{Cmd: model.CItemStop, Item: model.ItemID(x)}
				} else if x := request.Swap(0); x != 0 && r.IntN(2) == 0 {
					in = model.Input{Cmd: model.CAnswer, Request: model.RequestID(x), Text: in.Text}
				}
				if in.Cmd == model.CAnswer {
					asked, shown := asks.Load(in.Request)
					if !shown {
						continue
					}
					var err error
					if in, err = effects.Answer(in.Request, asked.(string), answer(r, effects.AskOf(asked.(string)), in.Text)); err != nil {
						panic(err)
					}
				}
				ask(i, in)
				if r.IntN(3) == 0 {
					time.Sleep(time.Duration(r.IntN(100)) * time.Millisecond)
				}
			}
		}()
	}
	rest := func() {
		time.Sleep(time.Hour)
		synctest.Wait()
	}
	if a.Real != nil {
		// A turn that is silent for longer than this, and not over, is stopped too early, which is no harm.
		rest = func() {
			for untaken.Load() > 0 || moving.Load() || listens.still() < 2*time.Duration(s.IdleAfter)*time.Millisecond {
				time.Sleep(10 * time.Millisecond)
			}
		}
	}
	rest()
	calm = true // a Stop that fails stops nothing
	// A turn may be endless, and a process that hangs ends only by force. What waited for one may start another.
	for round := range 10 {
		var stops []model.Input
		for t, th := range s.Threads {
			runs := slices.ContainsFunc(th.Parts, func(p model.ParticipantID) bool { return s.Parts[p].Running != 0 })
			if runs || a.Hangs && (round == 0 || len(s.Inflight) > 0) {
				stops = append(stops, model.Input{Cmd: model.CStop, Thread: model.ThreadID(t), Force: a.Hangs})
			}
		}
		if stops == nil {
			break
		}
		for _, in := range stops { // only now, as the loop has the state again
			ask(0, in)
		}
		rest()
	}
	stop()
	agents.Close() // also what an adapter that blocks the loop waits for
	<-over
	rest() // for what an adapter still says, though it may not

	rec.Segments, rec.End, rec.Sessions = recorder.Segs, s, a.Sessions()
	for i := range answers {
		for _, answer := range answers[i] {
			for x := range answer {
				rec.Replies = append(rec.Replies, x)
			}
		}
	}
	listens.mu.Lock()
	defer listens.mu.Unlock()
	rec.Crossed, rec.Left = listens.crossed, listens.running
	return rec
}

// watched is what to do outside of any bubble, where the clock is real.
var watched = make(chan func())

func init() {
	go func() {
		for do := range watched {
			do()
		}
	}()
}

var errBug = errors.New("a bug that the bench made")

const newMessage model.DeliveryID = -1

// anything is a command a person may send, often on something that isn't there. new is a text no other has.
func anything(r *rand.Rand, new string) model.Input {
	in := model.Input{
		Thread:   model.ThreadID(r.IntN(5)),
		Part:     model.ParticipantID(r.IntN(6)),
		Instance: model.InstanceID(r.IntN(3)),
		Project:  model.ProjectID(r.IntN(3) - 1),
		Turn:     model.TurnID(1 + r.IntN(8)),
		Item:     model.ItemID(1 + r.IntN(20)),
		Request:  model.RequestID(1 + r.IntN(8)),
		Text:     new,
		Path:     new,
	}
	if r.IntN(2) == 0 {
		in.Cmd, in.Delivery, in.Steer = model.CSend, newMessage, r.IntN(2) == 0
		return in
	}
	in.Cmd = model.CKind(r.IntN(int(model.CImport) + 1))
	in.Settings = []model.Setting{{ID: Settings[r.IntN(len(Settings))], Value: new}}
	in.Tree, in.Force = r.IntN(2) == 0, r.IntN(4) == 0
	in.Fields, in.Archive = model.Fields(r.IntN(8)), r.IntN(2) == 0
	in.Scope = model.Scope(r.IntN(3))
	switch in.Cmd {
	case model.CSend:
		in.Delivery = 0 // which none has
	case model.CSendNow, model.CCancel, model.CMove:
		in.Delivery = model.DeliveryID(r.IntN(30))
	case model.CCreate, model.CFork, model.CImport:
		if r.IntN(2) == 0 {
			in.Delivery = newMessage
		}
	}
	if in.Cmd == model.CImport {
		in.Text = fmt.Sprintf("import-%d-%d", in.Instance, r.IntN(2)) // each instance has its own
	}
	return in
}

// answer is one that a person may give to a. new is a text no other has.
func answer(r *rand.Rand, a adapter.Ask, new string) adapter.Answer {
	c := a.Choices[r.IntN(len(a.Choices))]
	x := adapter.Answer{Choice: c.ID}
	if c.Comment && r.IntN(2) == 0 {
		x.Text = new
	}
	if !c.Answers {
		return x
	}
	for i, q := range a.Questions {
		var g adapter.Given
		for p := range q.Options {
			if (q.Many || len(g.Picks) == 0) && r.IntN(2) == 0 {
				g.Picks = append(g.Picks, p)
			}
		}
		if q.Own && r.IntN(3) == 0 {
			g.Text = fmt.Sprint(new, "/", i)
		}
		x.Answers = append(x.Answers, g)
	}
	return x
}

// listener is a driver that writes down what crosses to and from another.
type listener struct {
	adapter.Driver
	panics  bool
	mu      sync.Mutex
	crossed []Crossing
	running int       // calls into the adapter, and goroutines of it
	movedAt time.Time // when something crossed, or the kernel took a step
}

func (l *listener) moved() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.movedAt = time.Now()
}

// still is for how long nothing has moved.
func (l *listener) still() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Since(l.movedAt)
}

// last is the process that something crossed to or from last.
func (l *listener) last() (p Process, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.crossed) == 0 {
		return p, false
	}
	return l.crossed[len(l.crossed)-1].Process, true
}

// stuck ends the program: what hangs can't be ended, nor the rest be judged meanwhile.
func (l *listener) stuck() {
	l.mu.Lock() // for good
	r := &Recording{Panics: l.panics, Crossed: l.crossed, Stuck: true}
	debug.SetTraceback("all") // to show what waits for what
	panic(r.keep(r.Judge()))
}

// keep saves r, which err is wrong with, and says how to judge it again.
func (r *Recording) keep(err error) error {
	path, _ := r.Save() // without one there is still err
	return fmt.Errorf("%w\nTo judge it again: go test ./internal/adapter/adaptertest -run TestRecording -recording %s", err, path)
}

func (l *listener) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	to := out.(*effects.Process)
	x := &listened{l: l, process: Process{to.Slot, to.Gen}, out: out, output: p.Output}
	p.Output = x
	run := p.Go
	p.Go = func(do func()) { run(func() { x.runs(do) }) }
	var caps model.Caps
	var err error
	x.runs(func() { x.Instance, caps, err = l.Driver.Attach(p, x) })
	if err != nil {
		return nil, caps, err
	}
	return x, caps, nil
}

// listened is an instance, and the stream and the output it has.
type listened struct {
	adapter.Instance
	l       *listener
	process Process
	out     adapter.Stream
	output  io.Reader

	// l.mu guards these.
	emitting int
	read     int
}

// crosses writes c down, and returns where.
func (x *listened) crosses(c Crossing) int {
	x.l.mu.Lock()
	defer x.l.mu.Unlock()
	c.Process, x.l.movedAt = x.process, time.Now()
	x.l.crossed = append(x.l.crossed, c)
	return len(x.l.crossed) - 1
}

func (x *listened) Submit(c adapter.Command) {
	at, start := x.crosses(Crossing{Command: &c, Took: -1}), time.Now()
	defer func() { // also if it panics
		x.l.mu.Lock()
		defer x.l.mu.Unlock()
		x.l.crossed[at].Took = time.Since(start)
	}()
	x.runs(func() { x.Instance.Submit(c) })
}

// runs has do run as the adapter's, and writes down a panic of it, which goes on.
func (x *listened) runs(do func()) {
	count := func(n int) {
		x.l.mu.Lock()
		defer x.l.mu.Unlock()
		x.l.running += n
	}
	count(1)
	defer func() {
		count(-1)
		if bug := recover(); bug != nil {
			x.crosses(Crossing{Broke: fmt.Sprintf("%v\n%s", bug, debug.Stack())})
			panic(bug)
		}
	}()
	do()
}

func (x *listened) Emit(ev adapter.Event) {
	x.l.mu.Lock()
	x.emitting++
	x.l.movedAt = time.Now()
	at, before := len(x.l.crossed), x.read
	x.l.crossed = append(x.l.crossed, Crossing{Process: x.process, Event: &ev, Amid: x.emitting > 1})
	x.l.mu.Unlock()
	x.out.Emit(ev)
	x.l.mu.Lock()
	defer x.l.mu.Unlock()
	x.emitting--
	x.l.crossed[at].Ahead = x.read - before
}

func (x *listened) Close() {
	x.runs(x.Instance.Close)
	x.crosses(Crossing{})
}

func (x *listened) Read(b []byte) (int, error) {
	n, err := x.output.Read(b)
	x.l.mu.Lock()
	defer x.l.mu.Unlock()
	x.read += n
	return n, err
}

// Test has a chat, and fails if anything went wrong. It keeps the recording of one that did.
func Test(t *testing.T, seed uint64, a Agent) *Recording {
	t.Helper()
	r := Chat(seed, a)
	if err := r.Judge(); err != nil {
		t.Error(r.keep(err))
	}
	return r
}

// Outcomes counts how often each command had each outcome in the chats of t that count is given, and fails t if one of
// these never came: chats in which little happens prove nothing. Until then it lacks some, as those are up to chance. A
// short test may have too few.
func Outcomes(t *testing.T, want ...string) (count func(*Recording), lacks func() bool) {
	var mu sync.Mutex
	outcomes := map[string]int{}
	missing := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.DeleteFunc(slices.Clone(want), func(x string) bool { return testing.Short() || outcomes[x] > 0 })
	}
	t.Cleanup(func() {
		if x := missing(); len(x) > 0 && !t.Failed() {
			t.Errorf("no %v in any chat, only %v", x, outcomes)
		}
	})
	count = func(r *Recording) {
		mu.Lock()
		defer mu.Unlock()
		asked := map[model.EffectID]adapter.Do{}
		for _, c := range r.Crossed {
			if c.Command != nil {
				asked[c.Command.ID] = c.Command.Do
			} else if c.Event != nil && c.Event.Command != 0 {
				outcomes[strings.ReplaceAll(fmt.Sprintf("%T %T", asked[c.Event.Command], c.Event.Says), "adapter.", "")]++
			}
		}
	}
	return count, func() bool { return len(missing()) > 0 }
}
