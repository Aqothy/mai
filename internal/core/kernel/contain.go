package kernel

import (
	"fmt"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Contained steps in and runs check on the result, as the daemon runs its self-checks
// (State.Asserts) before every commit. If the step panics or check fails, it is undone, and
// taken again with the threads it changed frozen: what in reports still happened, and
// everything else carries on. If that fails too, the threads are frozen and in is dropped.
//
// The error is the first failure. With an empty batch, freezing can't contain it (no thread
// changed, a command fails still, or a process's end can't be taken): the daemon then stops, and
// its restart is the cure.
func (s *State) Contained(in model.Input, check func(s *State, b model.Batch) error) (model.Batch, error) {
	var freeze []model.ThreadID
	var first error
	for {
		b, changed, err := s.try(in, freeze)
		if err == nil {
			err = check(s, b)
		}
		if err == nil {
			return b, first
		}
		s.rollback(&s.undo)
		if first == nil {
			first = err
		}
		n := len(freeze)
		for _, t := range changed {
			// A thread the step made is gone with it.
			if t := model.ThreadID(t); inRange(s.Threads, t) && s.Threads[t].Exists && !slices.Contains(freeze, t) {
				freeze = append(freeze, t)
			}
		}
		if len(freeze) > n {
			continue
		}
		if n == 0 || in.Kind != model.IEvent && in.Kind != model.IAgent {
			return model.Batch{}, first
		}
		in = model.Input{Kind: dropped}
	}
}

// dropped is an input's kind when only the freeze it caused is left of it.
const dropped model.IKind = 255

func (s *State) try(in model.Input, freeze []model.ThreadID) (b model.Batch, changed []int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kernel panic: %v", r)
			changed = s.dirty.changed
		}
	}()
	b, changed = s.step(in, false, freeze)
	return b, changed, nil
}

// freeze stops a thread the plainest way: its work ends as by a Stop, a process of its own is
// ended with it, and nothing else is sent for it until it is rebuilt or deleted. What its
// provider reports is still recorded.
func (s *State) freeze(t model.ThreadID) {
	s.hold(t, model.HoldFrozen)
	s.stopWork(t)
	for _, p := range s.Threads[t].Parts {
		s.undo.ended = append(s.undo.ended, p)
		for _, i := range s.index().items[p] {
			if it := s.Items[i]; it.Status == model.ItemRunning && !runningTask(it) {
				s.item(i).Status = model.ItemFailed // its end won't be taken
			}
		}
		if s.perSession(p) {
			s.kill(s.Parts[p].Slot)
		}
	}
	s.touch(t)
}
