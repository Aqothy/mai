package check

import (
	"errors"
	"fmt"
	"slices"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Followed is a run that really happened, given again to the kernel as its loop recorded it, and judged as the
// checker's own are. What its agents said is what its world does. Whether that is so is for those to compare who
// have the agents' own word (Rest, adapter/adaptertest).
type Followed struct {
	c Config
	n *Node
	// Per message: how often maiD heard that its agent has it, and how often it was left not knowing.
	heard, unknown []int
	carried        map[model.DeliveryID][]model.TurnID // the turns that went with it
}

// Follow starts at s, with agents that can do what caps says.
func Follow(s *k.State, caps model.Caps) *Followed {
	return &Followed{
		c: Config{IdleAfter: s.IdleAfter, WarmMax: s.WarmMax, MaxDepth: s.MaxDepth, MaxRunning: s.MaxRunning,
			Steer: caps.Steer, Fork: caps.Fork, NoResume: !caps.Resumable, Budget: Budget{Free: 1}, followed: true},
		n: starting(s.Clone()), carried: map[model.DeliveryID][]model.TurnID{},
	}
}

// State is the kernel's, after the last step.
func (f *Followed) State() *k.State { return &f.n.K.State }

// Title is the name that p's session has, as far as maiD heard.
func (f *Followed) Title(p model.ParticipantID) string { return f.n.Parts[p].Rec.Title }

// Step gives the kernel its next input, which failed its self-checks if fault, and commits what comes of it.
func (f *Followed) Step(in model.Input, fault bool) (model.Batch, error) {
	n := f.n
	switch in.Kind {
	case model.IProcExited:
		n.die(&f.c, in.Slot)
	case model.IEvent:
		f.said(&in, fault)
	}
	if err := n.step(&f.c, in, fault); err != nil {
		return model.Batch{}, err
	}
	if in.Kind == model.IEvent && in.Ev == model.EvOpened && !fault {
		for _, st := range in.Settings {
			if w := n.PK.Parts[in.Part].want(st.ID); *w == (want{}) {
				w.Value = st.Value // nobody chose: its agent's default
			}
		}
	}
	b := n.Pending[0]
	if err := commit(n); err != nil {
		return b, err
	}
	for s := range n.Slots {
		for _, e := range n.Slots[s].ToWorld {
			x, err := n.hears(&f.c, e)
			if err != nil {
				return b, err
			}
			if e.Kind == model.EPrompt {
				f.carried[e.Delivery] = x.Missed
			}
		}
		n.Slots[s].ToWorld = nil
	}
	return b, invariants(&f.c, n)
}

// followedStep is kernelStep with no more than the daemon's own checks. The rest is about the kernel alone,
// which the walks show, and would make a long chat's text cost the square of its length.
func followedStep(old *kstate, in model.Input, fault bool) (*kstate, model.Batch, []model.ThreadID, error) {
	s := old.Clone()
	var cut []model.ThreadID
	b, err := model.Batch{}, error(nil)
	if fault {
		cut = losesTrack(old, in)
		if b, err = failing(&s, in); errors.Is(err, errFault) && !errors.Is(err, k.ErrStop) {
			err = nil
		}
	} else {
		b, err = s.Contained(in, (*k.State).Asserts)
	}
	return &kstate{State: s, wake: b.Wake}, b, cut, err
}

// said has the world do what one of its agents says it did.
func (f *Followed) said(in *model.Input, fault bool) {
	n, p := f.n, in.Part
	w, s := &n.Parts[p], &n.K.State
	var e model.Effect // the one it answers
	if i := slices.IndexFunc(s.Inflight, func(e model.Effect) bool { return e.ID == in.Effect }); i >= 0 && in.Effect != 0 {
		e = s.Inflight[i]
	}
	sets := func() {
		for _, st := range in.Settings {
			w.Settings = setSetting(w.Settings, st)
		}
	}
	switch in.Ev {
	case model.EvOpened:
		if in.New {
			if w.Made {
				w.LostAt = len(s.Threads[s.Parts[p].Thread].Log)
			}
			w.Ctx, w.Rec.Title = nil, ""
		}
		if in.New || e.Origin.Kind != model.OriginNew {
			w.Key++
		}
		if e.Origin.Kind == model.OriginFork {
			n.forks(p, e.Origin)
		}
		w.sessW, w.Made = sessW{Open: true}, true
		sets()
		in.Text = sessionName(p, w.Key) // the world's names, for the agent's own
		for _, d := range e.Asks {
			switch said(e, *in, d) {
			case model.HasIt:
				if !n.has(p, d) {
					f.takes(p, d)
				}
				if !fault {
					*at(&f.heard, d)++
				}
			case model.HasUnknown:
				*at(&f.unknown, d)++
			}
		}
	case model.EvAccepted:
		w.Turn = in.Turn
		f.takes(p, in.Delivery)
		if !fault {
			*at(&f.heard, in.Delivery)++
		}
		*at(&n.Had, in.Turn) = int8(len(w.Ctx))
	case model.EvTurnStarted:
		w.Turn, w.Rec = in.Turn, recW{Turn: in.Turn, Self: true, Title: w.Rec.Title}
		*at(&n.Had, in.Turn) = int8(len(w.Ctx))
	case model.EvTurnEnded:
		w.Turn, w.Rec.Done = 0, true
	case model.EvItem:
		w.Tasks = slices.DeleteFunc(slices.Clone(w.Tasks), func(t taskW) bool { return t.Item == in.Item })
		if in.ItemKind == model.ItemTask && in.Status == model.ItemRunning {
			push(&w.Tasks, taskW{Item: in.Item, Serves: true}) // as far as anyone can tell
		}
	case model.EvRequest:
		push(&w.Reqs, reqW{in.Request, in.Turn})
	case model.EvRequestClosed:
		w.closes(in.Request)
	case model.EvConfig:
		sets()
	case model.EvTitle:
		w.Rec.Title = in.Text
	case model.EvDone, model.EvFailed:
		switch e.Kind {
		case model.EConfigure:
			sets()
		case model.ERespond:
			w.closes(e.Request)
		case model.ETitle:
			if in.Ev == model.EvDone {
				w.Rec.Title = e.Text
			}
		case model.ERelease:
			if in.Ev == model.EvDone {
				w.sessW = sessW{}
			}
		}
	}
}

// takes has p's agent read message d, with the turns that went with it.
func (f *Followed) takes(p model.ParticipantID, d model.DeliveryID) {
	w, dl := &f.n.Parts[p], &f.n.Deliveries[d]
	w.Ctx = append(slices.Clip(w.Ctx), f.carried[d]...)
	dl.Taken++
	dl.Key = w.Key
}

// Rest checks what must be so once nothing moves. reached says how often the agents themselves have each message.
func (f *Followed) Rest(reached func(model.DeliveryID) int) error {
	n := f.n
	for i := 1; i < len(n.Deliveries); i++ {
		d, unknown := model.DeliveryID(i), *at(&f.unknown, i)
		if n.PK.Deliveries[d].Unsure {
			unknown++ // no session has opened since that could say
		}
		got, heard := reached(d), *at(&f.heard, i)
		if got < heard || got > heard+unknown {
			return fmt.Errorf("d%d reached its agent %d times, but maiD heard of %d, and can't tell of %d", d, got, heard, unknown)
		}
	}
	return goals(&f.c, n)
}
