package kernel

import (
	"errors"
	"fmt"

	"github.com/Aqothy/maiD/internal/core/model"
)

// ErrStop is part of the error of a failure Contained can't contain: the daemon stops, and its
// restart is the cure.
var ErrStop = errors.New("the kernel can't go on")

// Contained steps in and runs check on the result, as the daemon runs its self-checks
// (State.Asserts) before every commit. If the step panics or check fails, it is undone, and the
// error says why. What was only asked of maiD then fails, and changes nothing. The rest did happen,
// so maiD has lost track of the threads the step changed: they are cut, as if their agents had
// crashed, and it is taken again. An event is then one of a cut session, so it changes nothing.
func (s *State) Contained(in model.Input, check func(s *State, b model.Batch) error) (model.Batch, error) {
	b, changed, bug := s.try(in, nil, check)
	if bug == nil {
		return b, nil
	}
	switch in.Kind {
	case model.ICommand:
		in.Cmd, changed = refused, nil
	case model.IAgent, model.IView:
		in.Kind, changed = dropped, nil
	}
	b, _, err := s.try(in, changed, check)
	if err != nil {
		return model.Batch{}, errors.Join(ErrStop, bug, err)
	}
	return b, bug
}

// What is left of an input that failed: a command to answer, or nothing.
const (
	refused model.CKind = 255
	dropped model.IKind = 255
)

// try steps in, with the threads given cut first, and undoes the step if it fails. It returns the
// threads the step changed.
func (s *State) try(in model.Input, cut []model.ThreadID, check func(s *State, b model.Batch) error) (b model.Batch, changed []model.ThreadID, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kernel panic: %v", r)
		}
		if err != nil {
			for _, t := range s.dirty.changed {
				changed = insert(changed, model.ThreadID(t))
			}
			s.rollback(&s.undo)
		}
	}()
	b = s.step(in, false, cut)
	return b, nil, check(s, b)
}

// cut ends what runs in t by the crash rule, though its agents didn't crash: maiD lost track of
// them. A process that serves t alone is ended too. On one that others share, only t's session is
// (reconcilePart), and nothing it says is taken anymore.
func (s *State) cut(t model.ThreadID, restart bool) {
	for _, p := range s.Threads[t].Parts {
		had := s.Parts[p].Session != model.SNone
		if s.lose(p, restart) {
			s.openFailed(p) // or what waits would run into the same bug again, perhaps forever
		}
		s.dropInflight(func(e model.Effect) bool { return e.Part == p })
		if had {
			s.part(p).Session = model.SCut
		}
		if s.perSession(p) {
			s.kill(s.Parts[p].Slot)
		}
	}
}
