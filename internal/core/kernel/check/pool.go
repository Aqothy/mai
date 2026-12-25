package check

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Task is one thing to run: a scope, or a block of random walks.
type Task struct {
	Scope     int // in Scopes
	Walks     int // how many, if it is walks
	Seed      uint64
	MaxStates int
	Mutant    int // kernel/mutate's
}

type Answer struct {
	Result
	Saw     []string // walks: the kinds of input and effect they met
	Differs []bool   // kernel/mutate's
}

func (t Task) Do() (a Answer) {
	if t.Walks == 0 {
		c := Scopes()[t.Scope]
		c.MaxStates = t.MaxStates
		a.Result = Run(c)
		return a
	}
	saw := map[any]bool{}
	for i := range uint64(t.Walks) {
		r := rand.New(rand.NewPCG(t.Seed, i))
		c := Swarm(r.IntN)
		c.Saw = func(in model.Input, b model.Batch) { note(saw, in, b) }
		if a.Result = Walk(c, r.IntN); a.Violation != "" {
			a.Violation = fmt.Sprintf("seed %d, walk %d, %s: %s", t.Seed, i, c.Name, a.Violation)
			break
		}
	}
	for k := range saw {
		a.Saw = append(a.Saw, kindName(k))
	}
	return a
}

type answered struct {
	cmd model.CKind
	as  model.Result
}

func note(saw map[any]bool, in model.Input, b model.Batch) {
	saw[in.Kind] = true
	switch in.Kind {
	case model.ICommand:
		saw[answered{in.Cmd, b.Replies[0].Result}] = true
	case model.IEvent:
		saw[in.Ev] = true
	}
	for _, e := range b.Effects {
		saw[e.Kind] = true
	}
}

func kindName(k any) string { return fmt.Sprintf("%T %v", k, k) }

// Pool runs tasks at once, one per core, each in a process of its own: in one process, they
// would spend 40% of their time waiting for each other on its heap's lock.
type Pool struct {
	command func() *exec.Cmd
	idle    chan *worker
}

type worker struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *json.Decoder
}

// Workers returns the worker process count for a pool: GOMAXPROCS when set explicitly,
// otherwise half the machine's cores so raw `go test` runs leave headroom for other work.
func Workers() int {
	n := runtime.GOMAXPROCS(0)
	if os.Getenv("GOMAXPROCS") != "" {
		return n
	}
	return min(n, max(1, (runtime.NumCPU()+1)/2))
}

// NewPool makes a pool whose processes are command's, which call Work. They end with this one.
func NewPool(command func() *exec.Cmd) *Pool {
	p := &Pool{command, make(chan *worker, Workers())}
	for range cap(p.idle) {
		p.idle <- nil
	}
	return p
}

// Do has a process do t. It fails if the process ends, which a mutant can cause.
func (p *Pool) Do(t Task) (a Answer, err error) {
	w := <-p.idle
	defer func() { p.idle <- w }()
	if w == nil {
		w = &worker{cmd: p.command()}
		var out io.Reader
		if w.in, err = w.cmd.StdinPipe(); err == nil {
			out, err = w.cmd.StdoutPipe()
		}
		if err == nil {
			err = w.cmd.Start()
		}
		if err != nil {
			w = nil
			return a, err
		}
		w.out = json.NewDecoder(out)
	}
	if err = json.NewEncoder(w.in).Encode(t); err == nil {
		err = w.out.Decode(&a)
	}
	if err != nil {
		_ = w.cmd.Process.Kill()
		err = fmt.Errorf("%w: %v", err, w.cmd.Wait())
		w = nil
	}
	return a, err
}

// Close ends every started worker process and waits for it, so child CPU time is accounted
// cleanly on exit.
func (p *Pool) Close() {
	for range cap(p.idle) {
		if w := <-p.idle; w != nil {
			_ = w.in.Close()
			_ = w.cmd.Wait()
		}
	}
}

// Work does the tasks a Pool sends this process.
func Work(do func(Task) Answer) {
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(-1) // little of what a search allocates stays, so it is collected only near this
	debug.SetMemoryLimit(256 << 20)
	out := json.NewEncoder(os.Stdout)
	for in := json.NewDecoder(os.Stdin); ; {
		var t Task
		if in.Decode(&t) != nil || out.Encode(do(t)) != nil {
			return
		}
	}
}
