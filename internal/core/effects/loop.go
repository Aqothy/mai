package effects

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Loop steps the kernel. The goroutine in Run owns the state and calls the functions below, so they
// must neither block for long nor keep the state.
type Loop struct {
	// Record is told of every input the kernel stepped, with the state after it, and why the step
	// failed if it did (kernel.State.Contained).
	Record func(in model.Input, s *kernel.State, err error)
	// Commit makes a step durable. Nothing of the step is seen outside before it returns.
	Commit func(s *kernel.State, b model.Batch)
	// Publish shows a step's changes.
	Publish func(s *kernel.State, b model.Batch)
	// Check is what every step has to pass before it is committed: the kernel's self-checks.
	Check func(s *kernel.State, b model.Batch) error

	state  *kernel.State
	host   *Memory
	agents Agents
	procs  map[int]*Process // the last started on each slot
	alarm  *time.Timer      // goes off when the kernel asked to be woken

	mu       sync.Mutex // guards what is below, and each Process's said
	more     sync.Cond  // there is something to take, or the loop ended
	room     sync.Cond  // a queue that was full no longer is, or the loop ended
	commands []input
	tick     bool
	turns    []*Process // those that said something, by whose turn it is
	ended    bool
}

// Agents starts and ends the agents' processes. No method may block.
type Agents interface {
	// Start starts the process p stands for, one of in's.
	Start(in model.Instance, p *Process)
	// Kill ends slot's process of generation gen whatever it does, and Stop lets it finish first.
	// Neither does anything to one that is gone.
	Kill(slot int, gen model.Gen)
	Stop(slot int, gen model.Gen)
}

// Process is one agent process as the loop hears of it: Started unless it couldn't start, then what
// it says, and Exited once its adapter is closed.
type Process struct {
	Slot   int
	Gen    model.Gen
	Folder string // to start it in; "" is none in particular

	loop  *Loop
	said  []input
	agent adapter.Instance // the loop's goroutine's
}

// input is one thing the loop is to take.
type input struct {
	in    model.Input
	msg   adapter.Message    // of a command
	reply chan<- model.Reply // of a command
	from  *Process
	ev    adapter.Event    // IEvent
	agent adapter.Instance // IProcStarted
}

// maxSaid is how many events of one process wait for the kernel before the process does.
const maxSaid = 256

// New makes a loop over s, which is the loop's until Run returns.
func New(s *kernel.State, agents Agents) *Loop {
	l := &Loop{
		Record:  func(model.Input, *kernel.State, error) {},
		Commit:  func(*kernel.State, model.Batch) {},
		Publish: func(*kernel.State, model.Batch) {},
		Check:   (*kernel.State).Asserts,
		state:   s,
		host:    NewMemory(),
		agents:  agents,
		procs:   map[int]*Process{},
	}
	l.more.L, l.room.L = &l.mu, &l.mu
	l.alarm = time.AfterFunc(time.Hour, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.tick = true
		l.more.Signal()
	})
	l.alarm.Stop()
	return l
}

// Command has the kernel take in, a client's command, before anything agents said. msg is the message
// it sends, if it sends one. The reply comes once the step is committed and published; the channel is
// closed without one if the loop ends first. A client's commands are taken in the order of the calls.
func (l *Loop) Command(in model.Input, msg adapter.Message) <-chan model.Reply {
	in.Kind = model.ICommand
	reply := make(chan model.Reply, 1)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended {
		close(reply)
		return reply
	}
	l.commands = append(l.commands, input{in: in, msg: msg, reply: reply})
	l.more.Signal()
	return reply
}

// Started says the process is up: agent takes its commands.
func (p *Process) Started(agent adapter.Instance, caps model.Caps) {
	p.say(input{in: model.Input{Kind: model.IProcStarted, Caps: caps}, agent: agent}, false)
}

// Emit is adapter.Stream's: it blocks while the process has too much waiting.
func (p *Process) Emit(ev adapter.Event) {
	p.say(input{in: model.Input{Kind: model.IEvent}, ev: ev}, true)
}

// Exited says the process is gone, or didn't start, and what a person is told of that if nobody asked for its
// end. It is the last thing said.
func (p *Process) Exited(why string) {
	p.say(input{in: model.Input{Kind: model.IProcExited, Text: why}}, false)
}

func (p *Process) say(x input, wait bool) {
	l := p.loop
	x.from, x.in.Slot, x.in.Gen = p, p.Slot, p.Gen
	l.mu.Lock()
	defer l.mu.Unlock()
	for wait && len(p.said) >= maxSaid && !l.ended {
		l.room.Wait()
	}
	if l.ended {
		return
	}
	if len(p.said) == 0 {
		l.turns = append(l.turns, p)
	}
	p.said = append(p.said, x)
	l.more.Signal()
}

// Run takes inputs until ctx ends, or the kernel can't go on (kernel.ErrStop).
func (l *Loop) Run(ctx context.Context) error {
	defer l.alarm.Stop()
	defer l.end()
	defer context.AfterFunc(ctx, l.end)()
	for ctx.Err() == nil {
		x, ok := l.next()
		if !ok {
			break
		}
		if err := l.take(x); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (l *Loop) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = true
	for _, x := range l.commands {
		close(x.reply)
	}
	l.commands = nil
	l.more.Broadcast()
	l.room.Broadcast()
}

// next waits for the input to take next: a command, the clock, or what the agents said, one of each
// process in turn.
func (l *Loop) next() (x input, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for !l.ended && len(l.commands) == 0 && !l.tick && len(l.turns) == 0 {
		l.more.Wait()
	}
	switch {
	case l.ended:
		return x, false
	case len(l.commands) > 0:
		x = pop(&l.commands)
	case l.tick:
		l.tick = false
		x.in.Kind = model.ITick
	default:
		p := l.turns[0]
		l.turns = l.turns[1:]
		if len(p.said) >= maxSaid {
			l.room.Broadcast()
		}
		x = pop(&p.said)
		if len(p.said) > 0 {
			l.turns = append(l.turns, p)
		}
	}
	return x, true
}

// pop takes the first of q, and lets go of what it says.
func pop(q *[]input) input {
	x := (*q)[0]
	(*q)[0] = input{}
	*q = (*q)[1:]
	return x
}

// take steps the kernel on x, and does what comes of it.
func (l *Loop) take(x input) error {
	in := x.in
	switch in.Kind {
	case model.ICommand:
		defer close(x.reply)
	case model.IProcStarted:
		x.from.agent = x.agent
	case model.IEvent:
		var ok bool
		if in, ok = Event(l.host, l.state, in.Slot, in.Gen, x.ev); !ok {
			return nil
		}
	}
	in.At = time.Now().UnixMilli()
	b, err := l.state.Contained(in, l.Check)
	l.Record(in, l.state, err)
	if errors.Is(err, kernel.ErrStop) {
		return err
	}
	switch in.Kind {
	case model.ICommand:
		// Whichever command it is, the message is the one of a person that the step made.
		for _, c := range b.Changes {
			if d := model.DeliveryID(c.Key); c.Row == model.RowDelivery && l.state.Deliveries[d].Kind == model.DPerson {
				l.host.Keep(d, x.msg)
			}
		}
	case model.IEvent:
		if err == nil {
			l.host.Took(in)
		}
	}
	l.Commit(l.state, b)
	l.Publish(l.state, b)
	for _, r := range b.Replies {
		x.reply <- r
	}
	for _, e := range b.Effects {
		l.release(e)
	}
	if b.Wake != 0 { // else one still set wakes the kernel for nothing
		l.alarm.Reset(time.Duration(b.Wake-in.At) * time.Millisecond)
	}
	return nil
}

func (l *Loop) release(e model.Effect) {
	switch e.Kind {
	case model.EStart:
		p, row := &Process{Slot: e.Slot, Gen: e.Gen, loop: l}, l.state.Procs[e.Slot]
		if row.Project != model.NoProject {
			p.Folder = l.state.Projects[row.Project].Path
		}
		l.procs[e.Slot] = p
		l.agents.Start(l.state.Instances[row.Instance], p)
	case model.EKill:
		l.agents.Kill(e.Slot, e.Gen)
	case model.EStop:
		l.agents.Stop(e.Slot, e.Gen)
	default:
		l.procs[e.Slot].agent.Submit(Command(l.host, l.state, e))
	}
}
