package adapter

import (
	"errors"
	"log"
	"runtime/debug"
	"sync"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Contained is d with its bugs contained: code of it that panics ends the process it ran for, as if the agent
// had crashed, and nothing else.
func Contained(d Driver) Driver { return contained{d} }

type contained struct{ Driver }

func (c contained) Describe(settings string) (how Descriptor) {
	defer caught(func() { how = Descriptor{} }) // which can't start
	return c.Driver.Describe(settings)
}

func (c contained) Attach(p Process, out Stream) (Instance, model.Caps, error) {
	x := &containedInstance{broken: make(chan struct{})}
	x.fail = sync.OnceFunc(func() {
		close(x.broken)
		_ = p.Input.Close() // the agent is gone already, if it fails
	})
	p.Go = func(do func()) {
		go func() {
			defer caught(x.fail)
			do()
		}()
	}
	var caps model.Caps
	var err error
	if !x.finishes(func() { x.Instance, caps, err = c.Driver.Attach(p, out) }) {
		return nil, model.Caps{}, errors.New("its adapter has a bug")
	}
	if err != nil {
		return nil, model.Caps{}, err
	}
	return x, caps, nil
}

type containedInstance struct {
	Instance
	broken chan struct{} // closed by fail
	fail   func()
}

func (x *containedInstance) Submit(c Command) {
	select {
	case <-x.broken: // each would wait for a lock, if it left one behind
	default:
		x.finishes(func() { x.Instance.Submit(c) })
	}
}

func (x *containedInstance) Close() { x.finishes(func() { x.Instance.Close() }) }

// finishes reports whether do returned. It doesn't wait for one that may wait for what a bug ended, or for a lock
// that it left behind.
func (x *containedInstance) finishes(do func()) bool {
	done := make(chan struct{})
	go func() {
		defer caught(x.fail)
		do()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-x.broken:
		return false
	}
}

func caught(then func()) {
	if bug := recover(); bug != nil {
		log.Printf("a bug in an adapter ends its agent: %v\n%s", bug, debug.Stack())
		then()
	}
}
