package sim

import (
	"encoding/gob"
	"io"
	"sync"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/effects"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Driver is the agent's adapter. Its protocol is the contract's own types, in gob.
type Driver struct {
	Buggy func() bool // asked at any moment whether the adapter is to panic there
}

func (Driver) Describe(string) adapter.Descriptor { return adapter.Descriptor{} }

func (d Driver) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	i := &instance{Driver: d, over: make(chan struct{})}
	i.more.L = &i.mu
	from, to := gob.NewDecoder(p.Output), gob.NewEncoder(p.Input)
	var caps model.Caps
	d.trips()
	if err := from.Decode(&caps); err != nil {
		return nil, caps, err
	}
	p.Go(func() {
		defer close(i.over)
		for {
			var ev adapter.Event
			if from.Decode(&ev) != nil {
				return
			}
			d.trips()
			out.Emit(ev)
		}
	})
	p.Go(func() {
		for {
			c, ok := i.next()
			if !ok || to.Encode(c) != nil {
				return
			}
			d.trips()
		}
	})
	return i, caps, nil
}

func (d Driver) trips() {
	if d.Buggy != nil && d.Buggy() {
		panic("a bug in the made-up adapter")
	}
}

type instance struct {
	Driver
	over chan struct{} // closed when the agent has said its last

	mu     sync.Mutex
	more   sync.Cond
	todo   []adapter.Command
	closed bool
}

func (i *instance) Submit(c adapter.Command) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.trips()
	i.todo = append(i.todo, c)
	i.more.Signal()
}

func (i *instance) next() (c adapter.Command, ok bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for len(i.todo) == 0 && !i.closed {
		i.more.Wait()
	}
	if i.closed {
		return c, false
	}
	c = i.todo[0]
	i.todo = i.todo[1:]
	return c, true
}

func (i *instance) Close() {
	<-i.over
	i.mu.Lock()
	defer i.mu.Unlock()
	i.closed = true
	i.more.Signal()
	i.trips()
}

// Supervisor runs the agent's processes, which are goroutines, as the daemon's runs real ones.
type Supervisor struct {
	agent  *Agent
	driver adapter.Driver

	mu      sync.Mutex
	closed  bool
	procs   map[int]*effects.Process
	ends    map[*effects.Process]func()
	running sync.WaitGroup
}

func (a *Agent) Run(d adapter.Driver) *Supervisor {
	return &Supervisor{agent: a, driver: adapter.Contained(d), procs: map[int]*effects.Process{}, ends: map[*effects.Process]func(){}}
}

func (s *Supervisor) Start(in model.Instance, p *effects.Process) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		p.Exited()
		return
	}
	stdin, input := io.Pipe()
	output, stdout := io.Pipe()
	end := func() {
		stdin.Close()
		stdout.Close()
	}
	s.procs[p.Slot], s.ends[p] = p, end
	s.running.Go(func() {
		defer p.Exited()
		var program sync.WaitGroup
		program.Go(func() {
			defer end()
			s.agent.run(in, stdin, stdout)
		})
		i, caps, err := s.driver.Attach(adapter.Process{Input: pipe{input, end}, Output: output}, p)
		if err != nil {
			end()
		} else {
			p.Started(i, caps)
		}
		program.Wait()
		if err == nil {
			i.Close()
		}
	})
}

// pipe is a stdin that ends its process when it is closed.
type pipe struct {
	io.Writer
	end func()
}

func (p pipe) Close() error {
	p.end()
	return nil
}

func (s *Supervisor) Kill(slot int, gen model.Gen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.procs[slot]; p.Gen == gen {
		s.ends[p]()
	}
}

func (s *Supervisor) Stop(slot int, gen model.Gen) { s.Kill(slot, gen) }

func (s *Supervisor) Close() {
	s.mu.Lock()
	s.closed = true
	for _, end := range s.ends {
		end()
	}
	s.mu.Unlock()
	s.running.Wait()
}
