package sim

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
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

// Whatever people ask and agents do, all at once: every command gets one reply, every agent hears what
// was sent, and once nothing moves, nothing is left undone. Also if the kernel has bugs: some steps fail.
func TestLoop(t *testing.T) {
	runs := 400
	if testing.Short() {
		runs = 40
	}
	var failed atomic.Bool
	for range runs {
		seed := rand.Uint64()
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			if failed.Load() {
				return
			}
			synctest.Test(t, func(t *testing.T) { chat(t, seed) })
			if t.Failed() {
				failed.Store(true)
			}
		})
	}
}

// asked is a command, with what came of it.
type asked struct {
	in    model.Input
	text  string
	reply <-chan model.Reply
}

func chat(t *testing.T, seed uint64) {
	r := rand.New(rand.NewPCG(seed, 1))
	may := func() bool { return r.IntN(2) == 0 }
	const people = 3
	s := kernel.New(2, 0, people, may())
	s.IdleAfter, s.WarmMax = 200, r.IntN(3)
	agents := New(seed)
	agents.Caps = model.Caps{Steer: may(), Resumable: may(), StopTask: may(), Fork: may()}
	agents.Dies, agents.Hangs = may(), may()

	type prompt struct {
		d    model.DeliveryID
		text string
	}
	var mu sync.Mutex
	var heard []prompt
	configures := map[model.EffectID][]model.Setting{}

	l := effects.New(&s, agents)
	recorder := journal.Record(&s)
	bug, buggy, calm, failed := errors.New("a bug"), may(), false, false
	l.Check = func(s *kernel.State, b model.Batch) error {
		if failed = !failed && buggy && !calm && r.IntN(100) == 0; failed { // but not a second time, which ends the loop
			return bug
		}
		return s.Asserts(b)
	}
	l.Record = func(in model.Input, s *kernel.State, err error) {
		if err != nil && !errors.Is(err, bug) {
			t.Errorf("%+v fails: %v", in, err)
		}
		recorder.Stepped(in, s, err)
		if in.Kind == model.IEvent {
			mu.Lock()
			defer mu.Unlock()
			if asked := configures[in.Effect]; !slices.EqualFunc(asked, in.Settings, func(a, b model.Setting) bool { return a.ID == b.ID }) && asked != nil {
				t.Errorf("asked for %v, an agent says it has %v", asked, in.Settings)
			}
		}
	}
	agents.Heard = func(c adapter.Command) {
		mu.Lock()
		defer mu.Unlock()
		switch do := c.Do.(type) {
		case adapter.Prompt:
			heard = append(heard, prompt{do.Delivery, do.Message.Text})
		case adapter.Configure:
			configures[c.ID] = do.Settings
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan error)
	go func() { over <- l.Run(ctx) }()

	var said [people][]asked
	ask := func(i int, in model.Input) {
		in.Client, in.Seq = i, len(said[i])+1
		text := fmt.Sprintf("%d says %d", i, in.Seq)
		said[i] = append(said[i], asked{in, text, l.Command(in, adapter.Message{Text: text})})
	}
	var all sync.WaitGroup
	for i := range people {
		r := rand.New(rand.NewPCG(seed, uint64(2+i)))
		all.Go(func() {
			for range r.IntN(40) {
				ask(i, anything(r))
				if r.IntN(3) == 0 {
					time.Sleep(time.Duration(r.IntN(100)) * time.Millisecond)
				}
			}
		})
	}
	all.Wait()
	rest := func() {
		time.Sleep(time.Hour)
		synctest.Wait()
	}
	rest()
	if agents.Hangs {
		calm = true // a Force stop that fails stops nothing
		for th := range s.Threads {
			ask(0, model.Input{Cmd: model.CStop, Thread: model.ThreadID(th), Force: true})
		}
		rest()
	}
	stop()
	if err := <-over; !errors.Is(err, context.Canceled) {
		t.Errorf("the loop ended with %v", err)
	}
	agents.Close()
	for p, pt := range s.Parts {
		if pt.Session != model.SLive {
			continue
		}
		if has := agents.procs[pt.Slot].sessions[model.ParticipantID(p)].has(settings); !slices.Equal(pt.Settings, has) {
			t.Errorf("p%d's session has %v, but maiD shows %v", p, has, pt.Settings)
		}
	}

	if err := s.Invariants(); err != nil {
		t.Error(err)
	}
	if len(s.Inflight) > 0 {
		t.Errorf("never answered: %+v", s.Inflight)
	}
	for _, tu := range s.Turns {
		if tu.Running {
			t.Errorf("turn %d still runs", tu.ID)
		}
	}
	texts := map[model.DeliveryID]string{}
	briefs := map[model.ThreadID]string{} // of a spawn, whose message the kernel numbers
	for i := range said {
		for _, a := range said[i] {
			replies := []model.Reply{}
			for len(a.reply) > 0 {
				replies = append(replies, <-a.reply)
			}
			if len(replies) != 1 || replies[0].Client != i || replies[0].Seq != a.in.Seq || replies[0].Replay ||
				replies[0].Result != model.ROK && replies[0].Result != model.RInvalid && (!buggy || replies[0].Result != model.RFailed) {
				t.Errorf("%+v is answered %+v", a.in, replies)
				continue
			}
			if replies[0].Result != model.ROK {
				continue
			}
			switch a.in.Cmd {
			case model.CSpawn:
				briefs[a.in.Thread] = a.text
			case model.CSend, model.CCreate, model.CFork, model.CImport:
				if a.in.Delivery == 0 {
					continue
				}
				if texts[a.in.Delivery] != "" {
					t.Errorf("message %d is taken twice", a.in.Delivery)
				}
				texts[a.in.Delivery] = a.text
			}
		}
	}
	for _, p := range heard {
		want, ok := texts[p.d]
		if d := s.Deliveries[p.d]; !ok && d.Kind == model.DPerson {
			want = briefs[d.Thread]
		}
		if p.text != want {
			t.Errorf("message %d reaches its agent as %q, not %q", p.d, p.text, want)
		}
	}
	if v := journal.Replay(recorder.Segs, (*kernel.State).Asserts); v != nil {
		t.Error(v)
	}
	var is, replayed model.Enc
	s.Encode(&is)
	end := recorder.Segs[len(recorder.Segs)-1]
	again := end.Snapshot.Clone()
	for _, in := range end.Inputs {
		again.Step(in)
	}
	again.Encode(&replayed)
	if !slices.Equal(is.B, replayed.B) {
		t.Error("the recording doesn't replay to the state the loop reached")
	}
}

// anything is a command a person may send, often on something that isn't there.
func anything(r *rand.Rand) model.Input {
	in := model.Input{
		Thread:   model.ThreadID(r.IntN(5)),
		Part:     model.ParticipantID(r.IntN(6)),
		Instance: model.InstanceID(r.IntN(3)),
		Project:  model.NoProject,
		Turn:     model.TurnID(1 + r.IntN(8)),
		Item:     model.ItemID(1 + r.IntN(20)),
		Request:  model.RequestID(1 + r.IntN(8)),
		Text:     fmt.Sprint(r.IntN(3)),
	}
	if r.IntN(2) == 0 {
		in.Cmd, in.Delivery, in.Steer = model.CSend, model.DeliveryID(1+r.IntN(200)), r.IntN(2) == 0
		return in
	}
	in.Cmd = model.CKind(r.IntN(int(model.CImport) + 1))
	in.Settings = []model.Setting{{ID: settings[r.IntN(2)], Value: fmt.Sprint(r.IntN(3))}}
	in.Tree, in.Force = r.IntN(2) == 0, r.IntN(4) == 0
	in.Fields, in.Archive = model.Fields(r.IntN(8)), r.IntN(2) == 0
	in.Scope = model.Scope(r.IntN(3))
	switch in.Cmd {
	case model.CSend, model.CSendNow, model.CCancel, model.CMove, model.CCreate, model.CFork, model.CImport:
		in.Delivery = model.DeliveryID(r.IntN(30))
	}
	return in
}
