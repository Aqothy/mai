package adaptertest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

const (
	// maxSubmit is far more than an adapter needs to queue a command, on however busy a computer.
	maxSubmit = time.Second
	// maxAhead is about what a pipe holds. An adapter that reads on while Emit blocks keeps the flood itself,
	// and its agent never slows down.
	maxAhead = 64 << 10
	// tail is how much of a recording a failure shows.
	tail = 12
)

// process is what one process's adapter has said, as the contract has it.
type process struct {
	asked    map[model.EffectID]adapter.Command // those without an outcome yet
	sessions map[model.ParticipantID]*session
	closed   bool
	last     []Crossing
}

type session struct {
	name     string
	turn     string             // the one that runs
	requests map[string]request // by name, the last that had it
	items    map[string]adapter.ItemUpsert
}

type request struct {
	turn string
	open bool
}

// used is the turns and items a session's agent has named, whatever process it ran on.
type used map[[3]string]bool // session, "turn" or "item", name

// Contract checks that each adapter only said what package adapter lets it say.
func (r *Recording) Contract() error {
	procs, names := map[Process]*process{}, used{}
	for _, c := range r.Crossed {
		p := procs[c.Process]
		if p == nil {
			p = &process{asked: map[model.EffectID]adapter.Command{}, sessions: map[model.ParticipantID]*session{}}
			procs[c.Process] = p
		}
		if p.last = append(p.last, c); len(p.last) > tail {
			p.last = p.last[1:]
		}
		if err := p.crosses(c, names); err != nil {
			var story strings.Builder
			for _, c := range p.last {
				fmt.Fprintf(&story, "\n\t%v", c)
			}
			return fmt.Errorf("the adapter %w:%s", err, &story)
		}
	}
	return nil
}

func (p *process) crosses(c Crossing, names used) error {
	switch {
	case c.Command != nil:
		if c.Took < 0 || c.Took > maxSubmit {
			return errors.New("has Submit block")
		}
		switch c.Command.Do.(type) {
		case adapter.Prompt, adapter.Configure, adapter.Rename:
			if p.sessions[c.Command.Session] == nil {
				return errors.New("gets a command for a session that isn't open")
			}
		}
		p.asked[c.Command.ID] = *c.Command
		return nil
	case c.Broke != "":
		return nil
	case c.Event == nil:
		p.closed = true
		return nil
	}
	ev := *c.Event
	switch {
	case p.closed:
		return errors.New("says something after Close")
	case c.Amid:
		return errors.New("says two things at once, so nobody knows which came first")
	case c.Ahead > maxAhead:
		return fmt.Errorf("read %d bytes ahead while maiD was busy", c.Ahead)
	case ev.Command != 0:
		cmd, ok := p.asked[ev.Command]
		if !ok || cmd.Session != ev.Session {
			return fmt.Errorf("answers command %d, which isn't one, or has its outcome", ev.Command)
		}
		delete(p.asked, ev.Command)
		return p.answers(cmd, ev.Says, names)
	}
	s := p.sessions[ev.Session]
	if s == nil {
		return fmt.Errorf("speaks for a session of p%d, which has none", ev.Session)
	}
	return s.says(ev.Says, names)
}

// answers checks x, the outcome of c.
func (p *process) answers(c adapter.Command, x adapter.Says, names used) error {
	s := p.sessions[c.Session]
	_, done := x.(adapter.Done)
	_, failed := x.(adapter.Failed)
	wrong := fmt.Errorf("answers %s with %s", do(c.Do), do(x))
	switch d := c.Do.(type) {
	case adapter.Open:
		if failed {
			return nil
		}
		opened, ok := x.(adapter.SessionOpened)
		if !ok || opened.Session == "" || d.How == adapter.OpenNew && !opened.New || d.How == adapter.OpenResume && !opened.New && opened.Session != d.Session {
			return wrong
		}
		p.sessions[c.Session] = &session{name: opened.Session, requests: map[string]request{}, items: map[string]adapter.ItemUpsert{}}
		return nil
	case adapter.Prompt:
		accepted, ok := x.(adapter.InputAccepted)
		if _, rejected := x.(adapter.InputRejected); rejected {
			return nil
		}
		if !ok || s == nil || accepted.Delivery != d.Delivery || accepted.Turn == "" {
			return wrong
		}
		if s.turn == accepted.Turn {
			return nil
		}
		return s.starts(accepted.Turn, names)
	}
	if !done && !failed {
		return wrong
	}
	switch d := c.Do.(type) {
	case adapter.Interrupt:
		if failed && s != nil && s.turn == d.Turn {
			return errors.New("says that the turn to interrupt had ended, but it runs")
		}
	case adapter.Respond:
		if s != nil {
			s.requests[d.Request] = request{}
		}
	case adapter.Release:
		cut := d.Why == model.WhyCut
		if cut && failed {
			return wrong
		}
		if done {
			delete(p.sessions, c.Session)
		}
		if cut {
			maps.DeleteFunc(p.asked, func(id model.EffectID, x adapter.Command) bool { return x.Session == c.Session && id < c.ID })
		}
	case adapter.Configure:
		var has []model.Setting
		switch x := x.(type) {
		case adapter.Done:
			has = x.Settings
		case adapter.Failed:
			has = x.Settings
		}
		if !slices.EqualFunc(d.Settings, has, func(a, b model.Setting) bool { return a.ID == b.ID }) {
			return wrong
		}
	}
	return nil
}

func (s *session) starts(turn string, names used) error {
	name := [3]string{s.name, "turn", turn}
	if s.turn != "" || names[name] {
		return fmt.Errorf("starts turn %q, while %q runs or after one of that name", turn, s.turn)
	}
	s.turn, names[name] = turn, true
	return nil
}

// says checks what a session says by itself.
func (s *session) says(x adapter.Says, names used) error {
	wrong := fmt.Errorf("says %s, which can't be", do(x))
	switch x := x.(type) {
	case adapter.TurnStarted:
		return s.starts(x.Turn, names)
	case adapter.TurnEnded:
		for _, q := range s.requests {
			if q.open && q.turn == x.Turn {
				return errors.New("ends a turn before its requests")
			}
		}
		if s.turn != x.Turn || x.Turn == "" {
			return wrong
		}
		s.turn = ""
	case adapter.ItemUpsert:
		was, known := s.items[x.Item]
		name := [3]string{s.name, "item", x.Item}
		if known && (was.Turn != x.Turn || was.Kind != x.Kind) || !known && names[name] {
			return wrong
		}
		if known && was.Status != model.ItemRunning && (was.Status == model.ItemHidden || x.Status != model.ItemHidden) {
			return wrong
		}
		notice := x.Kind == model.ItemNotice
		if !names[[3]string{s.name, "turn", x.Turn}] && (x.Turn != "" || !notice) || notice != (x.Notice.Text != "") || notice && (x.Fields != "" || x.Status == model.ItemFailed) {
			return wrong
		}
		s.items[x.Item], names[name] = x, true
	case adapter.ItemAppend:
		if it, known := s.items[x.Item]; !known || it.Status != model.ItemRunning || it.Kind == model.ItemNotice {
			return wrong
		}
		if !utf8.ValidString(x.Text) {
			return fmt.Errorf("cuts a character: %q", x.Text)
		}
	case adapter.RequestOpened:
		if s.requests[x.Request].open || x.Turn != "" && x.Turn != s.turn {
			return wrong
		}
		s.requests[x.Request] = request{x.Turn, true}
	case adapter.RequestClosed:
		if _, known := s.requests[x.Request]; !known {
			return wrong
		}
		s.requests[x.Request] = request{}
	case adapter.ConfigChanged, adapter.Title:
	default:
		return fmt.Errorf("says %s of no command", do(x))
	}
	return nil
}
