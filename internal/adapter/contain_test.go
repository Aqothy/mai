package adapter_test

import (
	"io"
	"log"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard) // the bugs below
	os.Exit(m.Run())
}

type driver func(adapter.Process) adapter.Instance

func (driver) Describe(string) adapter.Descriptor { panic("describe") }
func (d driver) Attach(p adapter.Process, _ adapter.Stream) (adapter.Instance, model.Caps, error) {
	return d(p), model.Caps{}, nil
}

type instance struct{ submit, close func() }

func (i instance) Submit(adapter.Command) { i.submit() }
func (i instance) Close()                 { i.close() }

// stdin is one whose closing ends its process. A second time panics.
type stdin struct {
	io.Writer
	closed chan struct{}
}

func (s stdin) Close() error {
	close(s.closed)
	return nil
}

// Wherever an adapter panics, its process is ended, once, and nobody waits for what the bug left undone.
func TestContained(t *testing.T) {
	nothing, bug, forever := func() {}, func() { panic("a bug") }, func() { select {} }
	for name, d := range map[string]driver{
		"in Attach": func(adapter.Process) adapter.Instance { panic("a bug") },
		"in what Attach waits for": func(p adapter.Process) adapter.Instance {
			p.Go(bug)
			forever()
			return nil
		},
		"in Submit": func(adapter.Process) adapter.Instance { return instance{bug, nothing} },
		"in Close":  func(adapter.Process) adapter.Instance { return instance{nothing, bug} },
		"in what Close waits for": func(p adapter.Process) adapter.Instance {
			return instance{nothing, func() {
				p.Go(bug)
				forever()
			}}
		},
		"in many places": func(p adapter.Process) adapter.Instance {
			for range 50 {
				p.Go(func() {
					p.Go(bug)
					bug()
				})
			}
			return instance{bug, bug}
		},
		"with a lock that Submit waits for": func(p adapter.Process) adapter.Instance {
			var mu sync.Mutex
			mu.Lock()
			return instance{func() {
				p.Go(bug)
				mu.Lock()
			}, mu.Lock}
		},
		"and there is no instance": func(adapter.Process) adapter.Instance { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in, done := stdin{closed: make(chan struct{})}, make(chan struct{})
			go func() {
				defer close(done)
				d := adapter.Contained(d)
				if how := d.Describe(""); how.Command != "" {
					t.Errorf("it is started by %v", how)
				}
				if i, _, err := d.Attach(adapter.Process{Input: in}, nil); err == nil {
					i.Submit(adapter.Command{})
					i.Submit(adapter.Command{})
					i.Close()
				}
			}()
			for what, c := range map[string]chan struct{}{"it waits forever": done, "its process goes on": in.closed} {
				select {
				case <-c:
				case <-time.After(10 * time.Second):
					t.Error(what)
				}
			}
		})
	}
}
